// Copyright 2015 The go-ethereum Authors
// (original work)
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
	"sync/atomic"
	"time"

	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/log"
)

type PosvBackend interface {
	// Create a new block with attestor's signature. Only accept non-attested block.
	PosvAttestBlock(block *types.Block) (*types.Block, error)

	// Create new Randomize transaction and submit to TxPool.
	PosvRandomNumber(block *types.Block) error

	// Create new BlockSign transaction and submit to TxPool.
	PosvSignBlock(block *types.Block) error

	// Check that a block is sealed by a creator authorized at its height.
	PosvVerifyCreator(block *types.Block) error

	// Check whether a block is a checkpoint whose parent state is not stored yet.
	PosvAwaitsParentState(block *types.Block) bool
}

// posvAwaitsParent reports whether a checkpoint must wait for its parent, still queued or
// importing here. Its header is verified against the parent's state, which an import
// commits only after the parent becomes findable.
func (f *BlockFetcher) posvAwaitsParent(block *types.Block) bool {
	if f.posvBackend == nil {
		return false
	}
	if _, pending := f.queued[block.ParentHash()]; !pending {
		return false
	}
	return f.posvBackend.PosvAwaitsParentState(block)
}

// posvRequeue queues the blocks back that waited for their parents, to retry them once an
// import finishes.
func (f *BlockFetcher) posvRequeue(ops []*blockOrHeaderInject) {
	for _, op := range ops {
		f.queue.Push(op, -int64(op.number()))
		if f.queueChangeHook != nil {
			f.queueChangeHook(op.hash(), true)
		}
	}
}

// Unix time of the last warning about blocks too far in the future.
var posvFarFutureWarned int64

// Check whether a propagated block is past the chain's future-block limit. Such a block is
// ignored: waiting would hold this goroutine and queue slot as long as its timestamp says.
// The relaying peer is dropped unless an authorized creator sealed the block, since only
// a skewed clock, here or at the creator, explains a validly sealed one.
func (f *BlockFetcher) posvFarFuture(peer string, block *types.Block) (far, dropPeer bool) {
	now := time.Now().Unix()
	allowed := uint64(now + core.MaxTimeFutureBlocks)
	if block.Time() <= allowed {
		return false, false
	}
	if f.posvBackend != nil {
		if err := f.posvBackend.PosvVerifyCreator(block); err != nil {
			log.Debug("[Fetcher] Propagated block too far in the future has an invalid seal", "peer", peer, "number", block.Number(), "hash", block.Hash(), "err", err)
			return true, true
		}
	}
	if last := atomic.LoadInt64(&posvFarFutureWarned); now-last >= 60 && atomic.CompareAndSwapInt64(&posvFarFutureWarned, last, now) {
		log.Warn("[Fetcher] Ignoring propagated blocks too far in the future, check the system clock", "number", block.Number(), "time", block.Time(), "allowed", allowed)
	} else {
		log.Debug("[Fetcher] Propagated block is too far in the future, ignored", "peer", peer, "number", block.Number(), "hash", block.Hash(), "time", block.Time(), "allowed", allowed)
	}
	return true, false
}

// Reverify a PoSV block to see it's still eligible for further processing.
func (f *BlockFetcher) retryPosvBlock(peer string, block *types.Block) (requireAttest, dropPeer, ignore bool) {
	if f.posvBackend == nil {
		return false, false, false
	}
	maxRetries := 3
	for retries := 0; retries <= maxRetries; retries++ {
		switch err := f.verifyHeader(block.Header()); err {
		case nil:
			return false, false, false

		case consensus.ErrFutureBlock:
			if retries == maxRetries {
				log.Debug("[Fetcher] Propagated block is still from the future, timed out.", "peer", peer, "number", block.Number(), "hash", block.Hash())
				return false, true, false
			}
			if far, drop := f.posvFarFuture(peer, block); far {
				return false, drop, !drop
			}
			until := time.Unix(int64(block.Time()), 0)
			if duration := time.Until(until); duration > 0 {
				log.Debug("[Fetcher] Propagated block is from the future, waiting", "peer", peer, "number", block.Number(), "hash", block.Hash(), "duration", duration)
				time.Sleep(duration)
			}
			time.Sleep(50 * time.Millisecond)

		case posv.ErrNoAttestorSignature:
			return true, false, false

		default:
			if posvDataUnavailable(peer, block, err) {
				return false, false, true
			}
			log.Warn("[Fetcher] Propagated block verification failed", "peer", peer, "number", block.Number(), "hash", block.Hash(), "err", err)
			return false, true, false
		}
	}

	return false, false, false
}

// posvDataUnavailable reports whether a propagated block failed only because this node lacks
// the local data to verify it. Such a block is ignored and the peer is kept: the gap is this
// node's, not the peer's.
func posvDataUnavailable(peer string, block *types.Block, err error) bool {
	if !errors.Is(err, posv.ErrCheckpointDataUnavailable) {
		return false
	}
	log.Warn("[Fetcher] Propagated block cannot be verified from local data, ignored", "peer", peer, "number", block.Number(), "hash", block.Hash(), "err", err)
	return true
}
