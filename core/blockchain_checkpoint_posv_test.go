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
	"bytes"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/params"
)

// checkpointImportLimit bounds an import; the baseline waits up to about 20 minutes (#156).
const checkpointImportLimit = 5 * time.Second

func newCheckpointChain(t *testing.T, e *electionTest, backend posv.PosvBackend, noPrefetch bool) *BlockChain {
	t.Helper()
	engine := posv.New(e.config.Posv, e.db)
	engine.SetBackend(backend)
	cfg := *defaultCacheConfig
	cfg.TrieCleanNoPrefetch = noPrefetch
	bc, err := NewBlockChain(e.db, &cfg, e.config, engine, vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sb, ok := backend.(*stateReadingBackend); ok {
		sb.setChain(bc)
	}
	return bc
}

type importResult struct {
	n       int
	err     error
	took    time.Duration
	blocked bool
}

func (r importResult) String() string {
	if r.blocked {
		return fmt.Sprintf("still blocked after %v", r.took)
	}
	return fmt.Sprintf("n=%d err=%v in %v", r.n, r.err, r.took.Round(time.Millisecond))
}

// importWithin runs InsertChain with a deadline; a blocked chain is left running.
func importWithin(bc *BlockChain, blocks types.Blocks) importResult {
	type done struct {
		n   int
		err error
	}
	ch := make(chan done, 1)
	start := time.Now()
	go func() { n, err := bc.InsertChain(blocks); ch <- done{n, err} }()
	select {
	case r := <-ch:
		return importResult{n: r.n, err: r.err, took: time.Since(start)}
	case <-time.After(checkpointImportLimit):
		return importResult{blocked: true, took: checkpointImportLimit}
	}
}

// crashAfter imports blocks and drops the chain without Stop: their state stays in memory
// only, so a chain reopened on the database repairs its head to genesis, bodies kept.
func crashAfter(t *testing.T, e *electionTest, blocks types.Blocks) {
	t.Helper()
	crashed := newCheckpointChain(t, e, electionTestBackend{}, true)
	insertElectionBlocks(t, crashed, blocks...)
	crashed.StopInsert()
	t.Cleanup(crashed.Stop)
}

// reseal returns b with its header changed by mod and sealed again by the test signer.
func (e *electionTest) reseal(b *types.Block, mod func(*types.Header)) *types.Block {
	h := b.Header()
	mod(h)
	sig, err := crypto.Sign(posv.SealHash(h).Bytes(), e.key)
	if err != nil {
		e.t.Fatal(err)
	}
	copy(h.Extra[len(h.Extra)-posv.ExtraSeal:], sig)
	return types.NewBlockWithHeader(h).WithBody(b.Transactions(), nil)
}

// soloChain returns #1..#n of a chain whose signer is elected alone (set
// ValidatorMaxCount to 1): honest checkpoints list only the signer, C's stake changes
// in every block.
func (e *electionTest) soloChain(n int) types.Blocks {
	return e.soloSide(e.genesis, uint64(n), 70, nil)
}

// soloSide builds a solo branch on parent up to height to; base picks the stakes, so
// branches with another base have other roots. mod may replace each block (forge or
// ghost it) before its children are built.
func (e *electionTest) soloSide(parent *types.Block, to uint64, base int64, mod func(*types.Block) *types.Block) types.Blocks {
	var out types.Blocks
	for parent.NumberU64() < to {
		n := parent.NumberU64() + 1
		var vs []common.Address
		if n%e.config.Posv.Epoch == 0 {
			vs = []common.Address{e.signer}
		}
		parent = e.build(parent, map[common.Address]int64{electionC: base + int64(n%20)}, vs)
		if mod != nil {
			parent = mod(parent)
		}
		out = append(out, parent)
	}
	return out
}

func hasCheckpointRecord(db ethdb.KeyValueReader, b *types.Block) bool {
	return posv.HasCheckpointValidated(db, b.Hash())
}

// checkRejected checks that forged was refused before any head change: it is not
// canonical, has no validation record, and the head is still want.
func checkRejected(t *testing.T, bc *BlockChain, forged *types.Block, want *types.Block, res importResult) {
	t.Helper()
	if res.blocked || res.err == nil {
		t.Errorf("forged checkpoint #%d: %v, want an error", forged.NumberU64(), res)
	}
	if bc.GetCanonicalHash(forged.NumberU64()) == forged.Hash() {
		t.Errorf("forged checkpoint #%d is canonical", forged.NumberU64())
	}
	if hasCheckpointRecord(bc.db, forged) {
		t.Errorf("forged checkpoint #%d has a validation record", forged.NumberU64())
	}
	if head := bc.CurrentBlock(); head.Hash() != want.Hash() {
		t.Errorf("head #%d %x, want #%d %x", head.NumberU64(), head.Hash(), want.NumberU64(), want.Hash())
	}
}

// checkAccepted checks that the import succeeded, cp is canonical with a validation
// record and the head is want.
func checkAccepted(t *testing.T, bc *BlockChain, cp *types.Block, want *types.Block, res importResult) {
	t.Helper()
	if res.blocked || res.err != nil {
		t.Fatalf("checkpoint #%d: %v", cp.NumberU64(), res)
	}
	if bc.GetCanonicalHash(cp.NumberU64()) != cp.Hash() || !hasCheckpointRecord(bc.db, cp) {
		t.Errorf("checkpoint #%d canonical=%v record=%v", cp.NumberU64(), bc.GetCanonicalHash(cp.NumberU64()) == cp.Hash(), hasCheckpointRecord(bc.db, cp))
	}
	if head := bc.CurrentBlock(); head.Hash() != want.Hash() {
		t.Errorf("head #%d, want #%d", head.NumberU64(), want.NumberU64())
	}
}

// ---- 1. Stall shapes (#156) ----

// TestPosvCheckpointStallShapes: every batch shape that waited in VerifyHeaders on the
// baseline returns at once, with prefetch on and off, and checks the checkpoint at import.
func TestPosvCheckpointStallShapes(t *testing.T) {
	shapes := []struct {
		name    string
		crashed int // blocks imported before an unclean stop
		batch   func(blocks types.Blocks, cp *types.Block) types.Blocks
	}{
		{"batch #1..#10", 0, func(b types.Blocks, cp *types.Block) types.Blocks { return append(b, cp) }},
		{"crash at #8, side re-import #5..#10", 8, func(b types.Blocks, cp *types.Block) types.Blocks {
			return append(append(types.Blocks{}, b[4:]...), cp)
		}},
		{"crash at C-1 #9, lone [#10]", 9, func(_ types.Blocks, cp *types.Block) types.Blocks { return types.Blocks{cp} }},
	}
	for _, s := range shapes {
		for _, noPrefetch := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/noprefetch=%v", s.name, noPrefetch), func(t *testing.T) {
				e := newElectionTest(t)
				blocks, cp := checkpointFixture(e)
				if s.crashed > 0 {
					crashAfter(t, e, blocks[:s.crashed])
				}
				bc := newCheckpointChain(t, e, electionTestBackend{}, noPrefetch)
				res := importWithin(bc, s.batch(blocks, cp))
				t.Logf("RESULT %v head=#%v", res, bc.CurrentBlock().Number())
				if res.blocked {
					t.Fatal(res)
				}
				defer bc.Stop()
				checkAccepted(t, bc, cp, cp, res)
				if res.took > time.Second {
					t.Errorf("took %v", res.took)
				}
			})
		}
	}
}

