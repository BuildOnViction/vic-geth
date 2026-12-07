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
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/params"
)

// newGapTestChain returns a PoSV chain whose block #1 is a gap block, plus a
// signed block #1 built on post-state st.
func newGapTestChain(t *testing.T, fill func(*state.StateDB)) (*BlockChain, ethdb.Database, *types.Block, *state.StateDB) {
	t.Helper()
	contract := common.HexToAddress("0x0000000000000000000000000000000000000088")
	genSig := common.HexToAddress("0x01")
	cfg := *params.AllPosvProtocolChanges
	cfg.Viction = &params.VictionConfig{ValidatorContract: contract, ValidatorMaxCount: 150}
	cfg.Posv = &params.PosvConfig{Period: 2, Epoch: 6, Gap: 5} // block #1 is a gap block

	db := rawdb.NewMemoryDatabase()
	extra := append(append(make([]byte, posv.ExtraVanity), genSig[:]...), make([]byte, posv.ExtraSeal)...)
	genesis := (&Genesis{Config: &cfg, ExtraData: extra, BaseFee: big.NewInt(params.InitialBaseFee)}).MustCommit(db)
	bc, err := NewBlockChain(db, nil, &cfg, posv.New(cfg.Posv, db), vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	st, err := bc.StateAt(genesis.Root())
	if err != nil {
		t.Fatal(err)
	}
	st.SetNonce(contract, 1) // keep account from being pruned as empty
	fill(st)
	header := &types.Header{
		ParentHash: genesis.Hash(),
		Number:     big.NewInt(1),
		Root:       st.IntermediateRoot(true),
		Difficulty: big.NewInt(1),
		GasLimit:   genesis.GasLimit(),
		BaseFee:    genesis.BaseFee(),
		Extra:      make([]byte, posv.ExtraVanity+posv.ExtraSeal),
	}
	key, _ := crypto.GenerateKey()
	sig, err := crypto.Sign(posv.SealHash(header).Bytes(), key)
	if err != nil {
		t.Fatal(err)
	}
	copy(header.Extra[posv.ExtraVanity:], sig)
	return bc, db, types.NewBlockWithHeader(header), st
}

// setCandidates stores candidates with descending caps in the 0x88 contract layout.
func setCandidates(st *state.StateDB, candidates []common.Address) {
	contract := common.HexToAddress("0x0000000000000000000000000000000000000088")
	slot := state.StorageLocationFromSlot(3)
	st.SetState(contract, slot.Hash(), common.BigToHash(big.NewInt(int64(len(candidates)))))
	for i, a := range candidates {
		st.SetState(contract, state.StorageLocationOfDynamicArrayElement(slot, uint64(i), 160).Hash(), a.Hash())
		info := state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(1), a.Hash().Bytes())
		st.SetState(contract, info.Hash(), a.Hash()) // owner
		st.SetState(contract, state.StorageLocationOfStructElement(info, common.Big1).Hash(), common.BigToHash(big.NewInt(int64(100-i))))
	}
}

// Writing a gap block persists its election with it, read from the block's own
// post-state, whatever the chain heads point at.
func TestWriteBlockWithStateStoresGapElection(t *testing.T) {
	elected := []common.Address{common.HexToAddress("0x0a"), common.HexToAddress("0x0b")}
	bc, db, block, st := newGapTestChain(t, func(st *state.StateDB) { setCandidates(st, elected) })
	defer bc.Stop()

	if _, err := bc.WriteBlockWithState(block, nil, nil, st, false); err != nil {
		t.Fatalf("WriteBlockWithState: %v", err)
	}
	// Fresh engine: election must come from disk, keyed by gap hash.
	snap, err := posv.New(bc.Config().Posv, db).GetSnapshot(bc, block.Header())
	if err != nil {
		t.Fatal(err)
	}
	if got := len(snap.SignersNext); got != len(elected) {
		t.Fatalf("SignersNext = %v, want %v", snap.SignersNext, elected)
	}
	for _, a := range elected {
		if _, ok := snap.SignersNext[a]; !ok {
			t.Fatalf("SignersNext = %v, missing %v", snap.SignersNext, a)
		}
	}
}

// A failed election rejects the gap block: neither block, head nor snapshot is
// written, so a retry re-runs the election instead of skipping a known block.
func TestWriteBlockWithStateFailedElectionWritesNothing(t *testing.T) {
	bc, db, block, st := newGapTestChain(t, func(*state.StateDB) {}) // no candidates
	defer bc.Stop()

	if _, err := bc.WriteBlockWithState(block, nil, nil, st, false); !errors.Is(err, ErrNoValidators) {
		t.Fatalf("WriteBlockWithState err = %v, want %v", err, ErrNoValidators)
	}
	if bc.HasBlock(block.Hash(), 1) {
		t.Fatal("gap block written despite failed election")
	}
	if bc.CurrentBlock().NumberU64() != 0 {
		t.Fatalf("head moved to #%d despite failed election", bc.CurrentBlock().NumberU64())
	}
	if has, _ := db.Has(append([]byte("posv-"), block.Hash().Bytes()...)); has {
		t.Fatal("gap snapshot written despite failed election")
	}
}
