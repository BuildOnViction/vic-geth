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

package fetcher

import (
	"errors"
	"fmt"
	"math/big"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core/types"
)

// posvFutureTestBackend attests every block when attestor is set, else no block. It reports
// creatorErr for every seal, and checkpoint as the only checkpoint number (0 for none),
// whose parent state is stored once hasState reports it (never when nil).
type posvFutureTestBackend struct {
	attestor   bool
	creatorErr error
	checkpoint uint64
	hasState   func(parent common.Hash) bool
}

func (b posvFutureTestBackend) PosvAttestBlock(block *types.Block) (*types.Block, error) {
	if !b.attestor {
		return nil, nil
	}
	header := types.CopyHeader(block.Header())
	header.Attestor = make([]byte, 65)
	return block.WithSeal(header), nil
}
func (posvFutureTestBackend) PosvRandomNumber(*types.Block) error { return nil }
func (posvFutureTestBackend) PosvSignBlock(*types.Block) error    { return nil }
func (b posvFutureTestBackend) PosvVerifyCreator(*types.Block) error {
	return b.creatorErr
}
func (b posvFutureTestBackend) PosvAwaitsParentState(block *types.Block) bool {
	if b.checkpoint == 0 || block.NumberU64() != b.checkpoint {
		return false
	}
	return b.hasState == nil || !b.hasState(block.ParentHash())
}

// Build a PoSV fetcher tester whose header check reports a missing attestor first
// when attestorFirst is set (the order before the header is checked), then blocks
// ahead of the local clock as future blocks. Count the blocks it inserts. A nil backend
// makes a fetcher without PoSV.
func newPosvFutureTester(backend *posvFutureTestBackend, attestorFirst bool) (*fetcherTester, *int32) {
	tester := newTester(false)
	inserts := new(int32)
	tester.fetcher.verifyHeader = func(h *types.Header) error {
		if attestorFirst && len(h.Attestor) == 0 {
			return posv.ErrNoAttestorSignature
		}
		if h.Time > uint64(time.Now().Unix()) {
			return consensus.ErrFutureBlock
		}
		return nil
	}
	tester.fetcher.insertChain = func(blocks types.Blocks) (int, error) {
		atomic.AddInt32(inserts, int32(len(blocks)))
		return 0, nil
	}
	if backend != nil {
		tester.fetcher.SetPosvBackend(*backend)
	}
	return tester, inserts
}

