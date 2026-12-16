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

// The tests of this file use only APIs that predate #156, so the same file runs on
// the baseline and its RESULT lines can be compared line for line.

import (
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// checkpointFixture returns #1..#9 (gap #5 elects B and A) and checkpoint #10 carrying
// that election; #1 and #10 change C's stake, so both hold a transaction.
func checkpointFixture(e *electionTest) (types.Blocks, *types.Block) {
	blocks := types.Blocks{e.build(e.genesis, map[common.Address]int64{electionC: 71}, nil)}
	blocks = append(blocks, e.extend(blocks[0], 3)...)
	gap := e.build(blocks[3], map[common.Address]int64{electionB: 600, electionA: 500}, nil)
	blocks = append(append(blocks, gap), e.extend(gap, 4)...)
	return blocks, e.build(blocks[8], map[common.Address]int64{electionC: 72}, sortedAddresses([]common.Address{electionB, electionA}))
}

func headersOf(blocks types.Blocks) []*types.Header {
	out := make([]*types.Header, len(blocks))
	for i, b := range blocks {
		out[i] = b.Header()
	}
	return out
}

// TestPosvCheckpointHeaderOnly: header-only import (HeaderChain reader) keeps the full
// checkpoint check at header time. Its RESULT lines must equal the baseline's.
func TestPosvCheckpointHeaderOnly(t *testing.T) {
	for _, tt := range []struct {
		name   string
		chunks func(e *electionTest) [][]*types.Header
	}{
		{"honest one chunk", func(e *electionTest) [][]*types.Header {
			b, cp := checkpointFixture(e)
			return [][]*types.Header{headersOf(append(b, cp))}
		}},
		{"honest split before checkpoint", func(e *electionTest) [][]*types.Header {
			b, cp := checkpointFixture(e)
			return [][]*types.Header{headersOf(b), headersOf(types.Blocks{cp})}
		}},
		{"forged validators", func(e *electionTest) [][]*types.Header {
			b, _ := checkpointFixture(e)
			return [][]*types.Header{headersOf(append(b, e.build(b[8], nil, []common.Address{e.signer})))}
		}},
	} {
		e := newElectionTest(t)
		bc := e.newChain(nil)
		for i, chunk := range tt.chunks(e) {
			n, err := bc.InsertHeaderChain(chunk, 1)
			t.Logf("RESULT header-only %s chunk%d #%v..#%v: n=%d err=%v headHeader=#%v", tt.name, i, chunk[0].Number, chunk[len(chunk)-1].Number, n, err, bc.CurrentHeader().Number)
		}
		bc.Stop()
	}
}

// TestPosvCheckpointFetcherVerifyHeader: the single-header path the block fetcher uses
// keeps the full checkpoint check, also after a batch import saw the same header.
func TestPosvCheckpointFetcherVerifyHeader(t *testing.T) {
	e := newElectionTest(t)
	blocks, cp := checkpointFixture(e)
	forged := e.build(blocks[8], nil, []common.Address{e.signer})
	bc := e.newChain(nil)
	defer bc.Stop()
	insertElectionBlocks(t, bc, blocks...)
	for _, seal := range []bool{false, true} {
		errForged := bc.Engine().VerifyHeader(bc, forged.Header(), seal)
		errHonest := bc.Engine().VerifyHeader(bc, cp.Header(), seal)
		t.Logf("RESULT VerifyHeader seal=%v head #9: forged=%v honest=%v", seal, errForged, errHonest)
		if errForged == nil || errHonest != nil {
			t.Errorf("seal=%v: forged err %v, honest err %v", seal, errForged, errHonest)
		}
	}
	n, err := bc.InsertChain(types.Blocks{forged})
	t.Logf("RESULT InsertChain([forged #10]): n=%d rejected=%v head=#%v", n, err != nil, bc.CurrentBlock().Number())
	if err == nil || bc.CurrentBlock().Hash() != blocks[8].Hash() {
		t.Fatalf("forged checkpoint imported: err %v head #%v", err, bc.CurrentBlock().Number())
	}
	after := bc.Engine().VerifyHeader(bc, forged.Header(), true)
	t.Logf("RESULT VerifyHeader(forged #10) after the batch: %v", after)
	if after == nil {
		t.Error("forged checkpoint cached as verified by the batch")
	}
}
