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

package victionapi

import (
	"crypto/ecdsa"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	lru "github.com/hashicorp/golang-lru"
)

var errInjectedRead = errors.New("injected storage read failure")

// faultyStateDatabase fails reads of the given slots of one contract's storage trie.
type faultyStateDatabase struct {
	state.Database
	contract  common.Hash // address hash of the contract
	failSlots map[common.Hash]bool
}

func (db *faultyStateDatabase) OpenStorageTrie(addrHash, root common.Hash) (state.Trie, error) {
	tr, err := db.Database.OpenStorageTrie(addrHash, root)
	if err != nil || addrHash != db.contract {
		return tr, err
	}
	return &faultyTrie{Trie: tr, failSlots: db.failSlots}, nil
}

type faultyTrie struct {
	state.Trie
	failSlots map[common.Hash]bool
}

func (t *faultyTrie) TryGet(key []byte) ([]byte, error) {
	if t.failSlots[common.BytesToHash(key)] {
		return nil, errInjectedRead
	}
	return t.Trie.TryGet(key)
}

// A failed read of A's stake would rank A last and elect B, so GetValidators, the verifier's
// fallback election, returns the read error instead of a list.
func TestGetValidatorsReadFailure(t *testing.T) {
	contract := common.HexToAddress("0x0000000000000000000000000000000000000088")
	a, b := common.HexToAddress("0x0a"), common.HexToAddress("0x0b")
	vcfg := &params.VictionConfig{ValidatorContract: contract, ValidatorMaxCount: 1}
	header := &types.Header{Number: big.NewInt(1)}

	sdb := state.NewDatabase(rawdb.NewMemoryDatabase())
	st, _ := state.New(common.Hash{}, sdb, nil)
	st.SetNonce(contract, 1)
	candidates := state.StorageLocationFromSlot(3)
	st.SetState(contract, candidates.Hash(), common.BigToHash(big.NewInt(2)))
	capSlot := make(map[common.Address]common.Hash)
	for i, c := range []common.Address{a, b} {
		st.SetState(contract, state.StorageLocationOfDynamicArrayElement(candidates, uint64(i), 160).Hash(), c.Hash())
		info := state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(1), c.Hash().Bytes())
		st.SetState(contract, info.Hash(), c.Hash()) // owner
		capSlot[c] = state.StorageLocationOfStructElement(info, common.Big1).Hash()
		st.SetState(contract, capSlot[c], common.BigToHash(big.NewInt(int64(100-i))))
	}
	root, err := st.Commit(true)
	if err != nil {
		t.Fatal(err)
	}

	clean, _ := state.New(root, sdb, nil)
	if vs, err := GetValidators(header, params.AllPosvProtocolChanges, vcfg, clean); err != nil || len(vs) != 1 || vs[0] != a {
		t.Fatalf("GetValidators = %v (err %v), want [%v]", vs, err, a)
	}
	faulty, _ := state.New(root, &faultyStateDatabase{
		Database:  sdb,
		contract:  crypto.Keccak256Hash(contract.Bytes()),
		failSlots: map[common.Hash]bool{capSlot[a]: true},
	}, nil)
	if vs, err := GetValidators(header, params.AllPosvProtocolChanges, vcfg, faulty); !errors.Is(err, errInjectedRead) {
		t.Fatalf("GetValidators = %v (err %v), want %v", vs, err, errInjectedRead)
	}
}

// penaltyTestChain is an in-memory chain that also stores side-chain headers.
type penaltyTestChain struct {
	config *params.ChainConfig
	canon  []common.Hash
	byHash map[common.Hash]*types.Header
}

func (c *penaltyTestChain) Config() *params.ChainConfig  { return c.config }
func (c *penaltyTestChain) CurrentHeader() *types.Header { return c.byHash[c.canon[len(c.canon)-1]] }
func (c *penaltyTestChain) GetHeader(hash common.Hash, number uint64) *types.Header {
	if h := c.byHash[hash]; h != nil && h.Number.Uint64() == number {
		return h
	}
	return nil
}
func (c *penaltyTestChain) GetHeaderByNumber(number uint64) *types.Header {
	if number < uint64(len(c.canon)) {
		return c.byHash[c.canon[number]]
	}
	return nil
}
func (c *penaltyTestChain) GetHeaderByHash(hash common.Hash) *types.Header { return c.byHash[hash] }
func (c *penaltyTestChain) GetAncestor(hash common.Hash, number, ancestor uint64, _ *uint64) (common.Hash, uint64) {
	for ; ancestor > 0; ancestor-- {
		h := c.GetHeader(hash, number)
		if h == nil {
			return common.Hash{}, 0
		}
		hash, number = h.ParentHash, number-1
	}
	return hash, number
}
func (c *penaltyTestChain) GetBlock(hash common.Hash, number uint64) *types.Block {
	if h := c.GetHeader(hash, number); h != nil {
		return types.NewBlockWithHeader(h)
	}
	return nil
}

// penaltyTestPath describes one fork: the penalties written at checkpoint #10, the
// validators listed at checkpoint #20, and whether its #28 holds V's sign transaction
// for its #27.
type penaltyTestPath struct {
	penalties10  []common.Address
	validators20 []common.Address
	signs        bool
}

