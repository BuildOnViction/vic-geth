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
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
)

// minerWrite executes b on its parent's state with a processor that is not the chain's and
// writes it with WriteBlockWithState, as the miner does.
func minerWrite(t *testing.T, bc *BlockChain, b *types.Block) error {
	t.Helper()
	statedb, err := bc.StateAt(bc.GetBlockByHash(b.ParentHash()).Root())
	if err != nil {
		t.Fatal(err)
	}
	receipts, logs, _, err := bc.Processor().Process(b, statedb, bc.VictionProcessor().Copy(), vm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = bc.WriteBlockWithState(b, receipts, logs, statedb, true)
	return err
}

// TestPosvCheckpointMinerNeedsAcceptedBase: the miner cannot move the head onto a parent whose
// latest checkpoint is not accepted (rewound anchor, ruleset bump). Its write is refused with
// ErrUnacceptedBase and writes nothing; a peer block import replays and accepts the base, after
// which mining resumes, its next checkpoint recorded (#156).
func TestPosvCheckpointMinerNeedsAcceptedBase(t *testing.T) {
	e, all, bc := unacceptedCanonicalChain(t, electionTestBackend{})
	if bc.posvCheckpointAccepted(all[19].Hash(), 20) {
		t.Fatal("fixture: #20 accepted")
	}
	head := bc.CurrentBlock()
	err := minerWrite(t, bc, all[25])
	t.Logf("RESULT miner writes #26 on unaccepted base: err=%v head=#%v stored=%v", err, bc.CurrentBlock().Number(), bc.HasBlock(all[25].Hash(), 26))
	if !errors.Is(err, ErrUnacceptedBase) {
		t.Fatalf("err = %v, want ErrUnacceptedBase", err)
	}
	if bc.CurrentBlock().Hash() != head.Hash() || bc.HasBlock(all[25].Hash(), 26) || bc.GetTd(all[25].Hash(), 26) != nil {
		t.Fatal("refused miner write changed the head or stored the block")
	}

	executed := countExecutions(bc)
	res := importWithin(bc, all[25:26])
	t.Logf("RESULT peer import #26: %v head=#%v executed=%v", res, bc.CurrentBlock().Number(), executed)
	checkAccepted(t, bc, all[19], all[25], res)
	if executed[10] != 1 || executed[20] != 1 || !hasCheckpointRecord(bc.db, all[9]) {
		t.Errorf("base replay: executed #10=%d #20=%d, #10 record=%v", executed[10], executed[20], hasCheckpointRecord(bc.db, all[9]))
	}

	for _, b := range e.soloSide(all[25], 30, 70, nil) {
		if err := minerWrite(t, bc, b); err != nil {
			t.Fatalf("miner writes #%d after the replay: %v", b.NumberU64(), err)
		}
		if bc.CurrentBlock().Hash() != b.Hash() {
			t.Fatalf("head #%v, want mined #%d", bc.CurrentBlock().Number(), b.NumberU64())
		}
	}
	if cp := bc.CurrentBlock(); !hasCheckpointRecord(bc.db, cp) {
		t.Errorf("mined checkpoint #%v not recorded", cp.Number())
	}
}

// TestPosvCheckpointKnownCanonicalFollowsHeadAncestry: after a header-only reorg the
// canonical index points at side block #8', which is not an ancestor of the full head
// #12. Writing #8' as a known block must still reorg onto it, as upstream does.
func TestPosvCheckpointKnownCanonicalFollowsHeadAncestry(t *testing.T) {
	e := newElectionTest(t)
	e.config.Viction.ValidatorMaxCount = 1
	all := e.soloChain(12)
	side := e.soloSide(all[4], 20, 50, nil) // #6'..#20'
	bc := newCheckpointChain(t, e, electionTestBackend{}, false)
	defer bc.StopInsert() // Stop would persist the artificial diverged state
	insertElectionBlocks(t, bc, all[:5]...)
	insertElectionBlocks(t, bc, side[:3]...) // #6'..#8' executed
	insertElectionBlocks(t, bc, all[5:]...)  // main #6..#12 heavier, head #12
	if _, err := bc.hc.InsertHeaderChain(headersOf(side), time.Now()); err != nil {
		t.Fatal(err)
	}
	if bc.GetCanonicalHash(8) != side[2].Hash() {
		t.Fatal("fixture: header chain did not reorg onto the side branch")
	}
	bc.chainmu.Lock()
	known := bc.posvKnownCanonical(side[2])
	err := bc.writeKnownBlock(side[2])
	bc.chainmu.Unlock()
	t.Logf("RESULT posvKnownCanonical(#8')=%v writeKnownBlock: err=%v head #%v", known, err, bc.CurrentBlock().Number())
	if known || err != nil || bc.CurrentBlock().Hash() != side[2].Hash() {
		t.Errorf("known=%v err=%v head #%v, want a reorg onto #8'", known, err, bc.CurrentBlock().Number())
	}
	// The real replay case is unchanged: a canonical ancestor of the head is skipped.
	bc.chainmu.Lock()
	ancestor := bc.posvKnownCanonical(side[1])
	bc.chainmu.Unlock()
	if !ancestor {
		t.Errorf("#7' (ancestor of the head) not reported as known canonical")
	}
	// A replay that reaches the head itself must not reorg the head onto itself.
	bc.chainmu.Lock()
	self := bc.posvKnownCanonical(bc.CurrentBlock())
	bc.chainmu.Unlock()
	if !self {
		t.Errorf("the full head is not reported as known canonical")
	}
}
