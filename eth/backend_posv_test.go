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

package eth

import (
	"crypto/ecdsa"
	"fmt"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
)

// signerTestChain is a header-only chain for the txpool signer check.
type signerTestChain struct {
	config  *params.ChainConfig
	headers []*types.Header
}

func (c *signerTestChain) Config() *params.ChainConfig  { return c.config }
func (c *signerTestChain) CurrentHeader() *types.Header { return c.headers[len(c.headers)-1] }
func (c *signerTestChain) GetHeader(hash common.Hash, number uint64) *types.Header {
	if h := c.GetHeaderByNumber(number); h != nil && h.Hash() == hash {
		return h
	}
	return nil
}
func (c *signerTestChain) GetHeaderByNumber(number uint64) *types.Header {
	if number < uint64(len(c.headers)) {
		return c.headers[number]
	}
	return nil
}
func (c *signerTestChain) GetHeaderByHash(hash common.Hash) *types.Header {
	for _, h := range c.headers {
		if h.Hash() == hash {
			return h
		}
	}
	return nil
}
func (c *signerTestChain) GetBlock(hash common.Hash, number uint64) *types.Block {
	if h := c.GetHeader(hash, number); h != nil {
		return types.NewBlockWithHeader(h)
	}
	return nil
}

// signerTestEpoch is the election of one epoch: the set elected at its gap block and the validators its checkpoint penalizes.
type signerTestEpoch struct {
	elected, penalized []common.Address
}

// Build a chain one block past the checkpoint of the last given epoch. The genesis validators sign every block. Each
// checkpoint carries its penalties and its elected set minus the penalties of this and the previous PenaltyEpochCount
// checkpoints, as Prepare writes it. Each gap election is recorded in the snapshot, except the last one when staleGap is set.
func makeSignerTestChain(t *testing.T, keys []*ecdsa.PrivateKey, epochs []signerTestEpoch, staleGap bool) (*signerTestChain, *posv.Posv) {
	t.Helper()
	posvConfig := &params.PosvConfig{Period: 2, Epoch: 10, Gap: 2}
	chain := &signerTestChain{config: &params.ChainConfig{ChainID: big.NewInt(1337), Posv: posvConfig, Viction: &params.VictionConfig{PenaltyEpochCount: 4}}}
	engine := posv.New(posvConfig, rawdb.NewMemoryDatabase())

	validatorsExtra := func(vs []common.Address) []byte {
		extra := make([]byte, posv.ExtraVanity)
		for _, v := range vs {
			extra = append(extra, v.Bytes()...)
		}
		return append(extra, make([]byte, posv.ExtraSeal)...)
	}
	genesisValidators := make([]common.Address, len(keys))
	for i, key := range keys {
		genesisValidators[i] = crypto.PubkeyToAddress(key.PublicKey)
	}

	parent := &types.Header{Number: big.NewInt(0), GasLimit: params.GenesisGasLimit, Difficulty: big.NewInt(1),
		UncleHash: types.CalcUncleHash(nil), Extra: validatorsExtra(genesisValidators), Posv: true}
	chain.headers = append(chain.headers, parent)
	last := uint64(len(epochs)) * posvConfig.Epoch
	for n := uint64(1); n <= last+1; n++ {
		h := &types.Header{ParentHash: parent.Hash(), UncleHash: types.CalcUncleHash(nil), Number: new(big.Int).SetUint64(n),
			GasLimit: params.GenesisGasLimit, Time: parent.Time + posvConfig.Period, Difficulty: big.NewInt(1),
			Extra: make([]byte, posv.ExtraVanity+posv.ExtraSeal), Posv: true}
		if n%posvConfig.Epoch == 0 {
			epoch := epochs[n/posvConfig.Epoch-1]
			validators := common.SetSubstract(epoch.elected, epoch.penalized)
			for i := uint64(1); i <= chain.config.Viction.PenaltyEpochCount && i < n/posvConfig.Epoch; i++ {
				validators = common.SetSubstract(validators, epochs[n/posvConfig.Epoch-1-i].penalized)
			}
			h.Extra = validatorsExtra(validators)
			h.Penalties = posv.EncodePenaltiesForHeader(epoch.penalized)
		}
		sig, err := crypto.Sign(posv.SealHash(h).Bytes(), keys[(n-1)%uint64(len(keys))])
		if err != nil {
			t.Fatal(err)
		}
		copy(h.Extra[len(h.Extra)-posv.ExtraSeal:], sig)
		chain.headers = append(chain.headers, h)
		parent = h

		if (n+posvConfig.Gap)%posvConfig.Epoch == 0 && !(staleGap && n+posvConfig.Gap == last) {
			if err := engine.SetCheckpointSigners(chain, h, epochs[(n+posvConfig.Gap)/posvConfig.Epoch-1].elected); err != nil {
				t.Fatal(err)
			}
		}
	}
	return chain, engine
}

