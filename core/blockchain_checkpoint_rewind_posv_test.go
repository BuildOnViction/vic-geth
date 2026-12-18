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
	"reflect"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/params"
)

// failAtBackend fails the penalty lookup of one checkpoint, as missing local data would.
type failAtBackend struct {
	electionTestBackend
	at uint64
}

var errTestDataUnavailable = errors.New("test: data unavailable")

func (b failAtBackend) PosvGetPenalties(h *types.Header, _ []common.Address, _ *params.ChainConfig, _ *params.PosvConfig, _ *params.VictionConfig, _ consensus.ChainReader, _ *state.StateDB) ([]common.Address, error) {
	if h.Number.Uint64() == b.at {
		return nil, errTestDataUnavailable
	}
	return nil, nil
}

// unacceptedCanonicalChain builds an archive chain #1..#25, then turns every checkpoint record
// into one of an older ruleset, as after a CheckpointRuleset bump, and reopens it. Records
// that are only missing would be trusted at startup (posvAnchorUnrecordedHead).
func unacceptedCanonicalChain(t *testing.T, backend posv.PosvBackend) (*electionTest, types.Blocks, *BlockChain) {
	e := newElectionTest(t)
	e.config.Viction.ValidatorMaxCount = 1
	all := e.soloChain(26)
	archive := *defaultCacheConfig
	archive.TrieDirtyDisabled = true
	open := func(b posv.PosvBackend) *BlockChain {
		engine := posv.New(e.config.Posv, e.db)
		engine.SetBackend(b)
		bc, err := NewBlockChain(e.db, &archive, e.config, engine, vm.Config{}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return bc
	}
	bc := open(electionTestBackend{})
	insertElectionBlocks(t, bc, all[:25]...)
	bc.Stop()
	for _, cp := range []*types.Block{all[9], all[19]} {
		if err := e.db.Put(append([]byte("posv-checkpoint-valid-"), cp.Hash().Bytes()...), []byte{posv.CheckpointRuleset - 1}); err != nil {
			t.Fatal(err)
		}
	}
	bc = open(backend)
	t.Cleanup(bc.Stop)
	bc.posvCheckpoints = newPosvCheckpoints()
	if _, _, ok := posv.ReadCompatAnchor(e.db); ok || bc.posvCheckpointAccepted(all[9].Hash(), 10) || bc.posvCheckpointAccepted(all[19].Hash(), 20) {
		t.Fatal("fixture: a checkpoint is accepted, nothing would be replayed")
	}
	return e, all, bc
}

// TestPosvCheckpointUnacceptedReplayKeepsHead: canonical checkpoints that are not accepted (a
// ruleset bump, or an anchor lost while the node runs) are replayed on the next import. Their
// known canonical children must not go through writeKnownBlock's reorg, which would move
// the head from #25 back to #11, report #12..#25 as side blocks and drop their tx lookups.
func TestPosvCheckpointUnacceptedReplayKeepsHead(t *testing.T) {
	_, all, bc := unacceptedCanonicalChain(t, electionTestBackend{})
	sideCh := make(chan ChainSideEvent, 1024)
	sub := bc.SubscribeChainSideEvent(sideCh)
	defer sub.Unsubscribe()
	executed := countExecutions(bc)
	var logged bytes.Buffer
	defer log.Root().SetHandler(log.Root().GetHandler())
	log.Root().SetHandler(log.StreamHandler(&logged, log.LogfmtFormat()))

	res := importWithin(bc, all[25:])
	if res.err != nil || res.blocked {
		t.Fatal(res)
	}
	if head := bc.CurrentBlock(); head.Hash() != all[25].Hash() {
		t.Errorf("head #%v after the import, want #26", head.Number())
	}
	// Only the unaccepted checkpoints are replayed, their children keep receipts and are skipped as known.
	if want := map[uint64]int{10: 1, 20: 1, 26: 1}; !reflect.DeepEqual(executed, want) {
		t.Errorf("executed %v, want %v", executed, want)
	}
	var canonicalSide []uint64
	for len(sideCh) > 0 {
		ev := <-sideCh
		// Re-executed canonical blocks are still announced as side blocks, known ones must not be.
		if bc.GetCanonicalHash(ev.Block.NumberU64()) == ev.Block.Hash() && executed[ev.Block.NumberU64()] == 0 {
			canonicalSide = append(canonicalSide, ev.Block.NumberU64())
		}
	}
	if strings.Contains(logged.String(), "Impossible reorg") {
		t.Errorf("replay reorged the head onto itself: %q", "Impossible reorg")
	}
	if len(canonicalSide) > 0 {
		t.Errorf("replay reorged the head below its canonical blocks: %d canonical blocks reported as side", len(canonicalSide))
	}
}

// TestPosvCheckpointUnacceptedReplayFailureKeepsHead: same as above, but the replay fails
// at checkpoint #20 (missing local data). The head should stay at #25.
func TestPosvCheckpointUnacceptedReplayFailureKeepsHead(t *testing.T) {
	_, all, bc := unacceptedCanonicalChain(t, failAtBackend{at: 20})
	res := importWithin(bc, all[25:])
	head := bc.CurrentBlock().NumberU64()
	if head != 25 {
		t.Errorf("head #%d after a failed replay, want #25", head)
	}
	if !errors.Is(res.err, posv.ErrCheckpointDataUnavailable) || len(rawdb.ReadAllBadBlocks(bc.db)) != 0 {
		t.Errorf("err %v, bad blocks %d, want data unavailable and none", res.err, len(rawdb.ReadAllBadBlocks(bc.db)))
	}
}

// TestPosvCheckpointDataUnavailableAtImport: a checkpoint whose fields cannot be checked from
// local data fails import with posv.ErrCheckpointDataUnavailable and leaves no trace: no
// validation mark, no record, no bad block, head unchanged. An invalid one is still a bad block.
func TestPosvCheckpointDataUnavailableAtImport(t *testing.T) {
	if !errors.Is(ErrReplayStateUnavailable, posv.ErrCheckpointDataUnavailable) {
		t.Fatal("ErrReplayStateUnavailable does not wrap posv.ErrCheckpointDataUnavailable")
	}
	e := newElectionTest(t)
	blocks, cp := checkpointFixture(e)
	bc := newCheckpointChain(t, e, failAtBackend{at: 10}, false)
	defer bc.Stop()
	insertElectionBlocks(t, bc, blocks...)

	res := importWithin(bc, types.Blocks{cp})
	bad := len(rawdb.ReadAllBadBlocks(e.db))
	if !errors.Is(res.err, posv.ErrCheckpointDataUnavailable) {
		t.Fatalf("err = %v, want posv.ErrCheckpointDataUnavailable", res.err)
	}
	checkRejected(t, bc, cp, blocks[8], res)
	if bc.posvCheckpoints.validated.Contains(cp.Hash()) || bc.posvCheckpoints.accepted.Contains(cp.Hash()) || bad != 0 || bc.HasBlock(cp.Hash(), 10) {
		t.Errorf("missing data left a mark, a cached acceptance, a bad block (%d) or the block", bad)
	}

	bc.posvEngine().SetBackend(electionTestBackend{}) // the data is available again
	forged := e.build(blocks[8], map[common.Address]int64{electionC: 72}, []common.Address{e.signer})
	res = importWithin(bc, types.Blocks{forged})
	if res.err == nil || errors.Is(res.err, posv.ErrCheckpointDataUnavailable) || len(rawdb.ReadAllBadBlocks(e.db)) != 1 {
		t.Errorf("invalid checkpoint: err %v, bad blocks %d, want an invalid error and one bad block", res.err, len(rawdb.ReadAllBadBlocks(e.db)))
	}
}
