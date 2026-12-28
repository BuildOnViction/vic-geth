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
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
)

// A failed disk write must leave the cached snapshot untouched, so memory never
// holds an election that a restart would lose.
func TestSetCheckpointSignersStoreFailureKeepsCache(t *testing.T) {
	var (
		db      = rawdb.NewMemoryDatabase()
		engine  = New(&params.PosvConfig{Period: 2, Epoch: 10, Gap: 2}, db)
		header  = &types.Header{Number: big.NewInt(8)}
		oldSet  = []common.Address{common.HexToAddress("0x01")}
		newSet  = []common.Address{common.HexToAddress("0x02")}
		chain   consensus.ChainReader // unused: snapshot served from recents
		initial = newSnapshot(engine.config, engine.signatures, 8, header.Hash(), oldSet)
	)
	engine.recents.Add(header.Hash(), initial)
	db.Close()

	if err := engine.SetCheckpointSigners(chain, header, newSet); err == nil {
		t.Fatal("want store error on closed database, got nil")
	}
	cached, _ := engine.recents.Get(header.Hash())
	if got := cached.(*Snapshot).signersNext(); !common.AreSimilarSlices(got, oldSet) {
		t.Fatalf("cached SignersNext = %v after failed store, want %v", got, oldSet)
	}
}