// TestPosvCheckpointRewindReimport: a rewind across checkpoint #10 (SetHead, or an
// unclean stop) followed by a prefetching re-import crossing it.
func TestPosvCheckpointRewindReimport(t *testing.T) {
	t.Run("SetHead", func(t *testing.T) {
		e := newElectionTest(t)
		e.config.Viction.ValidatorMaxCount = 1
		all := e.soloChain(15)
		cp := all[9]
		bc := newCheckpointChain(t, e, electionTestBackend{}, false)
		defer bc.Stop()
		insertElectionBlocks(t, bc, all...)
		if err := bc.SetHead(8); err != nil {
			t.Fatal(err)
		}
		res := importWithin(bc, all[8:])
		t.Logf("RESULT SetHead(8), re-import #9..#15: %v head=#%v", res, bc.CurrentBlock().Number())
		checkAccepted(t, bc, cp, all[14], res)
	})
	t.Run("unclean stop", func(t *testing.T) {
		e := newElectionTest(t)
		e.config.Viction.ValidatorMaxCount = 1
		all := e.soloChain(15)
		cp := all[9]
		crashAfter(t, e, all)
		bc := newCheckpointChain(t, e, electionTestBackend{}, false)
		defer bc.Stop()
		res := importWithin(bc, all[10:])
		t.Logf("RESULT crash at #15, re-import #11..#15: %v head=#%v", res, bc.CurrentBlock().Number())
		checkAccepted(t, bc, cp, all[14], res)
	})
}

// TestPosvCheckpointMultiBatchSideReplay: after an unclean stop, two batches each go
// through a replay or import crossing a checkpoint (#10 in the side-chain replay of the
// first, #20 in the second).
func TestPosvCheckpointMultiBatchSideReplay(t *testing.T) {
	e := newElectionTest(t)
	e.config.Viction.ValidatorMaxCount = 1
	all := e.soloChain(25)
	crashAfter(t, e, all[:24])
	bc := newCheckpointChain(t, e, electionTestBackend{}, false)
	defer bc.Stop()
	executed := countExecutions(bc)
	res := importWithin(bc, all[10:18])
	t.Logf("RESULT batch #11..#18: %v head=#%v", res, bc.CurrentBlock().Number())
	checkAccepted(t, bc, all[9], all[17], res)
	res = importWithin(bc, all[18:])
	t.Logf("RESULT batch #19..#25: %v head=#%v", res, bc.CurrentBlock().Number())
	checkAccepted(t, bc, all[19], all[24], res)
	if executed[10] != 1 || executed[20] != 1 {
		t.Errorf("checkpoints executed #10 %d, #20 %d times, want 1", executed[10], executed[20])
	}
}

