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

// Build a chain one block past the first checkpoint. The genesis validators sign every block, the checkpoint header
// carries elected minus penalized, and the gap block's elected set is recorded unless the node sealed the gap block itself.
func makeSignerTestChain(t *testing.T, keys []*ecdsa.PrivateKey, elected, penalized []common.Address, sealedGap bool) (*signerTestChain, *posv.Posv) {
	t.Helper()
	posvConfig := &params.PosvConfig{Period: 2, Epoch: 10, Gap: 2}
	chain := &signerTestChain{config: &params.ChainConfig{ChainID: big.NewInt(1337), Posv: posvConfig, Viction: &params.VictionConfig{}}}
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
	checkpointValidators := common.SetSubstract(elected, penalized)

	parent := &types.Header{Number: big.NewInt(0), GasLimit: params.GenesisGasLimit, Difficulty: big.NewInt(1),
		UncleHash: types.CalcUncleHash(nil), Extra: validatorsExtra(genesisValidators), Posv: true}
	chain.headers = append(chain.headers, parent)
	for n := uint64(1); n <= posvConfig.Epoch+1; n++ {
		extra := make([]byte, posv.ExtraVanity+posv.ExtraSeal)
		if n%posvConfig.Epoch == 0 {
			extra = validatorsExtra(checkpointValidators)
		}
		h := &types.Header{ParentHash: parent.Hash(), UncleHash: types.CalcUncleHash(nil), Number: new(big.Int).SetUint64(n),
			GasLimit: params.GenesisGasLimit, Time: parent.Time + posvConfig.Period, Difficulty: big.NewInt(1), Extra: extra, Posv: true}
		sig, err := crypto.Sign(posv.SealHash(h).Bytes(), keys[(n-1)%uint64(len(keys))])
		if err != nil {
			t.Fatal(err)
		}
		copy(h.Extra[len(h.Extra)-posv.ExtraSeal:], sig)
		chain.headers = append(chain.headers, h)
		parent = h

		if n == posvConfig.Epoch-posvConfig.Gap && !sealedGap {
			if err := engine.SetCheckpointSigners(chain, h, elected); err != nil {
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

// Check that the txpool signer check accepts every validator elected for the epoch, penalized or not, so a
// penalized validator's BlockSign transactions are admitted and it can come back.
func TestIsPosvSignerUsesElectedSet(t *testing.T) {
	keys, addrs := makeSignerTestKeys(t, 5)
	a, b, c, d, outsider := addrs[0], addrs[1], addrs[2], addrs[3], addrs[4]
	// a, b, c validate the genesis epoch; a, b, d are elected for the next one and a is penalized.
	chain, engine := makeSignerTestChain(t, keys[:3], []common.Address{a, b, d}, []common.Address{a}, false)

	tests := []struct {
		name string
		addr common.Address
		want bool
	}{
		{"penalized elected validator is a signer", a, true},
		{"active validator is a signer", b, true},
		{"newly elected validator is a signer", d, true},
		{"validator not re-elected is not a signer", c, false},
		{"address never elected is not a signer", outsider, false},
	}
	for _, head := range []uint64{10, 11} {
		for _, tt := range tests {
			t.Run(fmt.Sprintf("head %d/%s", head, tt.name), func(t *testing.T) {
				if got := isPosvSigner(engine, chain.at(head), tt.addr); got != tt.want {
					t.Fatalf("isPosvSigner(%v) = %v, want %v", tt.addr, got, tt.want)
				}
			})
		}
	}
}

// Check that during the genesis epoch the genesis validators are the signers.
func TestIsPosvSignerGenesisEpoch(t *testing.T) {
	keys, addrs := makeSignerTestKeys(t, 4)
	a, outsider := addrs[0], addrs[3]
	chain, engine := makeSignerTestChain(t, keys[:3], addrs[:3], nil, false)

	if !isPosvSigner(engine, chain.at(5), a) {
		t.Fatalf("isPosvSigner(%v) = false, want true", a)
	}
	if isPosvSigner(engine, chain.at(5), outsider) {
		t.Fatalf("isPosvSigner(%v) = true, want false", outsider)
	}
}

// Check that a node whose snapshot misses the gap block's elected set, because it sealed that block itself,
// still accepts the validators listed in the checkpoint.
func TestIsPosvSignerStaleSnapshotKeepsCheckpointValidators(t *testing.T) {
	keys, addrs := makeSignerTestKeys(t, 4)
	a, b, d := addrs[0], addrs[1], addrs[3]
	chain, engine := makeSignerTestChain(t, keys[:3], []common.Address{a, b, d}, []common.Address{a}, true)

	for _, addr := range []common.Address{b, d} {
		if !isPosvSigner(engine, chain, addr) {
			t.Fatalf("isPosvSigner(%v) = false, want true", addr)
		}
	}
}

// Check that a node running another consensus engine reports no PoSV signers.
func TestIsPosvSignerWithoutPosvEngine(t *testing.T) {
	keys, addrs := makeSignerTestKeys(t, 1)
	chain, _ := makeSignerTestChain(t, keys, addrs, nil, false)

	if isPosvSigner(ethash.NewFaker(), chain, addrs[0]) {
		t.Fatalf("isPosvSigner(%v) with a non-PoSV engine = true, want false", addrs[0])
	}
}
