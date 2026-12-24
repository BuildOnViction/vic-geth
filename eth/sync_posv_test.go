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
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/eth/downloader"
	"github.com/ethereum/go-ethereum/params"
)

// A sync that stopped on missing local checkpoint data waits before the next attempt,
// unless the handler stops; any other failure returns at once.
func TestPosvSyncBackoff(t *testing.T) {
	unavailable := fmt.Errorf("%w: checkpoint #900", posv.ErrCheckpointDataUnavailable)
	for _, tc := range []struct {
		name    string
		err     error
		quit    bool
		wait    time.Duration
		minTook time.Duration
		maxTook time.Duration
	}{
		{"other error", errors.New("timeout"), false, time.Hour, 0, time.Second},
		{"missing data", unavailable, false, 200 * time.Millisecond, 200 * time.Millisecond, 2 * time.Second},
		{"missing data, handler stopping", unavailable, true, time.Hour, 0, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &handler{quitSync: make(chan struct{})}
			if tc.quit {
				close(h.quitSync)
			}
			start := time.Now()
			h.posvSyncBackoff(tc.err, tc.wait)
			if took := time.Since(start); took < tc.minTook || took > tc.maxTook {
				t.Fatalf("took %v, want between %v and %v", took, tc.minTook, tc.maxTook)
			}
		})
	}
}

// A PoSV node uses full sync even if fast or snap sync is requested, or an earlier fast
// sync left its data behind. Other chains keep the geth behavior: fast sync in every case.
func TestPosvAlwaysFullSync(t *testing.T) {
	for _, tc := range []struct {
		name      string
		requested downloader.SyncMode
		pivot     uint64 // stored by an earlier fast sync
		fastBlock bool   // an earlier fast sync stored block 1 without its state
	}{
		{"fast", downloader.FastSync, 0, false},
		{"snap", downloader.SnapSync, 0, false},
		{"full after a fast sync pivot", downloader.FullSync, 7774, false},
		{"full after fast sync blocks", downloader.FullSync, 0, true},
	} {
		for config, want := range map[*params.ChainConfig]downloader.SyncMode{
			params.AllPosvProtocolChanges: downloader.FullSync,
			params.TestChainConfig:        downloader.FastSync,
		} {
			t.Run(fmt.Sprintf("%s/posv=%v", tc.name, config.Posv != nil), func(t *testing.T) {
				db := rawdb.NewMemoryDatabase()
				genesis := (&core.Genesis{Config: config}).MustCommit(db)
				if tc.pivot > 0 {
					rawdb.WriteLastPivotNumber(db, tc.pivot)
				}
				if tc.fastBlock {
					block := types.NewBlockWithHeader(&types.Header{ParentHash: genesis.Hash(), Number: big.NewInt(1)})
					rawdb.WriteBlock(db, block)
					rawdb.WriteHeadFastBlockHash(db, block.Hash())
				}
				chain, err := core.NewBlockChain(db, nil, config, ethash.NewFaker(), vm.Config{}, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer chain.Stop()
				h, err := newHandler(&handlerConfig{Database: db, Chain: chain, TxPool: newTestTxPool(), Sync: tc.requested, BloomCache: 1})
				if err != nil {
					t.Fatal(err)
				}
				if mode, _ := h.chainSync.modeAndLocalHead(); mode != want {
					t.Fatalf("sync mode %v, want %v", mode, want)
				}
				if h.snapSync == 1 && config.Posv != nil {
					t.Fatal("snap sync still enabled")
				}
			})
		}
	}
}