// TestPosvCheckpointStopDuringImport: Stop returns while a lone checkpoint is imported
// after a crash at C-1.
func TestPosvCheckpointStopDuringImport(t *testing.T) {
	e := newElectionTest(t)
	blocks, cp := checkpointFixture(e)
	crashAfter(t, e, blocks)
	bc := newCheckpointChain(t, e, electionTestBackend{}, false)
	go bc.InsertChain(types.Blocks{cp})
	time.Sleep(50 * time.Millisecond)
	done := make(chan struct{})
	start := time.Now()
	go func() { bc.Stop(); close(done) }()
	select {
	case <-done:
		t.Logf("RESULT Stop() returned in %v", time.Since(start).Round(time.Millisecond))
	case <-time.After(checkpointImportLimit):
		t.Fatalf("Stop() still blocked after %v", checkpointImportLimit)
	}
}

// ---- 2. Reorg across a stored checkpoint ----

// TestPosvCheckpointForgedChildBatch: forged C' is stored through the side-chain path
// without execution, honest C becomes canonical, then a batch holding only C'+1 arrives.
// C' is never in a batch, so only the parent policy can stop it (E1).
func TestPosvCheckpointForgedChildBatch(t *testing.T) {
	for _, tt := range []struct {
		name          string
		honest, stake map[common.Address]int64
	}{
		{"same root as honest C, no transactions", nil, nil},
		{"same root as honest C, with transactions", map[common.Address]int64{electionC: 72}, map[common.Address]int64{electionC: 72}},
		{"fresh root", map[common.Address]int64{electionC: 72}, map[common.Address]int64{electionC: 73}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newElectionTest(t)
			blocks, _ := checkpointFixture(e)
			cp := e.build(blocks[8], tt.honest, sortedAddresses([]common.Address{electionB, electionA}))
			forged := e.build(blocks[8], tt.stake, []common.Address{e.signer})
			crashAfter(t, e, blocks[:8])
			bc := newCheckpointChain(t, e, electionTestBackend{}, true)
			defer bc.Stop()

			res := importWithin(bc, types.Blocks{blocks[8], forged})
			t.Logf("step1 [#9, C']: %v forgedStored=%v", res, bc.HasBlock(forged.Hash(), 10))
			checkRejected(t, bc, forged, blocks[8], res)
			res = importWithin(bc, types.Blocks{cp})
			checkAccepted(t, bc, cp, cp, res)

			child := e.build(forged, nil, nil)
			res = importWithin(bc, types.Blocks{child})
			t.Logf("RESULT [C'+1] only: %v head=#%v", res, bc.CurrentBlock().Number())
			checkRejected(t, bc, forged, cp, res)
			if bc.GetCanonicalHash(11) == child.Hash() {
				t.Error("child of the forged checkpoint is canonical")
			}
		})
	}
}

// TestPosvCheckpointGhostWalk: after a crash, [C', C'+1] where forged C' claims the
// genesis root. The side-chain walk back must not start the replay at C' (E2).
func TestPosvCheckpointGhostWalk(t *testing.T) {
	e := newElectionTest(t)
	blocks, _ := checkpointFixture(e)
	crashAfter(t, e, blocks)
	forged := e.reseal(e.build(blocks[8], map[common.Address]int64{electionC: 72}, []common.Address{e.signer}),
		func(h *types.Header) { h.Root = e.genesis.Root() })
	child := e.build(forged, map[common.Address]int64{electionC: 75}, nil)
	bc := newCheckpointChain(t, e, electionTestBackend{}, true)
	defer bc.Stop()
	res := importWithin(bc, types.Blocks{forged, child})
	t.Logf("step1 [C', C'+1]: %v head=#%v", res, bc.CurrentBlock().Number())
	res = importWithin(bc, types.Blocks{child})
	t.Logf("RESULT redelivered [C'+1]: %v head=#%v", res, bc.CurrentBlock().Number())
	checkRejected(t, bc, forged, blocks[8], res)
}

// TestPosvCheckpointGhostAboveCheckpoint: a fork from pruned #5 with forged #10' (fresh
// root) under ghost #11', whose root is main #137's. Batch 2 executes on the ghost (E5).
func TestPosvCheckpointGhostAboveCheckpoint(t *testing.T) {
	e := newElectionTest(t)
	e.config.Viction.ValidatorMaxCount = 1
	all := e.soloChain(137)
	var forged *types.Block
	side := e.soloSide(all[4], 140, 50, func(b *types.Block) *types.Block {
		switch b.NumberU64() {
		case 10:
			forged = e.reseal(b, func(h *types.Header) { h.Penalties = posv.EncodePenaltiesForHeader([]common.Address{electionB}) })
			return forged
		case 11:
			return e.reseal(b, func(h *types.Header) { h.Root = all[136].Root() })
		}
		return b
	})
	bc := newCheckpointChain(t, e, electionTestBackend{}, false)
	defer bc.Stop()
	insertElectionBlocks(t, bc, all...)
	res := importWithin(bc, side[:6])
	t.Logf("batch1 [#6'..#11']: %v forgedStored=%v", res, bc.HasBlock(forged.Hash(), 10))
	res = importWithin(bc, side[6:])
	t.Logf("RESULT batch2 [#12'..#140']: %v head=#%v", res, bc.CurrentBlock().Number())
	checkRejected(t, bc, forged, all[136], res)
}