// Enqueue blockLimit blocks an hour ahead from peer and wait until no import goroutine
// is left.
func enqueueFarFutureBlocks(t *testing.T, tester *fetcherTester) {
	t.Helper()
	before := runtime.NumGoroutine()
	for i := 0; i < blockLimit; i++ {
		if err := tester.fetcher.Enqueue("peer", posvFutureBlock(time.Hour, byte(i))); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before+2 {
		if time.Now().After(deadline) {
			t.Fatalf("after 2s: goroutines %d (before %d)", runtime.NumGoroutine(), before)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func posvFutureBlock(ahead time.Duration, id byte) *types.Block {
	return types.NewBlockWithHeader(&types.Header{ParentHash: genesis.Hash(), Number: big.NewInt(1),
		Time: uint64(time.Now().Add(ahead).Unix()), Extra: []byte{id}, GasLimit: genesis.GasLimit()})
}

// Blocks far in the future are ignored at once, before or after this node attests
// them: none is imported, no import goroutine is left waiting for its timestamp, and
// the relaying peer is kept, since an authorized creator sealed them.
func TestPosvFetcherIgnoresFarFutureBlocks(t *testing.T) {
	for _, tc := range []struct {
		name          string
		backend       *posvFutureTestBackend
		attestorFirst bool
	}{
		{"future before attest", &posvFutureTestBackend{}, false},
		{"future after attest", &posvFutureTestBackend{attestor: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tester, inserts := newPosvFutureTester(tc.backend, tc.attestorFirst)
			defer tester.fetcher.Stop()

			enqueueFarFutureBlocks(t, tester)
			if n := atomic.LoadInt32(inserts); n != 0 {
				t.Fatalf("%d far-future blocks inserted, want 0", n)
			}
			tester.lock.RLock()
			defer tester.lock.RUnlock()
			if tester.drops["peer"] {
				t.Fatal("peer dropped for relaying a far-future block")
			}
		})
	}
}

// Without a PoSV backend the fetcher keeps the geth behavior: it leaves future blocks to
// the chain, which has its own limit, and keeps the peer.
func TestFetcherWithoutPosvBackendLeavesFutureBlocksToChain(t *testing.T) {
	tester, inserts := newPosvFutureTester(nil, false)
	defer tester.fetcher.Stop()

	if err := tester.fetcher.Enqueue("peer", posvFutureBlock(time.Hour, 0)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for atomic.LoadInt32(inserts) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("far-future block not handed to the chain after 5s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	tester.lock.RLock()
	defer tester.lock.RUnlock()
	if tester.drops["peer"] {
		t.Fatal("peer dropped for relaying a far-future block")
	}
}

// A far-future block not sealed by an authorized creator gets its relaying peer dropped,
// so a peer cannot keep sending such blocks for free.
func TestPosvFetcherDropsPeerForBadlySealedFarFutureBlock(t *testing.T) {
	bad := errors.New("unauthorized signer")
	for _, tc := range []struct {
		name          string
		backend       *posvFutureTestBackend
		attestorFirst bool
	}{
		{"future before attest", &posvFutureTestBackend{creatorErr: bad}, false},
		{"future after attest", &posvFutureTestBackend{attestor: true, creatorErr: bad}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tester, inserts := newPosvFutureTester(tc.backend, tc.attestorFirst)
			defer tester.fetcher.Stop()

			enqueueFarFutureBlocks(t, tester)
			if n := atomic.LoadInt32(inserts); n != 0 {
				t.Fatalf("%d far-future blocks inserted, want 0", n)
			}
			tester.lock.RLock()
			defer tester.lock.RUnlock()
			if !tester.drops["peer"] {
				t.Fatal("peer kept after relaying badly sealed far-future blocks")
			}
		})
	}
}

// A block a few seconds ahead, as with a small clock skew, is still waited for and
// imported.
func TestPosvFetcherWaitsForNearFutureBlock(t *testing.T) {
	tester, inserts := newPosvFutureTester(&posvFutureTestBackend{}, false)
	defer tester.fetcher.Stop()

	if err := tester.fetcher.Enqueue("peer", posvFutureBlock(2*time.Second, 0)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for atomic.LoadInt32(inserts) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("near-future block not imported after 5s")
		}
		time.Sleep(50 * time.Millisecond)
	}
	tester.lock.RLock()
	defer tester.lock.RUnlock()
	if tester.drops["peer"] {
		t.Fatal("peer dropped for a near-future block")
	}
}

// A propagated checkpoint that this node cannot verify from local data is ignored, not
// imported, and the relaying peer is kept, whether the first check or the future-block
// retry reports the missing data.
func TestPosvFetcherKeepsPeerOnDataUnavailable(t *testing.T) {
	unavailable := fmt.Errorf("%w: checkpoint #900: state missing", posv.ErrCheckpointDataUnavailable)
	for _, tc := range []struct {
		name  string
		ahead time.Duration // block timestamp ahead of the clock; > 0 goes through the retry
	}{
		{"first check", 0},
		{"future-block retry", time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tester, inserts := newPosvFutureTester(&posvFutureTestBackend{}, false)
			defer tester.fetcher.Stop()
			block := posvFutureBlock(tc.ahead, 1)
			tester.fetcher.verifyHeader = func(h *types.Header) error {
				if h.Time > uint64(time.Now().Unix()) {
					return consensus.ErrFutureBlock
				}
				return unavailable
			}
			if err := tester.fetcher.Enqueue("peer", block); err != nil {
				t.Fatal(err)
			}
			time.Sleep(tc.ahead + 500*time.Millisecond)
			if n := atomic.LoadInt32(inserts); n != 0 {
				t.Fatalf("%d blocks inserted, want 0", n)
			}
			tester.lock.RLock()
			defer tester.lock.RUnlock()
			if tester.drops["peer"] {
				t.Fatal("peer dropped for a block this node lacks the data to verify")
			}
		})
	}
}

// posvParentRace is how a block at height 6 fared when imported along with its parent
// at height 5, whose state stays uncommitted for 500ms after the parent is findable.
type posvParentRace struct {
	laterFirst  bool // a block queued above the child was inserted while the parent imported
	inserted    bool // the child was inserted
	early       bool // the child was verified before its parent's state was committed
	afterParent bool // the child's import began after its parent's import finished
	dropped     bool // the relaying peer was dropped
}

// posvRaceParent enqueues a parent, its child and a block above the child on the chain
// head at the child's height, the child's header check failing as data unavailable until
// the parent's state is committed. With samePass all are released together, else the child
// and the block above are enqueued once the parent's import has begun. A failing parent
// import never makes the parent findable.
func posvRaceParent(t *testing.T, backend *posvFutureTestBackend, samePass, parentFails bool) posvParentRace {
	t.Helper()
	tester := newTester(false)
	defer tester.fetcher.Stop()
	if backend != nil {
		tester.fetcher.SetPosvBackend(*backend)
	}
	newBlock := func(parent common.Hash, number int64, id byte) *types.Block {
		return types.NewBlockWithHeader(&types.Header{ParentHash: parent, Number: big.NewInt(number), Extra: []byte{id}, GasLimit: genesis.GasLimit()})
	}
	grand := newBlock(genesis.Hash(), 4, 0)
	head := newBlock(grand.Hash(), 6, 1)
	parent := newBlock(grand.Hash(), 5, 2)
	child := newBlock(parent.Hash(), 6, 3)
	later := newBlock(head.Hash(), 7, 5)
	low := newBlock(genesis.Hash(), 3, 4) // a head low enough to hold all back until released
	setHead := func(block *types.Block) {
		tester.lock.Lock()
		tester.hashes = append(tester.hashes, block.Hash())
		tester.blocks[block.Hash()] = block
		tester.lock.Unlock()
	}
	tester.lock.Lock()
	tester.blocks[grand.Hash()] = grand
	tester.lock.Unlock()
	if samePass {
		setHead(low)
	} else {
		setHead(head)
	}

	unavailable := fmt.Errorf("%w: parent state missing", posv.ErrCheckpointDataUnavailable)
	var committed, laterFirst, inserted, early, parentDone, afterParent int32
	tester.fetcher.getBlock = func(hash common.Hash) *types.Block {
		if hash == parent.Hash() && atomic.LoadInt32(&parentDone) == 1 {
			atomic.StoreInt32(&afterParent, 1) // only the child's import looks the parent up then
		}
		return tester.getBlock(hash)
	}
	parentImporting := make(chan struct{})
	tester.fetcher.verifyHeader = func(h *types.Header) error {
		if h.Hash() != child.Hash() || atomic.LoadInt32(&committed) == 1 {
			return nil
		}
		atomic.StoreInt32(&early, 1)
		return unavailable
	}
	tester.fetcher.insertChain = func(blocks types.Blocks) (int, error) {
		block := blocks[0]
		switch block.Hash() {
		case later.Hash():
			if atomic.LoadInt32(&parentDone) == 0 {
				atomic.StoreInt32(&laterFirst, 1)
			}
			return 0, nil
		case child.Hash():
			atomic.StoreInt32(&inserted, 1)
			return 0, nil
		}
		defer atomic.StoreInt32(&parentDone, 1)
		if parentFails {
			close(parentImporting)
			time.Sleep(500 * time.Millisecond)
			return 0, errors.New("parent import failed")
		}
		tester.lock.Lock()
		tester.blocks[block.Hash()] = block // the block is written before its state is committed
		tester.lock.Unlock()
		close(parentImporting)
		time.Sleep(500 * time.Millisecond)
		atomic.StoreInt32(&committed, 1)
		return 0, nil
	}
	if err := tester.fetcher.Enqueue("peer", parent); err != nil {
		t.Fatal(err)
	}
	enqueueRest := func() {
		for _, block := range []*types.Block{child, later} {
			if err := tester.fetcher.Enqueue("peer", block); err != nil {
				t.Fatal(err)
			}
		}
	}
	if samePass {
		enqueueRest()
		setHead(head)
		if err := tester.fetcher.Enqueue("peer", parent); err != nil { // wakes the queue loop
			t.Fatal(err)
		}
	}
	select {
	case <-parentImporting:
	case <-time.After(time.Second):
		t.Fatal("parent import not started after 1s")
	}
	if !samePass {
		enqueueRest()
	}
	deadline := time.Now().Add(3 * time.Second)
	for atomic.LoadInt32(&parentDone) == 0 || atomic.LoadInt32(&inserted)+atomic.LoadInt32(&early)+atomic.LoadInt32(&afterParent) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("child not imported after 3s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Let the child's import finish, past the PoSV unknown-parent retry of 200ms.
	time.Sleep(400 * time.Millisecond)
	tester.lock.RLock()
	defer tester.lock.RUnlock()
	return posvParentRace{
		laterFirst:  atomic.LoadInt32(&laterFirst) == 1,
		inserted:    atomic.LoadInt32(&inserted) == 1,
		early:       atomic.LoadInt32(&early) == 1,
		afterParent: atomic.LoadInt32(&afterParent) == 1,
		dropped:     tester.drops["peer"],
	}
}

// A checkpoint whose parent is still importing waits for that import, so its header is
// verified against the parent's committed state and the checkpoint is imported, not ignored.
// Blocks queued above it do not wait.
func TestPosvFetcherImportsCheckpointAfterParent(t *testing.T) {
	for _, tc := range []struct {
		name     string
		samePass bool
	}{
		{"parent and checkpoint popped together", true},
		{"checkpoint popped while parent imports", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := posvRaceParent(t, &posvFutureTestBackend{checkpoint: 6}, tc.samePass, false)
			if want := (posvParentRace{laterFirst: true, inserted: true, afterParent: true}); got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

// Other blocks, and blocks of a fetcher of another engine, are imported alongside their
// parent as before.
func TestPosvFetcherImportsNonCheckpointAlongsideParent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		backend *posvFutureTestBackend
	}{
		{"PoSV non-checkpoint", &posvFutureTestBackend{checkpoint: 900}},
		{"fetcher of another engine", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := posvRaceParent(t, tc.backend, false, false)
			if want := (posvParentRace{laterFirst: true, early: true}); got != want {
				t.Fatalf("got %+v, want %+v", got, want)
			}
		})
	}
}

// A checkpoint whose parent's state is already committed does not wait for the rest of
// the parent's import (broadcast, signing), as the parent is then the head.
func TestPosvFetcherSkipsWaitOnceParentStateCommitted(t *testing.T) {
	tester := newTester(false)
	defer tester.fetcher.Stop()
	parent := types.NewBlockWithHeader(&types.Header{ParentHash: genesis.Hash(), Number: big.NewInt(1), GasLimit: genesis.GasLimit()})
	child := types.NewBlockWithHeader(&types.Header{ParentHash: parent.Hash(), Number: big.NewInt(2), GasLimit: genesis.GasLimit()})
	var committed, parentReturned, childBeforeParentReturned int32
	tester.fetcher.SetPosvBackend(posvFutureTestBackend{checkpoint: 2, hasState: func(hash common.Hash) bool {
		return hash == parent.Hash() && atomic.LoadInt32(&committed) == 1
	}})
	stateCommitted := make(chan struct{})
	childInserted := make(chan struct{})
	tester.fetcher.insertChain = func(blocks types.Blocks) (int, error) {
		if blocks[0].Hash() == child.Hash() {
			if atomic.LoadInt32(&parentReturned) == 0 {
				atomic.StoreInt32(&childBeforeParentReturned, 1)
			}
			close(childInserted)
			return 0, nil
		}
		tester.lock.Lock()
		tester.blocks[parent.Hash()] = parent
		tester.hashes = append(tester.hashes, parent.Hash()) // the head moves after the state commit
		tester.lock.Unlock()
		atomic.StoreInt32(&committed, 1)
		close(stateCommitted)
		time.Sleep(500 * time.Millisecond) // the rest of the import still holds the parent queued
		atomic.StoreInt32(&parentReturned, 1)
		return 0, nil
	}
	if err := tester.fetcher.Enqueue("peer", parent); err != nil {
		t.Fatal(err)
	}
	<-stateCommitted
	if err := tester.fetcher.Enqueue("peer", child); err != nil {
		t.Fatal(err)
	}
	select {
	case <-childInserted:
	case <-time.After(3 * time.Second):
		t.Fatal("checkpoint not imported after 3s")
	}
	if atomic.LoadInt32(&childBeforeParentReturned) == 0 {
		t.Fatal("checkpoint waited for the parent's import to return, want imported once the parent state was committed")
	}
}

// A checkpoint whose parent fails to import is still processed: it meets the unknown
// parent, is not inserted, and its peer is kept.
func TestPosvFetcherReleasesCheckpointAfterParentFails(t *testing.T) {
	got := posvRaceParent(t, &posvFutureTestBackend{checkpoint: 6}, false, true)
	if want := (posvParentRace{laterFirst: true, afterParent: true}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
