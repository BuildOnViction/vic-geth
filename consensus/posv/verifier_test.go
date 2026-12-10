// Copyright 2025 The Viction Authors
// (modifications)
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

package posv

import (
	"crypto/ecdsa"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
)

// The fetcher attests a propagated block when its header check returns
// ErrNoAttestorSignature, so that error must only come once every other rule holds.
func TestVerifyHeaderUnattestedBlockChecksOtherRulesFirst(t *testing.T) {
	keys := make([]*ecdsa.PrivateKey, 4)
	for i := range keys {
		keys[i], _ = crypto.GenerateKey()
	}
	signers, attacker := keys[:3], keys[3]
	chain, engine := makeAttestTestChain(t, signers)
	epoch := chain.config.Posv.Epoch
	checkpoint := chain.GetHeaderByNumber(epoch)

	// Block epoch+1 on top of the checkpoint, in turn for signers[epoch%3].
	child := func(key *ecdsa.PrivateKey, edit func(*types.Header)) *types.Header {
		h := &types.Header{ParentHash: checkpoint.Hash(), UncleHash: types.CalcUncleHash(nil), Number: new(big.Int).SetUint64(epoch + 1),
			GasLimit: params.GenesisGasLimit, Time: checkpoint.Time + chain.config.Posv.Period,
			Extra: make([]byte, ExtraVanity+ExtraSeal), Posv: true}
		creator := crypto.PubkeyToAddress(key.PublicKey)
		h.Difficulty = engine.calcDifficulty(creator, checkpoint, ExtractValidatorsFromCheckpointHeader(checkpoint))
		if edit != nil {
			edit(h)
		}
		sealTestHeader(t, h, key)
		return h
	}
	// Block 2*epoch on top of the chain head, with an Extra of the given length that
	// ends with a seal of the given key: the forged checkpoint of New-H5.
	forgedCheckpoint := func(extraLen int, key *ecdsa.PrivateKey) *types.Header {
		head := chain.CurrentHeader()
		h := &types.Header{ParentHash: head.Hash(), UncleHash: types.CalcUncleHash(nil), Number: new(big.Int).SetUint64(2 * epoch),
			GasLimit: params.GenesisGasLimit, Time: head.Time + chain.config.Posv.Period, Difficulty: big.NewInt(1),
			Extra: make([]byte, extraLen), Posv: true}
		sig, err := crypto.Sign(SealHash(h).Bytes(), key)
		if err != nil {
			t.Fatal(err)
		}
		copy(h.Extra[len(h.Extra)-ExtraSeal:], sig)
		return h
	}

	tests := []struct {
		name   string
		header *types.Header
		want   error
	}{
		{"forged checkpoint, 65-byte extra", forgedCheckpoint(ExtraSeal, attacker), errMissingSignature},
		{"forged checkpoint, 77-byte extra", forgedCheckpoint(77, attacker), errMissingSignature},
		{"forged checkpoint, 96-byte extra by a validator", forgedCheckpoint(ExtraVanity+ExtraSeal-1, signers[0]), errMissingSignature},
		{"creator is not a validator", child(attacker, nil), errUnauthorizedSigner},
		{"wrong difficulty", child(signers[epoch%3], func(h *types.Header) { h.Difficulty = big.NewInt(100) }), errInvalidDifficulty},
		{"validator list on a non-checkpoint block", child(signers[epoch%3], func(h *types.Header) {
			h.Extra = make([]byte, ExtraVanity+common.AddressLength+ExtraSeal)
		}), errExtraSigners},
		{"timestamp before parent period", child(signers[epoch%3], func(h *types.Header) { h.Time = checkpoint.Time }), errInvalidTimestamp},
		{"unknown parent", child(signers[epoch%3], func(h *types.Header) { h.ParentHash = common.Hash{1} }), consensus.ErrUnknownAncestor},
		{"future block", child(signers[epoch%3], func(h *types.Header) { h.Time = uint64(time.Now().Add(time.Hour).Unix()) }), consensus.ErrFutureBlock},
		// Control: a valid block waiting for its attestor is still sent to be attested.
		{"valid block without attestor", child(signers[epoch%3], nil), ErrNoAttestorSignature},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := engine.VerifyHeader(chain, tt.header, true); !errors.Is(err, tt.want) {
				t.Fatalf("VerifyHeader err = %v, want %v", err, tt.want)
			}
		})
	}

	// Blocks with no valid creator seal, that the fetcher used to relay to every peer.
	unsigned := child(signers[epoch%3], nil)
	unsigned.Extra = []byte("garbage, no seal")
	zeroSeal := child(signers[epoch%3], nil)
	copy(zeroSeal.Extra[len(zeroSeal.Extra)-ExtraSeal:], make([]byte, ExtraSeal))
	for name, h := range map[string]*types.Header{"unsigned block with junk extra": unsigned, "all-zero seal": zeroSeal} {
		t.Run(name, func(t *testing.T) {
			if err := engine.VerifyHeader(chain, h, true); err == nil || err == ErrNoAttestorSignature {
				t.Fatalf("VerifyHeader err = %v, want an error other than %v", err, ErrNoAttestorSignature)
			}
		})
	}

	// Without the seal check the attestor is not required, as before.
	if err := engine.VerifyHeader(chain, child(signers[epoch%3], nil), false); err != nil {
		t.Fatalf("VerifyHeader without seal check: err = %v, want nil", err)
	}
}

