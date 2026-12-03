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

package core

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
)

// After a rewind the chain heads are not the gap block being imported.
// UpdateValidators must elect from the given header's state and store the
// result on that header's snapshot, whatever the heads point at.
func TestUpdateValidatorsUsesGivenHeader(t *testing.T) {
	var (
		contract = common.HexToAddress("0x0000000000000000000000000000000000000088")
		genSig   = common.HexToAddress("0x01")
		elected  = []common.Address{common.HexToAddress("0x0a"), common.HexToAddress("0x0b")}
	)
	cfg := *params.AllPosvProtocolChanges
	cfg.Viction = &params.VictionConfig{ValidatorContract: contract, ValidatorMaxCount: 150}
	cfg.Posv = &params.PosvConfig{Period: 2, Epoch: 6, Gap: 5} // block #1 is a gap block

	db := rawdb.NewMemoryDatabase()
	extra := append(append(make([]byte, posv.ExtraVanity), genSig[:]...), make([]byte, posv.ExtraSeal)...)
	genesis := (&Genesis{Config: &cfg, ExtraData: extra, BaseFee: big.NewInt(params.InitialBaseFee)}).MustCommit(db)
	engine := posv.New(cfg.Posv, db)
	bc, err := NewBlockChain(db, nil, &cfg, engine, vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer bc.Stop()

	// Head (genesis) state has no candidates; gap block state has two.
	statedb, err := bc.StateAt(genesis.Root())
	if err != nil {
		t.Fatal(err)
	}
	statedb.SetNonce(contract, 1) // keep account from being pruned as empty
	candidates := state.StorageLocationFromSlot(3)
	statedb.SetState(contract, candidates.Hash(), common.BigToHash(big.NewInt(int64(len(elected)))))
	for i, a := range elected {
		statedb.SetState(contract, state.StorageLocationOfDynamicArrayElement(candidates, uint64(i), 160).Hash(), a.Hash())
		info := state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(1), a.Hash().Bytes())
		statedb.SetState(contract, info.Hash(), a.Hash()) // owner
		statedb.SetState(contract, state.StorageLocationOfStructElement(info, common.Big1).Hash(), common.BigToHash(big.NewInt(int64(100-i))))
	}
	root, err := statedb.Commit(true)
	if err != nil {
		t.Fatal(err)
	}
	gap := &types.Header{
		ParentHash: genesis.Hash(),
		Number:     big.NewInt(1),
		Root:       root,
		Difficulty: big.NewInt(1),
		Extra:      make([]byte, posv.ExtraVanity+posv.ExtraSeal),
	}
	key, _ := crypto.GenerateKey()
	sig, err := crypto.Sign(posv.SealHash(gap).Bytes(), key)
	if err != nil {
		t.Fatal(err)
	}
	copy(gap.Extra[posv.ExtraVanity:], sig)
	rawdb.WriteHeader(db, gap) // heads stay at genesis

	if err := bc.UpdateValidators(gap); err != nil {
		t.Fatalf("UpdateValidators: %v", err)
	}
	// Fresh engine: election must come from disk, keyed by gap hash.
	snap, err := posv.New(cfg.Posv, db).GetSnapshot(bc, gap)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.SignersNext) != len(elected) {
		t.Fatalf("SignersNext = %v, want %v", snap.SignersNext, elected)
	}
	for _, a := range elected {
		if _, ok := snap.SignersNext[a]; !ok {
			t.Fatalf("SignersNext = %v, missing %v", snap.SignersNext, a)
		}
	}

	// Header with missing state fails; never falls back to head.
	missing := types.CopyHeader(gap)
	missing.Root = common.HexToHash("0xdead")
	if err := bc.UpdateValidators(missing); err == nil {
		t.Fatal("UpdateValidators with missing state: want error, got nil")
	}
}
