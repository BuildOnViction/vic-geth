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

package state

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
)

func TestSetLegacyRevert(t *testing.T) {
	// Verifies the two revert semantic modes of the journal. For an address whose dirty count reaches zero on a disallowed entry type:
	// - geth (default): reverting any journalled change removes the address from the dirty set.
	// - legacy (viction): only touchChange and createObjectChange entries are allowed to fully remove an address from the dirty set, so changes like balance updates keep the address present.
	acc := common.HexToAddress("0xdeadbeef")

	for _, legacy := range []bool{false, true} {
		state, _ := New(common.Hash{}, NewDatabase(rawdb.NewMemoryDatabase()), nil)
		state.GetOrNewStateObject(acc) // seed the object so reverts don't nil out

		journal := newJournal()
		journal.append(balanceChange{account: &acc, prev: new(big.Int)})
		journal.revert(state, 0, legacy)

		_, dirty := journal.dirties[acc]
		if legacy && !dirty {
			t.Fatal("legacy revert dropped the changed account from the dirty set")
		}
		if !legacy && dirty {
			t.Fatal("geth revert kept the changed account in the dirty set")
		}
	}
}

func TestCopyKeepsRevertBehavior(t *testing.T) {
	// A copy must revert the way its original does: under legacy revert, an existing empty account whose only change in
	// the reverted range is a balance change stays dirty and is deleted at Finalise; under geth revert it is kept.
	acc := common.HexToAddress("0xdeadbeef")

	tests := []struct {
		name       string
		legacy     bool
		wantExists bool
	}{
		{name: "legacy revert deletes the emptied account", legacy: true, wantExists: false},
		{name: "geth revert keeps the emptied account", legacy: false, wantExists: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := NewDatabase(rawdb.NewMemoryDatabase())
			seed, _ := New(common.Hash{}, db, nil)
			seed.CreateAccount(acc)
			root, err := seed.Commit(false)
			if err != nil {
				t.Fatalf("failed to commit seed state: %v", err)
			}
			original, err := New(root, db, nil)
			if err != nil {
				t.Fatalf("failed to open seed state: %v", err)
			}
			original.SetLegacyRevert(tt.legacy)

			copied := original.Copy()
			snapshot := copied.Snapshot()
			copied.AddBalance(acc, big.NewInt(1))
			copied.RevertToSnapshot(snapshot)
			copied.Finalise(true)

			if exists := copied.Exist(acc); exists != tt.wantExists {
				t.Errorf("copied state: account exists %t, want %t", exists, tt.wantExists)
			}
		})
	}
}