// A checkpoint Extra too short for vanity and seal must give no validator instead
// of a negative slice length.
func TestExtractValidatorsFromShortCheckpointExtra(t *testing.T) {
	for _, n := range []int{0, 1, ExtraVanity, ExtraSeal, 77, ExtraVanity + ExtraSeal - 1} {
		header := &types.Header{Number: big.NewInt(900), Extra: make([]byte, n)}
		var got []common.Address
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("extra of %d bytes: panic %v", n, r)
				}
			}()
			got = ExtractValidatorsFromCheckpointHeader(header)
		}()
		if len(got) != 0 {
			t.Fatalf("extra of %d bytes: validators = %v, want none", n, got)
		}
	}
	// An Extra with vanity, one validator and seal still gives that validator.
	validator := common.HexToAddress("0x1234")
	extra := append(append(make([]byte, ExtraVanity), validator.Bytes()...), make([]byte, ExtraSeal)...)
	if got := ExtractValidatorsFromCheckpointHeader(&types.Header{Extra: extra}); len(got) != 1 || got[0] != validator {
		t.Fatalf("validators = %v, want [%v]", got, validator)
	}
}

// Build an in-memory chain with epoch 10 and gap 2 up to block 19: the first
// checkpoint at block 10 lists the signers, and blocks after it carry a placeholder
// attestor signature. Return it with an engine that knows the signers.
func makeAttestTestChain(t *testing.T, signers []*ecdsa.PrivateKey) (*checkpointTestChain, *Posv) {
	t.Helper()
	chain := makeCheckpointTestChain(t, signers)
	epoch := chain.config.Posv.Epoch
	addrs := make([]common.Address, len(signers))
	for i, key := range signers {
		addrs[i] = crypto.PubkeyToAddress(key.PublicKey)
	}
	engine := New(chain.config.Posv, rawdb.NewMemoryDatabase())
	engine.SetBackend(checkpointTestBackend{validators: addrs})
	if err := engine.SetCheckpointSigners(chain, chain.GetHeaderByNumber(epoch-chain.config.Posv.Gap), addrs); err != nil {
		t.Fatal(err)
	}
	for n := epoch; n < 2*epoch; n++ {
		parent := chain.CurrentHeader()
		h := &types.Header{ParentHash: parent.Hash(), UncleHash: types.CalcUncleHash(nil), Number: new(big.Int).SetUint64(n),
			GasLimit: params.GenesisGasLimit, Time: parent.Time + chain.config.Posv.Period, Difficulty: big.NewInt(1),
			Extra: make([]byte, ExtraVanity+ExtraSeal), Posv: true}
		if n == epoch {
			extra := make([]byte, ExtraVanity)
			for _, a := range addrs {
				extra = append(extra, a.Bytes()...)
			}
			h.Extra = append(extra, make([]byte, ExtraSeal)...)
		} else {
			h.Attestor = make([]byte, ExtraSeal)
		}
		sealTestHeader(t, h, signers[(n-1)%uint64(len(signers))])
		chain.headers = append(chain.headers, h)
	}
	return chain, engine
}

// Write the creator seal of key at the end of the header Extra.
func sealTestHeader(t *testing.T, h *types.Header, key *ecdsa.PrivateKey) {
	t.Helper()
	sig, err := crypto.Sign(SealHash(h).Bytes(), key)
	if err != nil {
		t.Fatal(err)
	}
	copy(h.Extra[len(h.Extra)-ExtraSeal:], sig)
}
