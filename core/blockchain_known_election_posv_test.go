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
	"strings"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/log"
)

// knownGapTest is an electionTest chain whose empty gap block keeps the state root of
// an earlier block, so it can be stored without state and later skipped as known.
type knownGapTest struct {
	*electionTest
	blocks     []*types.Block // up to the checkpoint's parent: the first raises C's stake, the others are empty
	gap        *types.Block
	want       []common.Address // election of the gap block, in election order
	checkpoint *types.Block     // the checkpoint listing want
	stale      *types.Block     // the checkpoint listing the genesis set, which a snapshot rebuilt from headers keeps
}

func newKnownGapTest(t *testing.T) *knownGapTest {
	e := newElectionTest(t)
	b1 := e.build(e.genesis, map[common.Address]int64{electionC: 700}, nil)
	k := &knownGapTest{electionTest: e, blocks: append([]*types.Block{b1}, e.extend(b1, 8)...)}
	k.gap = k.blocks[4]
	k.want = []common.Address{electionC, e.signer}
	k.checkpoint = e.build(k.blocks[8], nil, sortedAddresses(k.want))
	k.stale = e.build(k.blocks[8], nil, []common.Address{e.signer})
	if k.gap.Root() != b1.Root() || len(k.gap.Transactions()) != 0 {
		t.Fatal("gap block #5 is not empty with #1's root")
	}
	return k
}

// restartAfterCrash imports the blocks before the gap block on a chain that stops without
// flushing their state, then opens a chain on cacheConfig (nil for the default), repaired to genesis.
func (k *knownGapTest) restartAfterCrash(t *testing.T, cacheConfig *CacheConfig) *BlockChain {
	t.Helper()
	crashed := k.newChain(nil)
	insertElectionBlocks(t, crashed, k.blocks[:4]...)
	crashed.StopInsert()
	t.Cleanup(crashed.Stop) // Stop flushes state, so only after the test

	engine := posv.New(k.config.Posv, k.db)
	engine.SetBackend(electionTestBackend{})
	bc, err := NewBlockChain(k.db, cacheConfig, k.config, engine, vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bc.Stop)
	if n := bc.CurrentBlock().NumberU64(); n != 0 {
		t.Fatalf("head block after restart = #%d, want #0", n)
	}
	return bc
}

// storeWithoutState imports the blocks before the gap block and stores the gap block and the
// blocks after it without state, as insertSideChain leaves them when its re-import does not run.
func (k *knownGapTest) storeWithoutState(t *testing.T) *BlockChain {
	t.Helper()
	bc := k.newChain(nil)
	t.Cleanup(bc.Stop)
	insertElectionBlocks(t, bc, k.blocks[:4]...)
	td := bc.GetTd(k.blocks[3].Hash(), 4)
	for _, block := range k.blocks[4:] {
		td = new(big.Int).Add(td, block.Difficulty())
		if err := bc.writeBlockWithoutState(block, td); err != nil {
			t.Fatal(err)
		}
	}
	if !bc.HasBlockAndState(k.gap.Hash(), 5) || posv.HasElection(k.db, k.gap.Hash()) {
		t.Fatal("gap block #5 not stored with state and without election")
	}
	return bc
}

// checkCheckpoints checks that the checkpoint is verified against the gap block's election.
// The backend refuses the state fallback, so only the gap snapshot can accept it.
func (k *knownGapTest) checkCheckpoints(t *testing.T, bc *BlockChain, wrong ...*types.Block) {
	t.Helper()
	for _, block := range append([]*types.Block{k.stale}, wrong...) {
		_, err := bc.InsertChain(types.Blocks{block})
		if err == nil || errors.Is(err, posv.ErrCheckpointDataUnavailable) || !strings.Contains(err.Error(), "invalid validator list") {
			t.Errorf("checkpoint listing %v: err = %v, want an invalid validator list", posv.ExtractValidatorsFromCheckpointHeader(block.Header()), err)
		}
	}
	if _, err := bc.InsertChain(types.Blocks{k.checkpoint}); err != nil {
		t.Errorf("checkpoint listing the election rejected: %v", err)
	} else if head := bc.CurrentBlock(); head.Hash() != k.checkpoint.Hash() {
		t.Errorf("head = #%v, want checkpoint #10", head.Number())
	}
}

// knownLogs records log messages with the number and hash of the block they name.
type knownLogs struct {
	mu   sync.Mutex
	msgs map[string]bool
}