// TestPosvCheckpointHonestDeepFork: an honest heavier fork from pruned #5, in two batches,
// is adopted, and its checkpoints are validated on the way (E4).
func TestPosvCheckpointHonestDeepFork(t *testing.T) {
	e := newElectionTest(t)
	e.config.Viction.ValidatorMaxCount = 1
	all := e.soloChain(137)
	side := e.soloSide(all[4], 140, 50, nil)
	bc := newCheckpointChain(t, e, electionTestBackend{}, false)
	defer bc.Stop()
	insertElectionBlocks(t, bc, all...)
	res := importWithin(bc, side[:10])
	t.Logf("batch1 [#6'..#15']: %v head=#%v", res, bc.CurrentBlock().Number())
	res = importWithin(bc, side[10:])
	t.Logf("RESULT batch2 [#16'..#140']: %v head=#%v", res, bc.CurrentBlock().Number())
	checkAccepted(t, bc, side[4], side[len(side)-1], res)
	for _, b := range side {
		if b.NumberU64()%10 == 0 && !hasCheckpointRecord(e.db, b) {
			t.Errorf("side checkpoint #%d has no record", b.NumberU64())
		}
	}
}

// TestPosvCheckpointExecutedSideRedelivered: honest checkpoint C2, executed while
// canonical and then reorged out (parent state pruned), is re-delivered with a child (E3).
func TestPosvCheckpointExecutedSideRedelivered(t *testing.T) {
	e := newElectionTest(t)
	e.config.Viction.ValidatorMaxCount = 1
	all := e.soloChain(137)
	cp := all[9]
	c2 := e.reseal(cp, func(h *types.Header) { h.Extra[0] ^= 0xff })
	bc := newCheckpointChain(t, e, electionTestBackend{}, false)
	defer bc.Stop()
	insertElectionBlocks(t, bc, append(append(types.Blocks{}, all[:9]...), c2)...)
	insertElectionBlocks(t, bc, all[9:]...)
	t.Logf("C2 record=%v C2 state=%v #9 state=%v", hasCheckpointRecord(e.db, c2), bc.HasState(c2.Root()), bc.HasState(all[8].Root()))
	child := e.build(c2, map[common.Address]int64{electionC: 99}, nil)
	res := importWithin(bc, types.Blocks{c2, child})
	t.Logf("RESULT redeliver executed side [C2, C2+1]: %v", res)
	if res.blocked || res.err != nil {
		t.Errorf("honest executed side checkpoint rejected: %v", res)
	}
	if bc.GetCanonicalHash(10) != cp.Hash() {
		t.Error("canonical checkpoint replaced by a lighter branch")
	}
}

// TestPosvCheckpointCanonicalRedeliveredAfterRestart: canonical #10 re-delivered after a
// restart with head #25 is accepted; attestors are read from state, which at the head
// differs from #10's parent state.
func TestPosvCheckpointCanonicalRedeliveredAfterRestart(t *testing.T) {
	e := newElectionTest(t)
	e.config.Viction.ValidatorMaxCount = 1
	blocks := e.stateCheckpointChain(25)
	bc := newCheckpointChain(t, e, &stateReadingBackend{}, true)
	insertElectionBlocks(t, bc, blocks...)
	bc.Stop()
	bc = newCheckpointChain(t, e, &stateReadingBackend{}, true)
	defer bc.Stop()
	nBad := len(rawdb.ReadAllBadBlocks(e.db))
	res := importWithin(bc, types.Blocks{blocks[9]})
	t.Logf("RESULT re-deliver canonical #10, head #%v: %v", bc.CurrentBlock().Number(), res)
	if res.blocked || res.err != nil || len(rawdb.ReadAllBadBlocks(e.db)) != nBad {
		t.Errorf("canonical known checkpoint rejected: %v", res)
	}
}

// ---- 3. Checkpoint without transactions ----

