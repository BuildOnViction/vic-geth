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

	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core/types"
)

// posvFutureTestBackend attests every block when attestor is set, else no block. It reports
// creatorErr for every seal.
type posvFutureTestBackend struct {
	attestor   bool
	creatorErr error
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
