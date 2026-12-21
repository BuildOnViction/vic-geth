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
	"fmt"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/ethdb"
)

// openChain opens a PoSV chain on e.db, archive (every state flushed) or default. Snapshots
// are off, so a head-state repair rewinds to the latest block with state, not to the
// snapshot disk layer.
func openChain(t *testing.T, e *electionTest, archive bool) *BlockChain {
	t.Helper()
	engine := posv.New(e.config.Posv, e.db)
	engine.SetBackend(electionTestBackend{})
	cfg := *defaultCacheConfig
	cfg.TrieDirtyDisabled = archive
	cfg.SnapshotLimit = 0
	bc, err := NewBlockChain(e.db, &cfg, e.config, engine, vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return bc
}

// makeOldDatadir deletes every key a binary without checkpoint records never writes: checkpoint
// records, the validation-schema mark and the anchors.
func makeOldDatadir(t *testing.T, db ethdb.Database) {
	t.Helper()
	var keys [][]byte
	it := db.NewIterator([]byte("posv-checkpoint-valid-"), nil)
	for it.Next() {
		keys = append(keys, append([]byte{}, it.Key()...))
	}
	it.Release()
	keys = append(keys, []byte("posv-validation-schema"), []byte("posv-trust-anchor-compat"), []byte("posv-trust-anchor"))
	for _, k := range keys {
		if err := db.Delete(k); err != nil {
			t.Fatal(err)
		}
	}
}

func countRecords(db ethdb.Database) int {
	n := 0
	it := db.NewIterator([]byte("posv-checkpoint-valid-"), nil)
	for it.Next() {
		n++
	}
	it.Release()
	return n
}

// A datadir written by a binary without checkpoint records gets its repaired full head as compat anchor and
// no records; the next checkpoint imports, executes only the blocks above the anchor and
// is recorded.
func TestPosvCompatAnchorOldDatadir(t *testing.T) {
	for _, crash := range []bool{false, true} {
		t.Run(fmt.Sprintf("uncleanStopAbove=%v", crash), func(t *testing.T) {
			e := newElectionTest(t)
			e.config.Viction.ValidatorMaxCount = 1
			all := e.soloChain(30)
			old := openChain(t, e, false)
			insertElectionBlocks(t, old, all[:20]...)
			old.Stop() // persists the state of head #20
			wantHead := all[19]
			if crash { // #21..#25 stored, their state lost: the repair rewinds to #20
				crashed := openChain(t, e, false)
				insertElectionBlocks(t, crashed, all[20:25]...)
				crashed.StopInsert()
				t.Cleanup(crashed.Stop)
			} else {
				old = openChain(t, e, false)
				insertElectionBlocks(t, old, all[20:25]...)
				old.Stop()
				wantHead = all[24]
			}
			makeOldDatadir(t, e.db)

			bc := openChain(t, e, false)
			defer bc.Stop()
			anchor, number, ok := posv.ReadCompatAnchor(e.db)
			if !ok || anchor != wantHead.Hash() || number != wantHead.NumberU64() || bc.CurrentBlock().Hash() != wantHead.Hash() {
				t.Fatalf("compat anchor = (#%d %x, %v), want repaired head #%d", number, anchor, ok, wantHead.NumberU64())
			}
			if !posv.HasValidationSchema(e.db) || countRecords(e.db) != 0 {
				t.Fatal("startup must write the mark and no records")
			}
			executed := countExecutions(bc)
			res := importWithin(bc, all[20:])
			checkAccepted(t, bc, all[29], all[29], res)
			// #21..#25 may run again to rebuild pruned state; nothing at or below #20 may.
			for n := uint64(1); n <= 30; n++ {
				if (n <= 20 && executed[n] != 0) || (n > 25 && executed[n] != 1) {
					t.Errorf("#%d executed %d times", n, executed[n])
				}
			}
			if isCheckpointValidated(e.db, all[9]) || isCheckpointValidated(e.db, all[19]) {
				t.Error("records backfilled below the anchor")
			}
		})
	}
}

// A fresh datadir only gets the mark; a restart of a marked datadir whose checkpoints are
// all recorded adds no anchor.
func TestPosvCompatAnchorFreshDatadir(t *testing.T) {
	e := newElectionTest(t)
	e.config.Viction.ValidatorMaxCount = 1
	all := e.soloChain(25)
	bc := openChain(t, e, false)
	_, _, ok := posv.ReadCompatAnchor(e.db)
	if !posv.HasValidationSchema(e.db) || ok {
		t.Fatal("fresh datadir: want the mark and no anchor")
	}
	insertElectionBlocks(t, bc, all...)
	bc.Stop()
	bc = openChain(t, e, false)
	defer bc.Stop()
	_, _, ok = posv.ReadCompatAnchor(e.db)
	if ok || countRecords(e.db) != 2 {
		t.Fatal("marked datadir: want no anchor and records #10, #20")
	}
}

// anchoredDatadir builds an archive chain #1..#25 without records and anchors it at #25, with
// the compat anchor (old datadir on first open) or the fast-sync pivot anchor, and opens it.
func anchoredDatadir(t *testing.T, e *electionTest, all types.Blocks, pivot bool) *BlockChain {
	t.Helper()
	old := openChain(t, e, true)
	insertElectionBlocks(t, old, all[:25]...)
	old.Stop()
	makeOldDatadir(t, e.db)
	if pivot {
		if err := posv.WriteValidationSchema(e.db); err != nil {
			t.Fatal(err)
		}
		if err := posv.WriteTrustAnchor(e.db, all[24].Hash()); err != nil {
			t.Fatal(err)
		}
	}
	return openChain(t, e, true)
}

// readAnchor returns the anchor of the given kind, if any.
func readAnchor(bc *BlockChain, pivot bool) (common.Hash, bool) {
	if pivot {
		return posv.ReadTrustAnchor(bc.db)
	}
	hash, number, ok := posv.ReadCompatAnchor(bc.db)
	if header := bc.GetHeaderByHash(hash); ok && (header == nil || header.Number.Uint64() != number) {
		return common.Hash{}, false // stored number must match the anchor's header
	}
	return hash, ok
}

// A rewind below an anchor (#25) lowers the anchor to the new head (#12), its canonical
// ancestor, so the kept history stays trusted: a re-import on the same branch executes only
// the blocks above #12 and records #20 and #30; #10 is neither executed nor given a record.
// A restart keeps the lowered anchor: #10 is still accepted through it, so nothing is
// re-anchored.
func TestPosvAnchorRewindBelow(t *testing.T) {
	for _, pivot := range []bool{false, true} {
		t.Run(fmt.Sprintf("pivot=%v", pivot), func(t *testing.T) {
			e := newElectionTest(t)
			e.config.Viction.ValidatorMaxCount = 1
			all := e.soloChain(30)
			bc := anchoredDatadir(t, e, all, pivot)
			if anchor, ok := readAnchor(bc, pivot); !ok || anchor != all[24].Hash() {
				t.Fatal("fixture: no anchor at #25")
			}
			if err := bc.SetHead(12); err != nil {
				t.Fatal(err)
			}
			anchor, _ := readAnchor(bc, pivot)
			if bc.CurrentBlock().NumberU64() != 12 || anchor != all[11].Hash() || !bc.posvCheckpointAccepted(all[9].Hash(), 10) {
				t.Fatal("rewind did not lower the anchor to the new head")
			}
			bc.Stop()
			bc = openChain(t, e, true)
			defer bc.Stop()
			if anchor, _ := readAnchor(bc, pivot); anchor != all[11].Hash() {
				t.Fatalf("restart moved the anchor to %x, want #12", anchor)
			}
			if !pivot {
				if _, _, ok := posv.ReadCompatAnchor(e.db); !ok {
					t.Fatal("restart dropped the compat anchor")
				}
			} else if _, _, ok := posv.ReadCompatAnchor(e.db); ok {
				t.Fatal("restart with every checkpoint accepted created a compat anchor")
			}

			executed := countExecutions(bc)
			res := importWithin(bc, all[12:])
			checkAccepted(t, bc, all[29], all[29], res)
			for n := uint64(1); n <= 30; n++ {
				if (n <= 12 && executed[n] != 0) || (n > 12 && executed[n] != 1) {
					t.Errorf("#%d executed %d times", n, executed[n])
				}
			}
			if !isCheckpointValidated(e.db, all[19]) || isCheckpointValidated(e.db, all[9]) {
				t.Errorf("records: #20=%v #10=%v, want #20 only", isCheckpointValidated(e.db, all[19]), isCheckpointValidated(e.db, all[9]))
			}
		})
	}
}

// After a rewind below the anchor, a branch forking below the lowered anchor (#4) is not
// trusted: its checkpoint #10' is executed and validated, a forged #10' is rejected before the
// head (#12) changes.
func TestPosvAnchorRewindBranchSwitch(t *testing.T) {
	for _, pivot := range []bool{false, true} {
		for _, forged := range []bool{false, true} {
			t.Run(fmt.Sprintf("pivot=%v/forged=%v", pivot, forged), func(t *testing.T) {
				e := newElectionTest(t)
				e.config.Viction.ValidatorMaxCount = 1
				all := e.soloChain(30)
				side := e.soloSide(all[3], 30, 50, func(b *types.Block) *types.Block {
					if forged && b.NumberU64() == 10 {
						return e.reseal(b, func(h *types.Header) { h.Penalties = posv.EncodePenaltiesForHeader([]common.Address{electionB}) })
					}
					return b
				})
				bc := anchoredDatadir(t, e, all, pivot)
				defer bc.Stop()
				if err := bc.SetHead(12); err != nil {
					t.Fatal(err)
				}
				if bc.posvCheckpointAccepted(side[5].Hash(), 10) {
					t.Fatal("side checkpoint below the lowered anchor accepted without validation")
				}
				executed := countExecutions(bc)
				res := importWithin(bc, side)
				if forged {
					checkRejected(t, bc, side[5], all[11], res)
					return
				}
				checkAccepted(t, bc, side[5], side[len(side)-1], res)
				if executed[10] != 1 {
					t.Errorf("#10' executed %d times, want 1", executed[10])
				}
			})
		}
	}
}

// A binary without checkpoint records stored a side branch #5'..#12' with checkpoint #10'. A switch to that
// branch below the compat anchor (#25) must execute and validate #10', never trust it.
func TestPosvCompatAnchorBranchSwitch(t *testing.T) {
	for _, forged := range []bool{false, true} {
		t.Run(fmt.Sprintf("forged=%v", forged), func(t *testing.T) {
			e := newElectionTest(t)
			e.config.Viction.ValidatorMaxCount = 1
			all := e.soloChain(25)
			side := e.soloSide(all[3], 30, 50, func(b *types.Block) *types.Block {
				if forged && b.NumberU64() == 10 {
					return e.reseal(b, func(h *types.Header) { h.Penalties = posv.EncodePenaltiesForHeader([]common.Address{electionB}) })
				}
				return b
			})
			sideCp := side[5]
			old := openChain(t, e, true)
			insertElectionBlocks(t, old, all...)
			td := old.GetTd(all[3].Hash(), 4)
			for _, b := range side[:8] { // #5'..#12', stored without state as a lighter side chain
				td = new(big.Int).Add(td, b.Difficulty())
				if err := old.writeBlockWithoutState(b, td); err != nil {
					t.Fatal(err)
				}
			}
			old.Stop()
			makeOldDatadir(t, e.db)

			bc := openChain(t, e, true)
			defer bc.Stop()
			if bc.posvCheckpointAccepted(sideCp.Hash(), 10) {
				t.Fatal("side checkpoint below the anchor accepted without validation")
			}
			executed := countExecutions(bc)
			res := importWithin(bc, side[8:])
			if forged {
				checkRejected(t, bc, sideCp, all[24], res)
				return
			}
			checkAccepted(t, bc, sideCp, side[len(side)-1], res)
			if executed[10] != 1 {
				t.Errorf("#10' executed %d times, want 1", executed[10])
			}
		})
	}
}

// A marked datadir is downgraded: the old binary extends it from #12 to #25 across
// checkpoint #20 without a record, and stores a side branch #5'..#12'. On the next start
// the upgraded binary anchors #25 when the checkpoints below the unrecorded ones are
// accepted (by record, by the first upgrade's anchor, or genesis when the old binary also
// replaced #10), so the miner seals #26 on it and an import executes nothing below it. The
// side checkpoint #10' stays untrusted and no record is backfilled. A record of an older
// ruleset below #20 must still be replayed: no anchor, the miner waits for an import.
func TestPosvCompatAnchorDowngradeUpgrade(t *testing.T) {
	for _, base := range []string{"record", "genesis", "compatAnchor", "staleRuleset"} {
		t.Run("base="+base, func(t *testing.T) {
			e := newElectionTest(t)
			e.config.Viction.ValidatorMaxCount = 1
			all := e.soloChain(30)
			side := e.soloSide(all[3], 12, 50, nil)
			bc := openChain(t, e, true)
			insertElectionBlocks(t, bc, all[:12]...)
			bc.Stop()
			if base == "compatAnchor" { // the first upgrade anchored #12, no records below
				makeOldDatadir(t, e.db)
				openChain(t, e, true).Stop()
			}
			// The old binary keeps the mark and the anchors and writes no record.
			old := openChain(t, e, true)
			insertElectionBlocks(t, old, all[12:25]...)
			td := old.GetTd(all[3].Hash(), 4)
			for _, b := range side {
				td = new(big.Int).Add(td, b.Difficulty())
				if err := old.writeBlockWithoutState(b, td); err != nil {
					t.Fatal(err)
				}
			}
			old.Stop()
			unrecorded := []*types.Block{all[19], side[5]}
			if base == "genesis" { // the old binary also rewrote #10
				unrecorded = append(unrecorded, all[9])
			}
			for _, cp := range unrecorded {
				if err := e.db.Delete(append([]byte("posv-checkpoint-valid-"), cp.Hash().Bytes()...)); err != nil {
					t.Fatal(err)
				}
			}
			if base == "staleRuleset" { // #10 was recorded by a binary of an older ruleset
				if err := e.db.Put(append([]byte("posv-checkpoint-valid-"), all[9].Hash().Bytes()...), []byte{posv.CheckpointRuleset - 1}); err != nil {
					t.Fatal(err)
				}
			}

			bc = openChain(t, e, true)
			defer bc.Stop()
			anchor, number, ok := posv.ReadCompatAnchor(e.db)
			err := minerWrite(t, bc, all[25])
			if bc.posvCheckpointAccepted(side[5].Hash(), 10) {
				t.Error("side checkpoint #10' accepted without validation")
			}
			if base == "staleRuleset" {
				if (ok && anchor == all[24].Hash()) || bc.posvCheckpointAccepted(all[19].Hash(), 20) || !errors.Is(err, ErrUnacceptedBase) {
					t.Fatal("stale ruleset record below #20: want no anchor at #25 and ErrUnacceptedBase")
				}
				executed := countExecutions(bc)
				res := importWithin(bc, all[25:26])
				checkAccepted(t, bc, all[19], all[25], res)
				if executed[10] != 1 || executed[20] != 1 {
					t.Errorf("replay executed #10 %d and #20 %d times, want 1", executed[10], executed[20])
				}
				return
			}
			if !ok || anchor != all[24].Hash() || number != 25 {
				t.Fatalf("compat anchor = (#%d %x, %v), want #25", number, anchor, ok)
			}
			if err != nil || bc.CurrentBlock().Hash() != all[25].Hash() {
				t.Fatalf("miner write #26: err=%v head=#%v", err, bc.CurrentBlock().Number())
			}
			if isCheckpointValidated(e.db, all[19]) {
				t.Error("record backfilled for #20")
			}
			executed := countExecutions(bc)
			res := importWithin(bc, all[26:])
			checkAccepted(t, bc, all[29], all[29], res)
			for n := uint64(1); n <= 26; n++ {
				if executed[n] != 0 {
					t.Errorf("#%d executed %d times, want 0", n, executed[n])
				}
			}
		})
	}
}
