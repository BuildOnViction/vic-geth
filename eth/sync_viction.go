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

package eth

import (
	"errors"
	"sync/atomic"
	"time"

	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/log"
)

// posvSyncBackoff waits after a sync that stopped at a checkpoint this node cannot check
// from local data. Another peer serves the same chain, so retrying at once would only
// repeat the failure; the wait ends early when the handler stops.
func (h *handler) posvSyncBackoff(err error, wait time.Duration) {
	if !errors.Is(err, posv.ErrCheckpointDataUnavailable) {
		return
	}
	log.Warn("[PoSV] Sync stopped at a checkpoint missing local data, retrying later", "wait", wait, "err", err)
	select {
	case <-time.After(wait):
	case <-h.quitSync:
	}
}

// posvDisableFastSync keeps a PoSV chain on full sync. A checkpoint is checked against its
// parent's state, which fast and snap sync do not have, so they stop at the first one.
func (h *handler) posvDisableFastSync() {
	if !h.chain.Config().IsPosv() {
		return
	}
	if atomic.SwapUint32(&h.fastSync, 0) == 1 {
		log.Warn("[PoSV] Fast sync and snap sync are not supported, using full sync")
	}
	atomic.StoreUint32(&h.snapSync, 0)
}