// TestPosvCheckpointNoTxKnownReplayed: a checkpoint with no transactions keeps its
// parent's root, so it is known with state as soon as its body is stored. Without a
// validation record it is executed (honest) or rejected (forged), never skipped.
func TestPosvCheckpointNoTxKnownReplayed(t *testing.T) {
	for _, honest := range []bool{true, false} {
		t.Run(fmt.Sprintf("honest=%v", honest), func(t *testing.T) {
			e := newElectionTest(t)
			e.config.Viction.ValidatorMaxCount = 1
			blocks := e.soloChain(9)
			cp := e.build(blocks[8], nil, []common.Address{e.signer})
			if !honest {
				cp = e.reseal(cp, func(h *types.Header) { h.Penalties = posv.EncodePenaltiesForHeader([]common.Address{electionB}) })
			}
			if cp.Root() != blocks[8].Root() {
				t.Fatal("fixture: checkpoint changes the state")
			}
			child := e.build(cp, nil, nil)
			bc := newCheckpointChain(t, e, electionTestBackend{}, false)
			defer bc.Stop()
			insertElectionBlocks(t, bc, blocks...)
			if err := bc.writeBlockWithoutState(cp, new(big.Int).Add(bc.GetTd(blocks[8].Hash(), 9), cp.Difficulty())); err != nil {
				t.Fatal(err)
			}
			if !bc.HasBlockAndState(cp.Hash(), 10) {
				t.Fatal("fixture: checkpoint not known with state")
			}
			executed := countExecutions(bc)
			res := importWithin(bc, types.Blocks{cp, child})
			t.Logf("RESULT [C, C+1] with C known, no record: %v executed C %d times", res, executed[10])
			if honest {
				checkAccepted(t, bc, cp, child, res)
				if executed[10] != 1 {
					t.Errorf("checkpoint executed %d times, want 1", executed[10])
				}
			} else {
				checkRejected(t, bc, cp, blocks[8], res)
			}
		})
	}
}

// ---- 4. Miner path ----

// TestPosvCheckpointMinerWrite: the miner writes its blocks with WriteBlockWithState and
// never runs PreBlockProcess. The writer validates a checkpoint before writing it.
func TestPosvCheckpointMinerWrite(t *testing.T) {
	for _, honest := range []bool{true, false} {
		t.Run(fmt.Sprintf("honest=%v", honest), func(t *testing.T) {
			e := newElectionTest(t)
			blocks, cp := checkpointFixture(e)
			if !honest {
				cp = e.build(blocks[8], map[common.Address]int64{electionC: 72}, []common.Address{e.signer})
			}
			bc := newCheckpointChain(t, e, electionTestBackend{}, false)
			defer bc.Stop()
			insertElectionBlocks(t, bc, blocks...)
			statedb, err := bc.StateAt(blocks[8].Root())
			if err != nil {
				t.Fatal(err)
			}
			// A processor that is not the chain's, as the miner's: no import-time check.
			receipts, logs, _, err := bc.Processor().Process(cp, statedb, bc.VictionProcessor().Copy(), vm.Config{})
			if err != nil {
				t.Fatal(err)
			}
			status, err := bc.WriteBlockWithState(cp, receipts, logs, statedb, true)
			t.Logf("RESULT WriteBlockWithState honest=%v: status=%v err=%v record=%v", honest, status, err, hasCheckpointRecord(e.db, cp))
			if honest {
				checkAccepted(t, bc, cp, cp, importResult{err: err})
				return
			}
			checkRejected(t, bc, cp, blocks[8], importResult{err: err})
			if bc.HasBlock(cp.Hash(), 10) {
				t.Error("forged checkpoint written")
			}
		})
	}
}

// ---- 5. Validation evidence ----

// recordOrderDB notes, when a validation record is put, whether the checkpoint's state
// is already committed.
type recordOrderDB struct {
	ethdb.Database
	mu        sync.Mutex
	bc        *BlockChain
	roots     map[common.Hash]common.Hash // checkpoint hash -> root
	committed map[common.Hash]bool
}

func (db *recordOrderDB) Put(key []byte, value []byte) error {
	if prefix := []byte("posv-checkpoint-valid-"); bytes.HasPrefix(key, prefix) {
		db.mu.Lock()
		hash := common.BytesToHash(key[len(prefix):])
		db.committed[hash] = db.bc.HasState(db.roots[hash])
		db.mu.Unlock()
	}
	return db.Database.Put(key, value)
}

// TestPosvCheckpointRecordAfterCommit: the record is written only after the checkpoint's
// state is committed, and not when execution fails after the fields were validated.
func TestPosvCheckpointRecordAfterCommit(t *testing.T) {
	e := newElectionTest(t)
	blocks, cp := checkpointFixture(e)
	db := &recordOrderDB{Database: e.db, roots: map[common.Hash]common.Hash{}, committed: map[common.Hash]bool{}}
	e.db = db
	bc := newCheckpointChain(t, e, electionTestBackend{}, false)
	defer bc.Stop()
	db.bc = bc
	insertElectionBlocks(t, bc, blocks...)

	// Valid fields, wrong state root: validated at import, then execution fails.
	badRoot := e.reseal(cp, func(h *types.Header) { h.Root = common.HexToHash("0xbad") })
	db.roots[badRoot.Hash()] = badRoot.Root()
	res := importWithin(bc, types.Blocks{badRoot})
	t.Logf("RESULT valid fields, bad root: %v record=%v", res, hasCheckpointRecord(db, badRoot))
	checkRejected(t, bc, badRoot, blocks[8], res)

	db.roots[cp.Hash()] = cp.Root()
	res = importWithin(bc, types.Blocks{cp})
	checkAccepted(t, bc, cp, cp, res)
	db.mu.Lock()
	defer db.mu.Unlock()
	t.Logf("RESULT record put with state committed: %v", db.committed)
	if committed, ok := db.committed[cp.Hash()]; !ok || !committed {
		t.Errorf("record of #10 put=%v with state committed=%v", ok, committed)
	}
	if _, ok := db.committed[badRoot.Hash()]; ok {
		t.Error("record put for a checkpoint whose execution failed")
	}
}