func captureKnownLogs(t *testing.T) *knownLogs {
	l := &knownLogs{msgs: make(map[string]bool)}
	old := log.Root().GetHandler()
	log.Root().SetHandler(log.FuncHandler(func(r *log.Record) error {
		var number, hash interface{}
		for i := 0; i+1 < len(r.Ctx); i += 2 {
			switch r.Ctx[i] {
			case "number":
				number = r.Ctx[i+1]
			case "hash":
				hash = r.Ctx[i+1]
			}
		}
		l.mu.Lock()
		l.msgs[r.Msg+" "+knownLogValue(number)+" "+knownLogValue(hash)] = true
		l.mu.Unlock()
		return nil
	}))
	t.Cleanup(func() { log.Root().SetHandler(old) })
	return l
}

func knownLogValue(v interface{}) string {
	switch v := v.(type) {
	case *big.Int:
		return v.String()
	case common.Hash:
		return v.Hex()
	}
	return ""
}

// requirePath fails unless msg was logged for block, which tells the import path it took.
func (l *knownLogs) requirePath(t *testing.T, msg string, block *types.Block) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.msgs[msg+" "+block.Number().String()+" "+block.Hash().Hex()] {
		t.Fatalf("block #%v did not log %q", block.Number(), msg)
	}
}

// TestKnownElectionGapBlockInChain: after an unclean stop the head block is repaired to
// genesis while the blocks before the gap block stay. The gap block and the blocks after it
// arrive on a parent without state, so insertSideChain stores them without state and
// re-imports them all: the first is executed, and the rest, which keep its root, are skipped
// as known inside the import loop. The gap block gets its election from its own state, and
// the checkpoint is checked against it.
// Before, the gap block had no election: the stale checkpoint matched the snapshot rebuilt from
// headers and was accepted, and the correct one needed the state fallback.
func TestKnownElectionGapBlockInChain(t *testing.T) {
	k := newKnownGapTest(t)
	logs := captureKnownLogs(t)
	bc := k.restartAfterCrash(t, nil)
	insertElectionBlocks(t, bc, k.blocks[4:]...)
	logs.requirePath(t, "Inserted known block", k.gap)

	checkElection(t, bc, k.db, k.gap.Header(), k.want)
	k.checkCheckpoints(t, bc)
}

// TestKnownElectionGapBlockLeading: the gap block and the blocks after it are stored without
// state above the head, so the batch starts with known blocks heavier than the head, each written as the new head.
// A gap snapshot an older binary wrote from another state is on disk and in the engine:
// it is replaced on both, so a checkpoint listing it is refused.
func TestKnownElectionGapBlockLeading(t *testing.T) {
	k := newKnownGapTest(t)
	logs := captureKnownLogs(t)
	bc := k.storeWithoutState(t)
	legacy := []common.Address{electionA, k.signer}
	if err := bc.Engine().(*posv.Posv).SetCheckpointSigners(bc, k.gap.Header(), legacy); err != nil {
		t.Fatal(err)
	}
	insertElectionBlocks(t, bc, k.blocks[4:]...)
	logs.requirePath(t, "Writing previously known block", k.gap)
	if head := bc.CurrentBlock(); head.Hash() != k.blocks[8].Hash() {
		t.Fatalf("head = #%v, want #9", head.Number())
	}

	checkElection(t, bc, k.db, k.gap.Header(), k.want)
	k.checkCheckpoints(t, bc, k.build(k.blocks[8], nil, sortedAddresses(legacy)))
}

// TestKnownElectionGapBlockIgnored: a heavier fork is canonical when the blocks come again.
// The first ones are not heavier and are skipped without a write, a later one is written as
// known and reorgs onto them. The gap block among the skipped blocks still gets its election.
func TestKnownElectionGapBlockIgnored(t *testing.T) {
	k := newKnownGapTest(t)
	logs := captureKnownLogs(t)
	bc := k.storeWithoutState(t)
	y := k.extend(k.genesis, 7)
	insertElectionBlocks(t, bc, y...)
	if head := bc.CurrentBlock(); head.Hash() != y[6].Hash() {
		t.Fatalf("head = #%v, want Y #7", head.Number())
	}
	insertElectionBlocks(t, bc, k.blocks...)
	logs.requirePath(t, "Ignoring already known block", k.gap)
	logs.requirePath(t, "Writing previously known block", k.blocks[7])
	if h := bc.GetHeaderByNumber(5); h == nil || h.Hash() != k.gap.Hash() {
		t.Fatal("gap block #5 not canonical after the reorg")
	}

	checkElection(t, bc, k.db, k.gap.Header(), k.want)
	k.checkCheckpoints(t, bc)
}