// Return a view of the chain with its head at number.
func (c *signerTestChain) at(number uint64) *signerTestChain {
	return &signerTestChain{config: c.config, headers: c.headers[:number+1]}
}

func makeSignerTestKeys(t *testing.T, n int) ([]*ecdsa.PrivateKey, []common.Address) {
	t.Helper()
	keys := make([]*ecdsa.PrivateKey, n)
	addrs := make([]common.Address, n)
	for i := range keys {
		key, err := crypto.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		keys[i], addrs[i] = key, crypto.PubkeyToAddress(key.PublicKey)
	}
	return keys, addrs
}

type signerTestCase struct {
	name string
	addr common.Address
	want bool
}

// Check every case against the chain with its head at the last checkpoint and at the block after it.
func checkSignerCases(t *testing.T, engine *posv.Posv, chain *signerTestChain, tests []signerTestCase) {
	t.Helper()
	last := uint64(len(chain.headers)) - 2
	for _, head := range []uint64{last, last + 1} {
		for _, tt := range tests {
			t.Run(fmt.Sprintf("head %d/%s", head, tt.name), func(t *testing.T) {
				if got := isPosvSigner(engine, chain.at(head), tt.addr); got != tt.want {
					t.Fatalf("isPosvSigner(%v) = %v, want %v", tt.addr, got, tt.want)
				}
			})
		}
	}
}

// Check that with the gap election recorded, every validator elected for the epoch is a signer, penalized or not,
// so a penalized validator's BlockSign transactions are admitted and it can come back.
func TestIsPosvSignerUsesElectedSet(t *testing.T) {
	keys, addrs := makeSignerTestKeys(t, 5)
	a, b, c, d, outsider := addrs[0], addrs[1], addrs[2], addrs[3], addrs[4]
	// a, b, c validate the genesis epoch; a, b, d are elected for the next one and a is penalized.
	chain, engine := makeSignerTestChain(t, keys[:3], []signerTestEpoch{{[]common.Address{a, b, d}, []common.Address{a}}}, false)

	checkSignerCases(t, engine, chain, []signerTestCase{
		{"penalized re-elected validator is a signer", a, true},
		{"active validator is a signer", b, true},
		{"newly elected validator is a signer", d, true},
		{"validator not re-elected is not a signer", c, false},
		{"address never elected is not a signer", outsider, false},
	})
}

// Check that a validator penalized in an earlier epoch and re-elected stays a signer while the penalty keeps it out of
// the checkpoint, which is the window its comeback BlockSign transactions are sent in.
func TestIsPosvSignerPenalizedInPreviousEpoch(t *testing.T) {
	keys, addrs := makeSignerTestKeys(t, 4)
	a, b, c, d := addrs[0], addrs[1], addrs[2], addrs[3]
	chain, engine := makeSignerTestChain(t, keys[:3], []signerTestEpoch{
		{[]common.Address{a, b, d}, []common.Address{a}},
		{[]common.Address{a, b, d}, nil},
	}, false)

	checkSignerCases(t, engine, chain, []signerTestCase{
		{"re-elected validator penalized an epoch ago is a signer", a, true},
		{"active validator is a signer", b, true},
		{"validator not re-elected is not a signer", c, false},
	})
}

