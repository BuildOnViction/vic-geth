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

package misc

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/state/snapshot"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
)

// TIPSigning deletes the block signer contract: it is gone for the rest of the
// block, removed from the trie, and removed from the snapshot.
func TestApplyPosvHardForksTIPSigningDeletesBlockSigner(t *testing.T) {
	addr := common.HexToAddress("0x0000000000000000000000000000000000000089")
	slot := common.HexToHash("0x01")

	diskdb := rawdb.NewMemoryDatabase()
	sdb := state.NewDatabase(diskdb)
	base, _ := state.New(common.Hash{}, sdb, nil)
	base.SetBalance(addr, big.NewInt(42))
	base.SetCode(addr, []byte{0x60, 0x00})
	base.SetState(addr, slot, common.HexToHash("0xff"))
	root, _ := base.Commit(true)
	sdb.TrieDB().Commit(root, false, nil)
	snaps, err := snapshot.New(diskdb, sdb.TrieDB(), 16, root, false, true, false)
	if err != nil {
		t.Fatal(err)
	}

	config := &params.ChainConfig{
		EIP158Block:     big.NewInt(0),
		TIPSigningBlock: big.NewInt(10),
		Posv:            &params.PosvConfig{Period: 2, Epoch: 900, Gap: 5},
		Viction:         &params.VictionConfig{ValidatorBlockSignContract: addr},
	}
	statedb, _ := state.New(root, sdb, snaps)
	ApplyPosvHardForks(statedb, config, config.Viction, big.NewInt(10))

	if statedb.Exist(addr) {
		t.Fatal("block signer contract still visible in the same block")
	}
	root, _ = statedb.Commit(true)
	if root != types.EmptyRootHash {
		t.Fatalf("state root = %x, want the empty root", root)
	}
	if acc, _ := snaps.Snapshot(root).Account(crypto.Keccak256Hash(addr.Bytes())); acc != nil {
		t.Fatal("block signer contract still in the snapshot")
	}
}

// A write to the block signer contract later in the TIPSigning block creates a
// new, empty account, as in the legacy client: the old code and storage stay gone.
func TestApplyPosvHardForksTIPSigningWriteAfterDelete(t *testing.T) {
	addr := common.HexToAddress("0x0000000000000000000000000000000000000089")
	slot := common.HexToHash("0x01")

	statedb, _ := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	statedb.SetBalance(addr, big.NewInt(42))
	statedb.SetCode(addr, []byte{0x60, 0x00})
	statedb.SetState(addr, slot, common.HexToHash("0xff"))
	statedb.Finalise(true)

	config := &params.ChainConfig{
		EIP158Block:     big.NewInt(0),
		TIPSigningBlock: big.NewInt(10),
		Posv:            &params.PosvConfig{Period: 2, Epoch: 900, Gap: 5},
		Viction:         &params.VictionConfig{ValidatorBlockSignContract: addr},
	}
	ApplyPosvHardForks(statedb, config, config.Viction, big.NewInt(10))
	statedb.AddBalance(addr, big.NewInt(1))

	if got := statedb.GetBalance(addr); got.Cmp(big.NewInt(1)) != 0 {
		t.Errorf("balance = %v, want 1", got)
	}
	if code := statedb.GetCode(addr); len(code) != 0 {
		t.Errorf("old code came back: %x", code)
	}
	if v := statedb.GetState(addr, slot); v != (common.Hash{}) {
		t.Errorf("old storage came back: %x", v)
	}
}