// Check that the TIPSigning penalties of a checkpoint read the earlier checkpoints and
// the block-sign transactions of its own fork, never the canonical blocks of the same
// numbers: canonical X and side Y split after #fork, and checkpoint #30 of each fork is
// evaluated whichever is canonical.
func TestPenalizeValidatorsTIPSigningReadsItsOwnFork(t *testing.T) {
	keyV, _ := crypto.GenerateKey()
	v := crypto.PubkeyToAddress(keyV.PublicKey)
	u, w := common.HexToAddress("0x1111"), common.HexToAddress("0x2222")
	config := &params.ChainConfig{ChainID: big.NewInt(89), HomesteadBlock: big.NewInt(0), EIP150Block: big.NewInt(0), EIP155Block: big.NewInt(0),
		EIP158Block: big.NewInt(0), ByzantiumBlock: big.NewInt(0), TIP2019Block: big.NewInt(0), TIPSigningBlock: big.NewInt(0), TIPRandomizeBlock: big.NewInt(0),
		Posv: &params.PosvConfig{Period: 2, Epoch: 10, Gap: 2},
		Viction: &params.VictionConfig{PenaltyEpochCount: 1, PenaltyComebackBlockCount: 5, ValidatorSignInterval: 1,
			ValidatorBlockSignContract: common.HexToAddress("0x89")}}

	for _, tt := range []struct {
		name  string
		fork  uint64 // last common block
		x, y  penaltyTestPath
		wantX []common.Address // penalized at X #30 among {U, V, W}
		wantY []common.Address
	}{
		{"block-sign transaction only on the fork", 25,
			penaltyTestPath{[]common.Address{v}, []common.Address{u}, false}, penaltyTestPath{[]common.Address{v}, []common.Address{u}, true},
			[]common.Address{u, v}, []common.Address{u}},
		{"previous checkpoint differs", 15,
			penaltyTestPath{nil, []common.Address{u}, false}, penaltyTestPath{nil, []common.Address{w}, false},
			[]common.Address{u}, []common.Address{w}},
		{"comeback checkpoint differs", 5,
			penaltyTestPath{nil, []common.Address{u}, false}, penaltyTestPath{[]common.Address{v}, []common.Address{u}, false},
			[]common.Address{u}, []common.Address{u, v}},
	} {
		for _, canonicalY := range []bool{false, true} {
			cache, _ := lru.NewARC(64)
			chain := &penaltyTestChain{config: config, byHash: make(map[common.Hash]*types.Header)}
			build := func(parent *types.Header, from, to uint64, salt byte, path penaltyTestPath, canonical bool) *types.Header {
				for n := from; n <= to; n++ {
					extra := make([]byte, posv.ExtraVanity)
					extra[0] = salt
					h := &types.Header{ParentHash: common.Hash{}, Number: new(big.Int).SetUint64(n), Difficulty: big.NewInt(1)}
					if parent != nil {
						h.ParentHash = parent.Hash()
					}
					switch n {
					case 10:
						h.Penalties = posv.EncodePenaltiesForHeader(path.penalties10)
					case 20:
						for _, a := range path.validators20 {
							extra = append(extra, a.Bytes()...)
						}
					}
					h.Extra = append(extra, make([]byte, posv.ExtraSeal)...)
					chain.byHash[h.Hash()] = h
					if canonical {
						chain.canon = append(chain.canon[:n], h.Hash())
					}
					txs := []types.Transaction{}
					if n == 28 && path.signs {
						signed := makePenaltyTestSignTx(t, config, keyV, parent) // parent is #27
						txs = append(txs, *signed)
					}
					cache.Add(h.Hash(), txs)
					parent = h
				}
				return parent
			}
			shared := build(nil, 0, tt.fork, 'c', tt.x, true)
			canonicalPath, sidePath := tt.x, tt.y
			canonicalSalt, sideSalt := byte('x'), byte('y')
			if canonicalY {
				canonicalPath, sidePath = tt.y, tt.x
				canonicalSalt, sideSalt = 'y', 'x'
			}
			canonicalTip := build(shared, tt.fork+1, 29, canonicalSalt, canonicalPath, true)
			sideTip := build(shared, tt.fork+1, 29, sideSalt, sidePath, false)
			xTip, yTip := canonicalTip, sideTip
			if canonicalY {
				xTip, yTip = sideTip, canonicalTip
			}
			for _, c := range []struct {
				fork string
				tip  *types.Header
				want []common.Address
			}{{"X", xTip, tt.wantX}, {"Y", yTip, tt.wantY}} {
				checkpoint := &types.Header{ParentHash: c.tip.Hash(), Number: big.NewInt(30), Difficulty: big.NewInt(1), Extra: make([]byte, posv.ExtraVanity+posv.ExtraSeal)}
				penalties, err := PenalizeValidatorsTIPSigning(checkpoint, []common.Address{v}, config, config.Posv, config.Viction, chain, nil, cache)
				if err != nil {
					t.Fatalf("%s, canonical Y %v, fork %s: %v", tt.name, canonicalY, c.fork, err)
				}
				for _, a := range []common.Address{u, v, w} {
					got, want := common.IndexOf(penalties, a) != -1, common.IndexOf(c.want, a) != -1
					if got != want {
						t.Errorf("%s, canonical Y %v: fork %s #30 penalizes %x = %v, want %v", tt.name, canonicalY, c.fork, a, got, want)
					}
				}
			}
		}
	}
}

// Make V's block-sign transaction for block, included in the next block.
func makePenaltyTestSignTx(t *testing.T, config *params.ChainConfig, key *ecdsa.PrivateKey, block *types.Header) *types.Transaction {
	t.Helper()
	data := append(common.Hex2Bytes("e341eaa4"), common.LeftPadBytes(block.Number.Bytes(), 32)...)
	data = append(data, block.Hash().Bytes()...)
	tx, err := types.SignTx(types.NewTransaction(0, config.Viction.ValidatorBlockSignContract, new(big.Int), 200000, new(big.Int), data),
		types.MakeSigner(config, new(big.Int).Add(block.Number, common.Big1)), key)
	if err != nil {
		t.Fatal(err)
	}
	return tx
}