// Check that when the snapshot misses the gap election, e.g. after a rewind, only the checkpoint validators are
// signers: the stale set must not let a former validator skip the price check.
func TestIsPosvSignerStaleElection(t *testing.T) {
	keys, addrs := makeSignerTestKeys(t, 5)
	a, b, c, d, outsider := addrs[0], addrs[1], addrs[2], addrs[3], addrs[4]
	// The snapshot keeps the genesis set a, b, c instead of the elected a, b, d.
	chain, engine := makeSignerTestChain(t, keys[:3], []signerTestEpoch{{[]common.Address{a, b, d}, []common.Address{a}}}, true)

	checkSignerCases(t, engine, chain, []signerTestCase{
		{"penalized re-elected validator falls back to the checkpoint", a, false},
		{"active validator is a signer", b, true},
		{"newly elected validator is a signer", d, true},
		{"validator not re-elected is not a signer", c, false},
		{"address never elected is not a signer", outsider, false},
	})
}

// Check the stale election case for a validator penalized in an earlier epoch and then not re-elected.
func TestIsPosvSignerStaleElectionAfterPreviousPenalty(t *testing.T) {
	keys, addrs := makeSignerTestKeys(t, 4)
	a, b, d := addrs[0], addrs[1], addrs[3]
	// The snapshot keeps the first epoch's a, b, d instead of the elected a, b.
	chain, engine := makeSignerTestChain(t, keys[:3], []signerTestEpoch{
		{[]common.Address{a, b, d}, []common.Address{a}},
		{[]common.Address{a, b}, nil},
	}, true)

	checkSignerCases(t, engine, chain, []signerTestCase{
		{"penalized re-elected validator falls back to the checkpoint", a, false},
		{"active validator is a signer", b, true},
		{"validator not re-elected is not a signer", d, false},
	})
}

// Check that during the genesis epoch the genesis validators are the signers.
func TestIsPosvSignerGenesisEpoch(t *testing.T) {
	keys, addrs := makeSignerTestKeys(t, 4)
	a, outsider := addrs[0], addrs[3]
	chain, engine := makeSignerTestChain(t, keys[:3], []signerTestEpoch{{addrs[:3], nil}}, false)

	if !isPosvSigner(engine, chain.at(5), a) {
		t.Fatalf("isPosvSigner(%v) = false, want true", a)
	}
	if isPosvSigner(engine, chain.at(5), outsider) {
		t.Fatalf("isPosvSigner(%v) = true, want false", outsider)
	}
}

// Check that a node running another consensus engine reports no PoSV signers.
func TestIsPosvSignerWithoutPosvEngine(t *testing.T) {
	keys, addrs := makeSignerTestKeys(t, 1)
	chain, _ := makeSignerTestChain(t, keys, []signerTestEpoch{{addrs, nil}}, false)

	if isPosvSigner(ethash.NewFaker(), chain, addrs[0]) {
		t.Fatalf("isPosvSigner(%v) with a non-PoSV engine = true, want false", addrs[0])
	}
}

// Check that a PoSV engine on a chain without a PoSV config reports no signers instead of panicking.
func TestIsPosvSignerWithoutPosvConfig(t *testing.T) {
	keys, addrs := makeSignerTestKeys(t, 1)
	chain, engine := makeSignerTestChain(t, keys, []signerTestEpoch{{addrs, nil}}, false)
	config := *chain.config
	config.Posv = nil
	chain.config = &config

	if isPosvSigner(engine, chain, addrs[0]) {
		t.Fatalf("isPosvSigner(%v) without a PoSV config = true, want false", addrs[0])
	}
}