// TestKnownElectionGapBlockBelowCheckpoint: the gap block and the blocks after it are stored
// without state above the head and the checkpoint is imported alone, as the fetcher does with
// a propagated block whose parent is stored. The checkpoint is executed on its stored parent,
// so import never sees the gap block: its election is recorded before the checkpoint is verified.
func TestKnownElectionGapBlockBelowCheckpoint(t *testing.T) {
	k := newKnownGapTest(t)
	bc := k.storeWithoutState(t)
	k.checkCheckpoints(t, bc)
	checkElection(t, bc, k.db, k.gap.Header(), k.want)
}

// TestKnownElectionGapStateGone: the gap block has a gap snapshot but no election, as
// binaries before election records left it, and its state is gone after a restart. The
// checkpoint is verified against the snapshot as before, without an error for the state.
func TestKnownElectionGapStateGone(t *testing.T) {
	e := newElectionTest(t)
	blocks := e.extend(e.genesis, 4)
	gap := e.build(blocks[3], map[common.Address]int64{electionC: 700}, nil)
	// The block after the gap block changes state the election does not read, so the gap
	// block's root is not the head's.
	contract := e.contract
	e.contract = electionOther
	b6 := e.build(gap, map[common.Address]int64{electionA: 1}, nil)
	e.contract = contract
	blocks = append(append(blocks, gap, b6), e.extend(b6, 3)...) // up to the checkpoint's parent
	checkpoint := e.build(blocks[8], nil, sortedAddresses([]common.Address{electionC, e.signer}))

	bc := e.newChain(nil)
	insertElectionBlocks(t, bc, blocks...)
	bc.Stop() // flushes the state of the last two blocks, not the gap block's
	if err := e.db.Delete(append([]byte("posv-election-"), gap.Hash().Bytes()...)); err != nil {
		t.Fatal(err)
	}
	bc = e.newChain(nil)
	defer bc.Stop()
	if bc.HasState(gap.Root()) || !bc.HasState(blocks[8].Root()) {
		t.Fatalf("state of #5 = %v, of #9 = %v, want false, true", bc.HasState(gap.Root()), bc.HasState(blocks[8].Root()))
	}
	if _, err := bc.InsertChain(types.Blocks{checkpoint}); err != nil {
		t.Errorf("checkpoint matching the gap snapshot rejected: %v", err)
	}
	if posv.HasElection(e.db, gap.Hash()) {
		t.Error("election recorded without the gap block's state")
	}
}

// TestKnownElectionCanonicalGapBlock: a canonical gap block has no election, standing in for
// a node that skipped it as known before this fix. Re-importing from the block before the gap
// block replays that block, stored without receipts, and skips the canonical gap block and the
// blocks after it as known without moving the head: the gap block still gets its election.
func TestKnownElectionCanonicalGapBlock(t *testing.T) {
	e := newElectionTest(t)
	blocks := e.extend(e.genesis, 3)
	b4 := e.build(blocks[2], map[common.Address]int64{electionC: 700}, nil)
	blocks = append(append(blocks, b4), e.extend(b4, 5)...) // up to the checkpoint's parent, the gap block empty with its parent's root
	gap := blocks[4]
	want := []common.Address{electionC, e.signer}
	k := &knownGapTest{
		electionTest: e, gap: gap, want: want,
		checkpoint: e.build(blocks[8], nil, sortedAddresses(want)),
		stale:      e.build(blocks[8], nil, []common.Address{e.signer}),
	}
	logs := captureKnownLogs(t)
	bc := e.newChain(nil)
	defer bc.Stop()
	insertElectionBlocks(t, bc, blocks...)
	for _, prefix := range []string{"posv-", "posv-election-"} {
		if err := e.db.Delete(append([]byte(prefix), gap.Hash().Bytes()...)); err != nil {
			t.Fatal(err)
		}
	}
	rawdb.DeleteReceipts(e.db, b4.Hash(), 4)

	insertElectionBlocks(t, bc, blocks[3:]...)
	logs.requirePath(t, "Inserted known block", gap)
	if head := bc.CurrentBlock(); head.Hash() != blocks[8].Hash() {
		t.Fatalf("head = #%v, want #9", head.Number())
	}
	checkElection(t, bc, e.db, gap.Header(), want)
	k.checkCheckpoints(t, bc)
}