// TestPosvCheckpointRecordRestartAndRuleset: a record survives a restart, so a re-delivered
// checkpoint and the next block execute nothing again; a record of another ruleset counts
// as absent, so the checkpoint is replayed and recorded anew.
func TestPosvCheckpointRecordRestartAndRuleset(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(fmt.Sprintf("staleRuleset=%v", stale), func(t *testing.T) {
			e := newElectionTest(t)
			e.config.Viction.ValidatorMaxCount = 1
			all := e.soloChain(16)
			cp := all[9]
			bc := newCheckpointChain(t, e, electionTestBackend{}, false)
			insertElectionBlocks(t, bc, all[:15]...)
			bc.Stop()
			if stale {
				if err := e.db.Put(append([]byte("posv-checkpoint-valid-"), cp.Hash().Bytes()...), []byte{posv.CheckpointRuleset - 1}); err != nil {
					t.Fatal(err)
				}
			}
			bc = newCheckpointChain(t, e, electionTestBackend{}, false)
			defer bc.Stop()
			if got := posv.HasCheckpointValidated(e.db, cp.Hash()); got == stale {
				t.Fatalf("record valid after restart = %v", got)
			}
			executed := countExecutions(bc)
			res := importWithin(bc, types.Blocks{cp})
			t.Logf("RESULT re-deliver #10 after restart: %v executed #10 %d times", res, executed[10])
			if res.err != nil || res.blocked {
				t.Fatal(res)
			}
			res = importWithin(bc, all[15:])
			t.Logf("RESULT import #16: %v executed=%v", res, executed)
			checkAccepted(t, bc, cp, all[15], res)
			if want := map[bool]int{false: 0, true: 1}[stale]; executed[10] != want || executed[16] != 1 {
				t.Errorf("executed #10 %d times (want %d), #16 %d times (want 1)", executed[10], want, executed[16])
			}
		})
	}
}

// ---- 6. Fast-sync pivot anchor ----

// TestPosvCheckpointFastSyncAnchor: blocks #1..#15 arrive by fast sync and #15 is the
// committed pivot. Checkpoint #10 on the pivot's ancestry is accepted without a record,
// a checkpoint of another branch is not; import from the pivot validates #20; a rewind
// below the pivot re-imports.
func TestPosvCheckpointFastSyncAnchor(t *testing.T) {
	const pivot = 15
	e := newElectionTest(t)
	e.config.Viction.ValidatorMaxCount = 1
	all := e.soloChain(25)
	sideCp := e.soloSide(all[4], 10, 50, nil)[4]

	fresh := copyDatabase(t, e.db) // genesis only, as a node starting fast sync
	// A clean stop persists the states of the head (#15, the pivot) and #14 only.
	archive := newCheckpointChain(t, e, electionTestBackend{}, true)
	insertElectionBlocks(t, archive, all[:pivot]...)
	receipts := make([]types.Receipts, pivot)
	for i := range receipts {
		receipts[i] = archive.GetReceiptsByHash(all[i].Hash())
	}
	archive.Stop()
	it := e.db.NewIterator(nil, nil)
	for it.Next() {
		if len(it.Key()) == common.HashLength { // hash-keyed trie nodes, standing in for state sync
			if err := fresh.Put(it.Key(), it.Value()); err != nil {
				t.Fatal(err)
			}
		}
	}
	it.Release()
	e.db = fresh

	bc := newCheckpointChain(t, e, electionTestBackend{}, false)
	defer bc.Stop()
	// Stored as the header sync stores them; the fixture carries no attestor signatures.
	if _, err := bc.hc.InsertHeaderChain(headersOf(all[:pivot]), time.Now()); err != nil {
		t.Fatalf("insert headers: %v", err)
	}
	if _, err := bc.InsertReceiptChain(all[:pivot], receipts, 0); err != nil {
		t.Fatalf("insert receipts: %v", err)
	}
	if bc.posvCheckpointAccepted(all[9].Hash(), 10) {
		t.Fatal("checkpoint #10 accepted before the pivot is committed")
	}
	if err := bc.FastSyncCommitHead(all[pivot-1].Hash()); err != nil {
		t.Fatalf("commit pivot: %v", err)
	}
	if err := bc.writeBlockWithoutState(sideCp, new(big.Int).Add(bc.GetTd(all[3].Hash(), 4), big.NewInt(6))); err != nil {
		t.Fatal(err)
	}
	t.Logf("RESULT anchored: #10=%v side #10'=%v", bc.posvCheckpointAccepted(all[9].Hash(), 10), bc.posvCheckpointAccepted(sideCp.Hash(), 10))
	if !bc.posvCheckpointAccepted(all[9].Hash(), 10) || hasCheckpointRecord(e.db, all[9]) {
		t.Error("checkpoint #10 below the pivot not accepted by the anchor alone")
	}
	if bc.posvCheckpointAccepted(sideCp.Hash(), 10) {
		t.Error("checkpoint of another branch accepted by the anchor")
	}

	executed := countExecutions(bc)
	res := importWithin(bc, all[pivot:])
	t.Logf("RESULT import #16..#25 from the pivot: %v", res)
	checkAccepted(t, bc, all[19], all[24], res)
	for n := 1; n <= pivot; n++ {
		if executed[uint64(n)] != 0 {
			t.Errorf("fast-synced #%d executed", n)
		}
	}

	if err := bc.SetHead(pivot - 3); err != nil {
		t.Fatal(err)
	}
	t.Logf("SetHead(%d): head block #%v, fast block #%v", pivot-3, bc.CurrentBlock().Number(), bc.CurrentFastBlock().Number())
	if bc.CurrentBlock().NumberU64() >= pivot-3 && bc.HasState(all[pivot-4].Root()) {
		t.Fatal("fixture: state below the pivot available")
	}
	res = importWithin(bc, all)
	t.Logf("RESULT re-import #1..#25 after a rewind below the pivot: %v head=#%v", res, bc.CurrentBlock().Number())
	checkAccepted(t, bc, all[19], all[24], res)
}

