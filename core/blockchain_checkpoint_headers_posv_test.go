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

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/posv"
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

// headerChunkResult is what InsertHeaderChain returns for one chunk, and the head header after it.
type headerChunkResult struct {
	n    int
	err  error // matched with errors.Is
	head uint64
}

// TestPosvCheckpointHeaderOnly: header-only import (HeaderChain reader) still runs the
// checkpoint check at header time. Without the gap block's state and with the test's state
// fallback disabled, an honest checkpoint cannot be confirmed, so the check refuses it as
// unavailable and writes none of its chunk. VerifyHeadersForImport would accept it unchecked.
// A forgery that copies the previous signer set is not refuted without state, so that case
// is not checked here.
func TestPosvCheckpointHeaderOnly(t *testing.T) {
	for _, tt := range []struct {
		name   string
		chunks func(e *electionTest) [][]*types.Header
		want   []headerChunkResult // one per chunk, nil when not checked
	}{
		{"honest one chunk", func(e *electionTest) [][]*types.Header {
			b, cp := checkpointFixture(e)
			return [][]*types.Header{headersOf(append(b, cp))}
		}, []headerChunkResult{{9, posv.ErrCheckpointDataUnavailable, 0}}},
		{"honest split before checkpoint", func(e *electionTest) [][]*types.Header {
			b, cp := checkpointFixture(e)
			return [][]*types.Header{headersOf(b), headersOf(types.Blocks{cp})}
		}, []headerChunkResult{{0, nil, 9}, {0, posv.ErrCheckpointDataUnavailable, 9}}},
		// Not checked: the gap block was never executed, so its snapshot still lists only the
		// genesis signer, which this forgery copies, and header-only import accepts it.
		{"forged validators", func(e *electionTest) [][]*types.Header {
			b, _ := checkpointFixture(e)
			return [][]*types.Header{headersOf(append(b, e.build(b[8], nil, []common.Address{e.signer})))}
		}, nil},
	} {
		e := newElectionTest(t)
		bc := e.newChain(nil)
		for i, chunk := range tt.chunks(e) {
			n, err := bc.InsertHeaderChain(chunk, 1)
			if i >= len(tt.want) {
				continue
			}
			want, head := tt.want[i], bc.CurrentHeader().Number.Uint64()
			if n != want.n || !errors.Is(err, want.err) || head != want.head {
				t.Errorf("%s, chunk #%v..#%v: n=%d err=%v head header #%d, want n=%d err=%v head header #%d",
					tt.name, chunk[0].Number, chunk[len(chunk)-1].Number, n, err, head, want.n, want.err, want.head)
			}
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
		if errForged == nil || errHonest != nil {
			t.Errorf("seal=%v: forged err %v, honest err %v", seal, errForged, errHonest)
		}
	}
	_, err := bc.InsertChain(types.Blocks{forged})
	if err == nil || bc.CurrentBlock().Hash() != blocks[8].Hash() {
		t.Fatalf("forged checkpoint imported: err %v head #%v", err, bc.CurrentBlock().Number())
	}
	after := bc.Engine().VerifyHeader(bc, forged.Header(), true)
	if after == nil {
		t.Error("forged checkpoint cached as verified by the batch")
	}
}
