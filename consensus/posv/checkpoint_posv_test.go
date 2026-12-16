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

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
)

// The mainnet bypass (14,458,500) sits inside verifyValidators, so the import-time
// check keeps it.
func TestPosvCheckpointBypassAtImport(t *testing.T) {
	key, _ := crypto.GenerateKey()
	chain := makeCheckpointTestChain(t, []*ecdsa.PrivateKey{key})
	chain.config.Viction.ConsensusLegacyCompat = true
	e := New(chain.config.Posv, rawdb.NewMemoryDatabase())
	e.SetBackend(checkpointTestBackend{})
	for _, n := range []int64{14458500, 14458510} {
		h := &types.Header{Number: big.NewInt(n), Extra: make([]byte, ExtraVanity+ExtraSeal)}
		err := e.VerifyCheckpoint(chain, h, nil)
		t.Logf("RESULT VerifyCheckpoint(#%d, garbage fields): %v", n, err)
		if (n == 14458500) != (err == nil) {
			t.Errorf("#%d: err = %v", n, err)
		}
	}
}

// A validation record counts only under the current ruleset.
func TestPosvCheckpointRecordRuleset(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	hash := common.HexToHash("0x10")
	if HasCheckpointValidated(db, hash) {
		t.Fatal("record before write")
	}
	if err := WriteCheckpointValidated(db, hash); err != nil {
		t.Fatal(err)
	}
	if !HasCheckpointValidated(db, hash) || HasCheckpointValidated(db, common.HexToHash("0x11")) {
		t.Fatal("record not keyed by hash")
	}
	for _, other := range []byte{CheckpointRuleset - 1, CheckpointRuleset + 1} {
		if err := db.Put(checkpointValidKey(hash), []byte{other}); err != nil {
			t.Fatal(err)
		}
		if HasCheckpointValidated(db, hash) {
			t.Errorf("record of ruleset %d counted under ruleset %d", other, CheckpointRuleset)
		}
	}
	if _, ok := ReadTrustAnchor(db); ok {
		t.Fatal("anchor before write")
	}
	if err := WriteTrustAnchor(db, hash); err != nil {
		t.Fatal(err)
	}
	if got, ok := ReadTrustAnchor(db); !ok || got != hash {
		t.Fatalf("anchor = %x %v", got, ok)
	}
}

// VerifyHeadersForImport skips the state-dependent checkpoint fields and caches nothing,
// so VerifyHeaders and VerifyHeader still reject a forged checkpoint afterwards.
func TestPosvVerifyHeadersForImport(t *testing.T) {
	keys := make([]*ecdsa.PrivateKey, 3)
	addrs := make([]common.Address, 3)
	for i := range keys {
		keys[i], _ = crypto.GenerateKey()
		addrs[i] = crypto.PubkeyToAddress(keys[i].PublicKey)
	}
	chain := makeCheckpointTestChain(t, keys)
	number := chain.config.Posv.Epoch
	gap := chain.GetHeaderByNumber(number - chain.config.Posv.Gap)
	e := New(chain.config.Posv, rawdb.NewMemoryDatabase())
	e.SetBackend(checkpointTestBackend{validators: addrs})
	if err := e.SetCheckpointSigners(chain, gap, addrs); err != nil {
		t.Fatal(err)
	}
	parent := chain.CurrentHeader()
	checkpoint := func(validators []common.Address) *types.Header {
		extra := make([]byte, ExtraVanity)
		for _, v := range validators {
			extra = append(extra, v[:]...)
		}
		h := &types.Header{ParentHash: parent.Hash(), UncleHash: types.CalcUncleHash(nil), Number: new(big.Int).SetUint64(number),
			GasLimit: params.GenesisGasLimit, Time: parent.Time + chain.config.Posv.Period, Difficulty: big.NewInt(1),
			Extra: append(extra, make([]byte, ExtraSeal)...), Posv: true}
		h.Difficulty = e.calcDifficulty(addrs[(number-1)%3], parent, addrs)
		sig, err := crypto.Sign(SealHash(h).Bytes(), keys[(number-1)%3])
		if err != nil {
			t.Fatal(err)
		}
		copy(h.Extra[len(h.Extra)-ExtraSeal:], sig)
		return h
	}
	honest, forged := checkpoint(addrs), checkpoint(addrs[:1])
	verify := func(batch func(chain *checkpointTestChain, headers []*types.Header, seals []bool) (chan<- struct{}, <-chan error), h *types.Header) error {
		abort, results := batch(chain, []*types.Header{h}, []bool{false})
		defer close(abort)
		return <-results
	}
	importBatch := func(c *checkpointTestChain, hs []*types.Header, s []bool) (chan<- struct{}, <-chan error) {
		return e.VerifyHeadersForImport(c, hs, s)
	}
	fullBatch := func(c *checkpointTestChain, hs []*types.Header, s []bool) (chan<- struct{}, <-chan error) {
		return e.VerifyHeaders(c, hs, s)
	}
	if err := verify(importBatch, honest); err != nil {
		t.Fatalf("honest checkpoint, import batch: %v", err)
	}
	errImport := verify(importBatch, forged)
	errSingle := e.VerifyHeader(chain, forged, false)
	errFull := verify(fullBatch, forged)
	t.Logf("RESULT forged checkpoint: import batch %v, then VerifyHeader %v, VerifyHeaders %v", errImport, errSingle, errFull)
	if errImport != nil {
		t.Errorf("import batch checked state-dependent fields: %v", errImport)
	}
	if !errors.Is(errSingle, errInvalidCheckpointValidators) || !errors.Is(errFull, errInvalidCheckpointValidators) {
		t.Errorf("forged checkpoint after an import batch: VerifyHeader %v, VerifyHeaders %v", errSingle, errFull)
	}
	if err := e.VerifyCheckpoint(chain, forged, nil); !errors.Is(err, errInvalidCheckpointValidators) {
		t.Errorf("VerifyCheckpoint(forged) = %v", err)
	}
	if err := e.VerifyCheckpoint(chain, honest, nil); err != nil {
		t.Errorf("VerifyCheckpoint(honest) = %v", err)
	}
}