// TestKnownElectionRecorded: a gap block skipped as known with an election already
// recorded keeps it as is: nothing is read from state, nothing is written. Known
// blocks that are not gap blocks get no election.
func TestKnownElectionRecorded(t *testing.T) {
	k := newKnownGapTest(t)
	bc := k.storeWithoutState(t)
	key := append([]byte("posv-election-"), k.gap.Hash().Bytes()...)
	if err := posv.WriteElection(k.db, k.gap.Hash(), []common.Address{electionA}); err != nil {
		t.Fatal(err)
	}
	before, _ := k.db.Get(key)
	insertElectionBlocks(t, bc, k.blocks[4:]...)

	if after, _ := k.db.Get(key); string(after) != string(before) {
		t.Errorf("election of #5 = %s, want %s kept", after, before)
	}
	if hasKey(t, k.db, "posv-", k.gap.Hash()) {
		t.Error("gap snapshot of #5 written although its election was recorded")
	}
	for _, block := range k.blocks[5:] {
		if hasKey(t, k.db, "posv-election-", block.Hash()) {
			t.Errorf("election recorded for #%v, not a gap block", block.Number())
		}
	}
}

// TestKnownElectionTxGapBlock: gap block X5 with a transaction was executed, then lost its
// records (standing in for a node holding body, state and receipts without them). The
// heavier fork Y is canonical; re-importing X4..X9 executes X4, whose state was not
// flushed, and skips X5 as known. X5's election comes from X5's own state, which differs
// from its parent's and the head's.
func TestKnownElectionTxGapBlock(t *testing.T) {
	e := newElectionTest(t)
	common3 := e.extend(e.genesis, 3)
	x4 := e.build(common3[2], map[common.Address]int64{electionB: 81}, nil)
	x5 := e.build(x4, map[common.Address]int64{electionC: 700}, nil)
	x := append([]*types.Block{x4, x5}, e.extend(x5, 4)...) // X4..X9
	want := []common.Address{electionC, e.signer}
	k := &knownGapTest{
		electionTest: e, gap: x5, want: want,
		checkpoint: e.build(x[5], nil, sortedAddresses(want)),
		stale:      e.build(x[5], nil, []common.Address{e.signer}),
	}
	y := e.extend(common3[2], 4) // Y4..Y7

	bc := e.newChain(nil)
	insertElectionBlocks(t, bc, append(common3, x[:3]...)...)
	checkElection(t, bc, e.db, x5.Header(), want)
	bc.Stop() // flushes the state of X6 and X5, not X4
	for _, prefix := range []string{"posv-", "posv-election-"} {
		if err := e.db.Delete(append([]byte(prefix), x5.Hash().Bytes()...)); err != nil {
			t.Fatal(err)
		}
	}

	logs := captureKnownLogs(t)
	bc = e.newChain(nil)
	defer bc.Stop()
	if bc.HasState(x4.Root()) || !bc.HasBlockAndState(x5.Hash(), 5) {
		t.Fatalf("X4 state = %v, X5 block and state = %v, want false, true", bc.HasState(x4.Root()), bc.HasBlockAndState(x5.Hash(), 5))
	}
	insertElectionBlocks(t, bc, y...)
	insertElectionBlocks(t, bc, x...)
	logs.requirePath(t, "Inserted known block", x5)
	if head := bc.CurrentBlock(); head.Hash() != x[5].Hash() {
		t.Fatalf("head = #%v, want X9", head.Number())
	}

	checkElection(t, bc, e.db, x5.Header(), want)
	k.checkCheckpoints(t, bc)
}