// TestPosvCheckpointReorgSeam: a known block whose branch holds a checkpoint without a
// validation record is not made canonical by writeKnownBlock, the head does not change.
func TestPosvCheckpointReorgSeam(t *testing.T) {
	e := newElectionTest(t)
	e.config.Viction.ValidatorMaxCount = 1
	all := e.soloChain(10)
	side := e.soloSide(all[7], 12, 50, nil) // #9'..#12', checkpoint #10'
	bc := newCheckpointChain(t, e, electionTestBackend{}, false)
	defer bc.Stop()
	insertElectionBlocks(t, bc, all...)
	td := bc.GetTd(all[7].Hash(), 8)
	for _, b := range side {
		td = new(big.Int).Add(td, b.Difficulty())
		if err := bc.writeBlockWithoutState(b, td); err != nil {
			t.Fatal(err)
		}
	}
	bc.chainmu.Lock()
	err := bc.writeKnownBlock(side[3])
	bc.chainmu.Unlock()
	t.Logf("RESULT writeKnownBlock(#12') over unrecorded #10': %v head=#%v", err, bc.CurrentBlock().Number())
	if !errors.Is(err, errCheckpointNotAccepted) || bc.CurrentBlock().Hash() != all[9].Hash() || bc.GetCanonicalHash(10) != all[9].Hash() {
		t.Errorf("reorg onto unrecorded checkpoint: err %v head #%v", err, bc.CurrentBlock().Number())
	}
}

// ---- 7. Data availability ----

// TestPosvCheckpointReplayStartUnavailable: when the walk back of a side-chain replay finds
// no ancestor to execute from, import fails with ErrReplayStateUnavailable and no bad block.
func TestPosvCheckpointReplayStartUnavailable(t *testing.T) {
	e := newElectionTest(t)
	blocks, cp := checkpointFixture(e)
	crashAfter(t, e, blocks)
	rawdb.DeleteHeader(e.db, blocks[2].Hash(), 3)
	bc := newCheckpointChain(t, e, electionTestBackend{}, false)
	defer bc.Stop()
	res := importWithin(bc, types.Blocks{cp})
	t.Logf("RESULT lone [#10], header #3 missing: %v head=#%v badBlocks=%d", res, bc.CurrentBlock().Number(), len(rawdb.ReadAllBadBlocks(e.db)))
	if !errors.Is(res.err, ErrReplayStateUnavailable) {
		t.Errorf("err = %v, want ErrReplayStateUnavailable", res.err)
	}
	if len(rawdb.ReadAllBadBlocks(e.db)) != 0 {
		t.Error("missing data reported as a bad block")
	}
	if bc.GetCanonicalHash(10) == cp.Hash() {
		t.Error("checkpoint canonical without validation")
	}
}

// ---- state-reading backend ----

// stateReadingBackend reads attestors ([stake of C]) and, before TIPSigning, penalties
// ([C] if that stake is odd) from the given state, or the head state when none is given.
type stateReadingBackend struct {
	electionTestBackend
	mu sync.Mutex
	bc *BlockChain
}

func (b *stateReadingBackend) setChain(bc *BlockChain) { b.mu.Lock(); b.bc = bc; b.mu.Unlock() }

func (b *stateReadingBackend) stakeC(st *state.StateDB) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if st == nil {
		if b.bc == nil {
			return 0, errors.New("no chain")
		}
		var err error
		if st, err = b.bc.State(); err != nil {
			return 0, err
		}
	}
	return st.GetState(common.HexToAddress("0x88"), candidateCapSlot(electionC)).Big().Int64(), nil
}

func (b *stateReadingBackend) PosvGetAttestors(_ *types.Header, _ []common.Address, _ *params.VictionConfig, st *state.StateDB) ([]int64, error) {
	v, err := b.stakeC(st)
	if err != nil {
		return nil, err
	}
	return []int64{v}, nil
}

