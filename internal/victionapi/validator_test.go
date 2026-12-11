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
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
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
