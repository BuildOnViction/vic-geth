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

package downloader

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/eth/protocols/eth"
	"github.com/ethereum/go-ethereum/event"
	"github.com/ethereum/go-ethereum/trie"
)

// unavailableChain fails the import of block #at, as a node missing the local data to check
// a PoSV checkpoint does, while failing is set.
type unavailableChain struct {
	*downloadTester
	at      uint64
	failing int32
}

func (c *unavailableChain) InsertChain(blocks types.Blocks) (int, error) {
	for i, b := range blocks {
		if b.NumberU64() == c.at && atomic.LoadInt32(&c.failing) == 1 {
			n, err := c.downloadTester.InsertChain(blocks[:i])
			if err != nil {
				return n, err
			}
			return i, fmt.Errorf("%w: test", posv.ErrCheckpointDataUnavailable)
		}
	}
	return c.downloadTester.InsertChain(blocks)
}

// TestPosvImportDataUnavailableKeepsPeer: an import failing for missing local data is not an
// invalid chain. Synchronise returns the error without dropping the peer, keeps the blocks
// below the failing one, and a later sync cycle with the same peer completes.
func TestPosvImportDataUnavailableKeepsPeer(t *testing.T) {
	tester := newTester()
	defer tester.terminate()
	chain := testChainBase.shorten(100)
	bc := &unavailableChain{downloadTester: tester, at: 50, failing: 1}
	tester.downloader.Terminate()
	tester.downloader = New(0, tester.stateDb, trie.NewSyncBloom(1, tester.stateDb), new(event.TypeMux), bc, nil, tester.dropPeer)
	tester.newPeer("peer", eth.ETH66, chain)

	head := chain.headBlock()
	err := tester.downloader.Synchronise("peer", head.Hash(), chain.td(head.Hash()), FullSync)
	_, kept := tester.peers["peer"]
	t.Logf("RESULT sync with #50 unavailable: err=%v peer kept=%v local head=#%d", err, kept, tester.CurrentBlock().NumberU64())
	if !errors.Is(err, posv.ErrCheckpointDataUnavailable) || errors.Is(err, errInvalidChain) {
		t.Fatalf("err = %v, want data unavailable, not an invalid chain", err)
	}
	if !kept || tester.downloader.peers.Peer("peer") == nil {
		t.Fatal("peer dropped for missing local data")
	}
	if n := tester.CurrentBlock().NumberU64(); n != 49 {
		t.Fatalf("local head #%d, want #49", n)
	}

	atomic.StoreInt32(&bc.failing, 0) // the data became available
	if err := tester.downloader.Synchronise("peer", head.Hash(), chain.td(head.Hash()), FullSync); err != nil {
		t.Fatalf("retry: %v", err)
	}
	assertOwnChain(t, tester, chain.len())
}

// TestPosvImportChainErrorClassification: only missing PoSV checkpoint data escapes errInvalidChain.
func TestPosvImportChainErrorClassification(t *testing.T) {
	if err := importChainError(fmt.Errorf("x: %w", posv.ErrCheckpointDataUnavailable)); errors.Is(err, errInvalidChain) {
		t.Errorf("data unavailable classified as invalid chain: %v", err)
	}
	if err := importChainError(errors.New("bad state root")); !errors.Is(err, errInvalidChain) {
		t.Errorf("bad block not classified as invalid chain: %v", err)
	}
}

func (c *unavailableChain) InsertHeaderChain(headers []*types.Header, checkFreq int) (int, error) {
	for i, h := range headers {
		if h.Number.Uint64() == c.at && atomic.LoadInt32(&c.failing) == 1 {
			n, err := c.downloadTester.InsertHeaderChain(headers[:i], checkFreq)
			if err != nil {
				return n, err
			}
			return i, fmt.Errorf("%w: test", posv.ErrCheckpointDataUnavailable)
		}
	}
	return c.downloadTester.InsertHeaderChain(headers, checkFreq)
}

// TestPosvHeaderImportDataUnavailableKeepsPeer: the header-only import of fast and light sync
// classifies missing local checkpoint data like the block import. The peer is kept and a later
// sync cycle with the same peer completes.
func TestPosvHeaderImportDataUnavailableKeepsPeer(t *testing.T) {
	tester := newTester()
	defer tester.terminate()
	chain := testChainBase.shorten(100)
	bc := &unavailableChain{downloadTester: tester, at: 50, failing: 1}
	tester.downloader.Terminate()
	tester.downloader = New(0, tester.stateDb, trie.NewSyncBloom(1, tester.stateDb), new(event.TypeMux), bc, nil, tester.dropPeer)
	tester.newPeer("peer", eth.ETH66, chain)

	head := chain.headBlock()
	err := tester.downloader.Synchronise("peer", head.Hash(), chain.td(head.Hash()), LightSync)
	_, kept := tester.peers["peer"]
	if !errors.Is(err, posv.ErrCheckpointDataUnavailable) || errors.Is(err, errInvalidChain) {
		t.Fatalf("err = %v, want data unavailable, not an invalid chain", err)
	}
	if !kept || tester.downloader.peers.Peer("peer") == nil {
		t.Fatal("peer dropped for missing local data")
	}

	atomic.StoreInt32(&bc.failing, 0) // the data became available
	if err := tester.downloader.Synchronise("peer", head.Hash(), chain.td(head.Hash()), LightSync); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if n := tester.CurrentHeader().Number.Uint64(); n != uint64(chain.len()-1) {
		t.Fatalf("local header #%d, want #%d", n, chain.len()-1)
	}
}