func (b *stateReadingBackend) PosvGetPenalties(h *types.Header, _ []common.Address, config *params.ChainConfig, _ *params.PosvConfig, _ *params.VictionConfig, _ consensus.ChainReader, st *state.StateDB) ([]common.Address, error) {
	if config.IsTIPSigning(h.Number) {
		return []common.Address{}, nil
	}
	v, err := b.stakeC(st)
	if err != nil {
		return nil, err
	}
	return stakePenalties(v), nil
}

func stakePenalties(stake int64) []common.Address {
	if stake%2 == 1 {
		return []common.Address{electionC}
	}
	return []common.Address{}
}

// stateCheckpointChain builds #1..#n of the solo chain whose checkpoints carry the
// penalties and attestors stateReadingBackend computes from the parent state.
func (e *electionTest) stateCheckpointChain(n int) types.Blocks {
	var out types.Blocks
	parent := e.genesis
	for i := uint64(1); i <= uint64(n); i++ {
		var vs []common.Address
		if i%e.config.Posv.Epoch == 0 {
			vs = []common.Address{e.signer}
		}
		blk := e.build(parent, map[common.Address]int64{electionC: 70 + int64(i%20)}, vs)
		if vs != nil {
			st, err := state.New(parent.Root(), e.builder.StateCache(), nil)
			if err != nil {
				e.t.Fatal(err)
			}
			v := st.GetState(e.contract, candidateCapSlot(electionC)).Big().Int64()
			blk = e.reseal(blk, func(h *types.Header) {
				if !e.config.IsTIPSigning(h.Number) {
					h.Penalties = posv.EncodePenaltiesForHeader(stakePenalties(v))
				}
				h.NewAttestors = posv.EncodeAttestorsForHeader([]int64{v})
			})
		}
		out = append(out, blk)
		parent = blk
	}
	return out
}

// copyDatabase returns an in-memory copy of db.
func copyDatabase(t *testing.T, db ethdb.Database) ethdb.Database {
	t.Helper()
	out := rawdb.NewMemoryDatabase()
	it := db.NewIterator(nil, nil)
	defer it.Release()
	for it.Next() {
		if err := out.Put(it.Key(), it.Value()); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// TestPosvCheckpointInterruptedFastSync reports, without asserting a fix, what happens when the
// pivot anchor is stored but the full head never reached it: headers #1..#25 and bodies with
// receipts #1..#15 are stored, the anchor names #15, the full head is genesis (a stop between
// the anchor write and the head update of FastSyncCommitHead). A restart then a full import of
// #1..#25 follows, then a rewind to #5.
func TestPosvCheckpointInterruptedFastSync(t *testing.T) {
	const pivot = 15
	e := newElectionTest(t)
	e.config.Viction.ValidatorMaxCount = 1
	all := e.soloChain(25)
	fresh := copyDatabase(t, e.db)
	archive := newCheckpointChain(t, e, electionTestBackend{}, true)
	insertElectionBlocks(t, archive, all[:pivot]...)
	receipts := make([]types.Receipts, pivot)
	for i := range receipts {
		receipts[i] = archive.GetReceiptsByHash(all[i].Hash())
	}
	archive.Stop()
	e.db = fresh

	bc := newCheckpointChain(t, e, electionTestBackend{}, false)
	if _, err := bc.hc.InsertHeaderChain(headersOf(all), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := bc.InsertReceiptChain(all[:pivot], receipts, 0); err != nil {
		t.Fatal(err)
	}
	if err := posv.WriteTrustAnchor(e.db, all[pivot-1].Hash()); err != nil {
		t.Fatal(err)
	}
	bc.Stop()

	bc = newCheckpointChain(t, e, electionTestBackend{}, false)
	defer bc.Stop()
	anchor, _ := posv.ReadTrustAnchor(e.db)
	t.Logf("RESULT restart: head=#%v fast=#%v header=#%v anchor=#15? %v #10 accepted=%v", bc.CurrentBlock().Number(), bc.CurrentFastBlock().Number(), bc.CurrentHeader().Number, anchor == all[pivot-1].Hash(), bc.posvCheckpointAccepted(all[9].Hash(), 10))

	executed := countExecutions(bc)
	res := importWithin(bc, all)
	t.Logf("RESULT full import #1..#25: %v head=#%v executed=%d blocks, records #10=%v #20=%v", res, bc.CurrentBlock().Number(), len(executed), hasCheckpointRecord(e.db, all[9]), hasCheckpointRecord(e.db, all[19]))
	if res.err != nil || res.blocked || bc.CurrentBlock().Hash() != all[24].Hash() {
		t.Fatalf("import after an interrupted fast sync: %v", res)
	}
	if err := bc.SetHead(5); err != nil {
		t.Fatal(err)
	}
	anchor, _ = posv.ReadTrustAnchor(e.db)
	t.Logf("RESULT SetHead(5): head=#%v anchor=#5? %v", bc.CurrentBlock().Number(), anchor == all[4].Hash())
}