// TestKnownElectionReadFailure: a failed read of 0x88 storage while recording the election
// of a gap block skipped as known fails the import as missing local data, so the block is
// not stored as bad and sync keeps the peer. Nothing is recorded or published. Once
// storage reads again, the same blocks import with the election.
func TestKnownElectionReadFailure(t *testing.T) {
	k := newKnownGapTest(t)
	// Snapshots off, so storage is read from the trie the fault is injected in.
	cacheConfig := *defaultCacheConfig
	cacheConfig.SnapshotLimit = 0
	bc := k.restartAfterCrash(t, &cacheConfig)

	stateCache := bc.stateCache
	bc.stateCache = &faultyStateDatabase{
		Database:  stateCache,
		contract:  crypto.Keccak256Hash(k.contract.Bytes()),
		failSlots: map[common.Hash]bool{candidateCapSlot(k.signer): true},
	}
	_, err := bc.InsertChain(k.blocks[4:])
	bc.stateCache = stateCache
	if !errors.Is(err, posv.ErrCheckpointDataUnavailable) || !strings.Contains(err.Error(), errInjectedRead.Error()) {
		t.Fatalf("InsertChain err = %v, want %v from %v", err, posv.ErrCheckpointDataUnavailable, errInjectedRead)
	}
	if head := bc.CurrentBlock(); head.Hash() != k.blocks[3].Hash() {
		t.Errorf("head = #%v, want #4", head.Number())
	}
	if rawdb.ReadBadBlock(k.db, k.gap.Hash()) != nil {
		t.Error("gap block #5 stored as bad")
	}
	if hasKey(t, k.db, "posv-", k.gap.Hash()) || hasKey(t, k.db, "posv-election-", k.gap.Hash()) {
		t.Error("records of #5 written despite the failed read")
	}
	if snap, err := bc.Engine().(*posv.Posv).GetSnapshot(bc, k.gap.Header()); err != nil || len(snap.SignersNext) != 1 {
		t.Errorf("engine snapshot of #5 = %v (err %v), want the genesis set", snap, err)
	}
	if t.Failed() {
		t.FailNow()
	}

	insertElectionBlocks(t, bc, k.blocks[4:]...)
	checkElection(t, bc, k.db, k.gap.Header(), k.want)
	k.checkCheckpoints(t, bc)
}

// TestKnownElectionErrors: a gap block whose state is missing fails as missing local data;
// one whose state lists no candidates fails with ErrNoValidators, what the state holds.
// Neither records anything. Chains without PoSV or Viction rules are not touched.
func TestKnownElectionErrors(t *testing.T) {
	k := newKnownGapTest(t)
	bc := k.newChain(nil)
	defer bc.Stop()
	insertElectionBlocks(t, bc, k.blocks[:4]...)

	withRoot := func(root common.Hash) *types.Header {
		header := k.gap.Header()
		header.Root = root
		return header
	}
	missing := withRoot(common.HexToHash("0xdead"))
	if err := bc.posvRecordElection(missing); !errors.Is(err, posv.ErrCheckpointDataUnavailable) {
		t.Errorf("missing state: err = %v, want %v", err, posv.ErrCheckpointDataUnavailable)
	}

	statedb, err := bc.StateAt(k.gap.Root())
	if err != nil {
		t.Fatal(err)
	}
	statedb.SetState(k.contract, candidateCountSlot(), common.Hash{})
	root, err := statedb.Commit(true)
	if err != nil {
		t.Fatal(err)
	}
	empty := withRoot(root)
	if err := bc.posvRecordElection(empty); !errors.Is(err, ErrNoValidators) || errors.Is(err, posv.ErrCheckpointDataUnavailable) {
		t.Errorf("no candidates: err = %v, want %v only", err, ErrNoValidators)
	}
	for _, header := range []*types.Header{missing, empty} {
		if hasKey(t, k.db, "posv-", header.Hash()) || hasKey(t, k.db, "posv-election-", header.Hash()) {
			t.Errorf("records written for %x", header.Hash())
		}
	}

	// A PoSV chain without Viction rules has no validator contract to elect from.
	bc.Stop()
	noViction := *k.config
	noViction.Viction = nil
	bc.chainConfig = &noViction
	if err := bc.posvRecordElection(k.gap.Header()); err != nil || hasKey(t, k.db, "posv-election-", k.gap.Hash()) {
		t.Errorf("PoSV chain without Viction: err = %v, election recorded = %v", err, hasKey(t, k.db, "posv-election-", k.gap.Hash()))
	}

	db, ethChain, err := newCanonical(ethash.NewFaker(), 0, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ethChain.Stop()
	if err := ethChain.posvRecordElection(k.gap.Header()); err != nil || hasKey(t, db, "posv-election-", k.gap.Hash()) {
		t.Errorf("non-PoSV chain: err = %v, election recorded = %v", err, hasKey(t, db, "posv-election-", k.gap.Hash()))
	}
}
