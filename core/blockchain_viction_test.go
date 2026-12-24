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
	"math/big"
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
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/legacy/lending/lendingstate"
	"github.com/ethereum/go-ethereum/legacy/trading/tradingstate"
	"github.com/ethereum/go-ethereum/params"
)

// newGapTestChain returns a PoSV chain whose block #1 is a gap block, plus a
// signed block #1 built on post-state st.
func newGapTestChain(t *testing.T, fill func(*state.StateDB), mods ...func(*params.ChainConfig)) (*BlockChain, ethdb.Database, *types.Block, *state.StateDB) {
	t.Helper()
	contract := common.HexToAddress("0x0000000000000000000000000000000000000088")
	genSig := common.HexToAddress("0x01")
	cfg := *params.AllPosvProtocolChanges
	cfg.Viction = &params.VictionConfig{ValidatorContract: contract, ValidatorMaxCount: 150}
	cfg.Posv = &params.PosvConfig{Period: 2, Epoch: 6, Gap: 5} // block #1 is a gap block
	for _, mod := range mods {
		mod(&cfg)
	}

	db := rawdb.NewMemoryDatabase()
	extra := append(append(make([]byte, posv.ExtraVanity), genSig[:]...), make([]byte, posv.ExtraSeal)...)
	genesis := (&Genesis{Config: &cfg, ExtraData: extra, BaseFee: big.NewInt(params.InitialBaseFee)}).MustCommit(db)
	bc, err := NewBlockChain(db, nil, &cfg, posv.New(cfg.Posv, db), vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	st, err := bc.StateAt(genesis.Root())
	if err != nil {
		t.Fatal(err)
	}
	st.SetNonce(contract, 1) // keep account from being pruned as empty
	fill(st)
	header := &types.Header{
		ParentHash: genesis.Hash(),
		Number:     big.NewInt(1),
		Root:       st.IntermediateRoot(true),
		Difficulty: big.NewInt(1),
		GasLimit:   genesis.GasLimit(),
		BaseFee:    genesis.BaseFee(),
		Extra:      make([]byte, posv.ExtraVanity+posv.ExtraSeal),
	}
	key, _ := crypto.GenerateKey()
	sig, err := crypto.Sign(posv.SealHash(header).Bytes(), key)
	if err != nil {
		t.Fatal(err)
	}
	copy(header.Extra[posv.ExtraVanity:], sig)
	return bc, db, types.NewBlockWithHeader(header), st
}

// setCandidates stores candidates with descending caps in the 0x88 contract layout.
func setCandidates(st *state.StateDB, candidates []common.Address) {
	caps := make([]int64, len(candidates))
	for i := range candidates {
		caps[i] = int64(100 - i)
	}
	setCandidateCaps(st, candidates, caps)
}

// setCandidateCaps stores candidates with the given caps in the 0x88 contract layout.
func setCandidateCaps(st *state.StateDB, candidates []common.Address, caps []int64) {
	contract := common.HexToAddress("0x0000000000000000000000000000000000000088")
	st.SetState(contract, candidateCountSlot(), common.BigToHash(big.NewInt(int64(len(candidates)))))
	for i, a := range candidates {
		st.SetState(contract, candidateSlot(uint64(i)), a.Hash())
		st.SetState(contract, candidateInfoSlot(a), a.Hash()) // owner
		st.SetState(contract, candidateCapSlot(a), common.BigToHash(big.NewInt(caps[i])))
	}
}

func candidateCountSlot() common.Hash { return state.StorageLocationFromSlot(3).Hash() }

func candidateSlot(i uint64) common.Hash {
	return state.StorageLocationOfDynamicArrayElement(state.StorageLocationFromSlot(3), i, 160).Hash()
}

func candidateInfoSlot(a common.Address) common.Hash {
	return state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(1), a.Hash().Bytes()).Hash()
}

func candidateCapSlot(a common.Address) common.Hash {
	info := state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(1), a.Hash().Bytes())
	return state.StorageLocationOfStructElement(info, common.Big1).Hash()
}

// Writing a gap block persists its election with it, read from the block's own
// post-state, whatever the chain heads point at.
func TestWriteBlockWithStateStoresGapElection(t *testing.T) {
	elected := []common.Address{common.HexToAddress("0x0a"), common.HexToAddress("0x0b")}
	bc, db, block, st := newGapTestChain(t, func(st *state.StateDB) { setCandidates(st, elected) })
	defer bc.Stop()

	if _, err := bc.WriteBlockWithState(block, nil, nil, st, false); err != nil {
		t.Fatalf("WriteBlockWithState: %v", err)
	}
	// Fresh engine: election must come from disk, keyed by gap hash.
	snap, err := posv.New(bc.Config().Posv, db).GetSnapshot(bc, block.Header())
	if err != nil {
		t.Fatal(err)
	}
	if got := len(snap.SignersNext); got != len(elected) {
		t.Fatalf("SignersNext = %v, want %v", snap.SignersNext, elected)
	}
	for _, a := range elected {
		if _, ok := snap.SignersNext[a]; !ok {
			t.Fatalf("SignersNext = %v, missing %v", snap.SignersNext, a)
		}
	}
}

// A failed election rejects the gap block: neither block, head nor snapshot is
// written, so a retry re-runs the election instead of skipping a known block.
func TestWriteBlockWithStateFailedElectionWritesNothing(t *testing.T) {
	bc, db, block, st := newGapTestChain(t, func(*state.StateDB) {}) // no candidates
	defer bc.Stop()

	if _, err := bc.WriteBlockWithState(block, nil, nil, st, false); !errors.Is(err, ErrNoValidators) {
		t.Fatalf("WriteBlockWithState err = %v, want %v", err, ErrNoValidators)
	}
	if bc.HasBlock(block.Hash(), 1) {
		t.Fatal("gap block written despite failed election")
	}
	if bc.CurrentBlock().NumberU64() != 0 {
		t.Fatalf("head moved to #%d despite failed election", bc.CurrentBlock().NumberU64())
	}
	if hasKey(t, db, "posv-", block.Hash()) {
		t.Fatal("gap snapshot written despite failed election")
	}
	if hasKey(t, db, "posv-election-", block.Hash()) {
		t.Fatal("election record written despite failed election")
	}
}

var errInjectedRead = errors.New("injected storage read failure")

func hasKey(t *testing.T, db ethdb.KeyValueReader, prefix string, hash common.Hash) bool {
	t.Helper()
	has, err := db.Has(append([]byte(prefix), hash.Bytes()...))
	if err != nil {
		t.Fatal(err)
	}
	return has
}

// faultyStateDatabase fails reads of the 0x88 storage trie: opening it when openErr is set,
// or reading the slots in failSlots.
type faultyStateDatabase struct {
	state.Database
	contract  common.Hash // address hash of 0x88
	openErr   bool
	failSlots map[common.Hash]bool
}

func (db *faultyStateDatabase) OpenStorageTrie(addrHash, root common.Hash) (state.Trie, error) {
	if addrHash != db.contract {
		return db.Database.OpenStorageTrie(addrHash, root)
	}
	// After a failed open the state object retries with an empty root, which must succeed.
	if db.openErr && root != (common.Hash{}) {
		return nil, errInjectedRead
	}
	tr, err := db.Database.OpenStorageTrie(addrHash, root)
	if err != nil {
		return nil, err
	}
	return &faultyTrie{Trie: tr, failSlots: db.failSlots}, nil
}

type faultyTrie struct {
	state.Trie
	failSlots map[common.Hash]bool
}

func (t *faultyTrie) TryGet(key []byte) ([]byte, error) {
	if t.failSlots[common.BytesToHash(key)] {
		return nil, errInjectedRead
	}
	return t.Trie.TryGet(key)
}

// electionFaultTest is a PoSV chain whose block #1 is a gap block electing one validator
// from A (cap 100) and B (cap 99), with G as the genesis signer.
type electionFaultTest struct {
	bc       *BlockChain
	db       ethdb.Database
	block    *types.Block
	parent   common.Hash // committed state the gap block's post-state is opened on
	modify   bool        // the gap block also writes to 0x88
	contract common.Address
	a, b, g  common.Address
}

func newElectionFaultTest(t *testing.T, modify, headerPresent bool) *electionFaultTest {
	t.Helper()
	e := &electionFaultTest{
		modify:   modify,
		contract: common.HexToAddress("0x0000000000000000000000000000000000000088"),
		a:        common.HexToAddress("0x0a"),
		b:        common.HexToAddress("0x0b"),
		g:        common.HexToAddress("0x01"),
	}
	cfg := *params.AllPosvProtocolChanges
	cfg.Viction = &params.VictionConfig{ValidatorContract: e.contract, ValidatorMaxCount: 1}
	cfg.Posv = &params.PosvConfig{Period: 2, Epoch: 6, Gap: 5} // block #1 is a gap block

	e.db = rawdb.NewMemoryDatabase()
	extra := append(append(make([]byte, posv.ExtraVanity), e.g[:]...), make([]byte, posv.ExtraSeal)...)
	genesis := (&Genesis{Config: &cfg, ExtraData: extra, BaseFee: big.NewInt(params.InitialBaseFee)}).MustCommit(e.db)
	bc, err := NewBlockChain(e.db, nil, &cfg, posv.New(cfg.Posv, e.db), vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.bc = bc
	st, err := bc.StateAt(genesis.Root())
	if err != nil {
		t.Fatal(err)
	}
	st.SetNonce(e.contract, 1) // keep account from being pruned as empty
	setCandidateCaps(st, []common.Address{e.a, e.b}, []int64{100, 99})
	// Commit, so the election reads the storage trie rather than dirty values.
	if e.parent, err = st.Commit(true); err != nil {
		t.Fatal(err)
	}
	header := &types.Header{
		ParentHash: genesis.Hash(),
		Number:     big.NewInt(1),
		Root:       e.postState(t, bc.StateCache()).IntermediateRoot(true),
		Difficulty: big.NewInt(1),
		GasLimit:   genesis.GasLimit(),
		BaseFee:    genesis.BaseFee(),
		Extra:      make([]byte, posv.ExtraVanity+posv.ExtraSeal),
	}
	key, _ := crypto.GenerateKey()
	sig, err := crypto.Sign(posv.SealHash(header).Bytes(), key)
	if err != nil {
		t.Fatal(err)
	}
	copy(header.Extra[posv.ExtraVanity:], sig)
	e.block = types.NewBlockWithHeader(header)
	if headerPresent {
		rawdb.WriteHeader(e.db, header)
	}
	return e
}

// postState opens the gap block's post-state through sdb, reading storage from the trie.
func (e *electionFaultTest) postState(t *testing.T, sdb state.Database) *state.StateDB {
	t.Helper()
	st, err := state.New(e.parent, sdb, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e.modify {
		st.SetState(e.contract, common.HexToHash("0xff"), common.HexToHash("0x01"))
	}
	return st
}

func checkSignersNext(t *testing.T, engine *posv.Posv, bc *BlockChain, header *types.Header, want common.Address) {
	t.Helper()
	snap, err := engine.GetSnapshot(bc, header)
	if err != nil {
		t.Fatalf("GetSnapshot: %v", err)
	}
	if _, ok := snap.SignersNext[want]; !ok || len(snap.SignersNext) != 1 {
		t.Fatalf("SignersNext = %v, want {%v}", snap.SignersNext, want)
	}
}

// A failed read of the validator contract fails the gap block before either election record is
// staged, so the block, the gap snapshot and the election record stay unwritten and unpublished.
// Each case would otherwise elect B: A's stake reads as zero or A's address is skipped.
func TestUpdateValidatorsReadFailureWritesNothing(t *testing.T) {
	a := common.HexToAddress("0x0a")
	tests := []struct {
		name          string
		modify        bool // the gap block also writes to 0x88
		headerPresent bool // the gap header is in the database before the import
		openErr       bool
		failSlots     []common.Hash
	}{
		{name: "stake of A, 0x88 read only, no header", failSlots: []common.Hash{candidateCapSlot(a)}},
		{name: "stake of A, 0x88 modified, header present", modify: true, headerPresent: true, failSlots: []common.Hash{candidateCapSlot(a)}},
		{name: "address of A, 0x88 read only, header present", headerPresent: true, failSlots: []common.Hash{candidateSlot(0)}},
		{name: "address of A, 0x88 modified, no header", modify: true, failSlots: []common.Hash{candidateSlot(0)}},
		{name: "candidate count, 0x88 read only, no header", failSlots: []common.Hash{candidateCountSlot()}},
		{name: "storage trie open, 0x88 read only, no header", openErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newElectionFaultTest(t, tt.modify, tt.headerPresent)
			defer e.bc.Stop()
			hash := e.block.Hash()
			engine := e.bc.Engine().(*posv.Posv)

			faulty := &faultyStateDatabase{
				Database:  e.bc.StateCache(),
				contract:  crypto.Keccak256Hash(e.contract.Bytes()),
				openErr:   tt.openErr,
				failSlots: make(map[common.Hash]bool),
			}
			for _, slot := range tt.failSlots {
				faulty.failSlots[slot] = true
			}
			_, err := e.bc.WriteBlockWithState(e.block, nil, nil, e.postState(t, faulty), false)
			switch {
			case err == nil:
				t.Fatal("WriteBlockWithState succeeded despite failed read")
			case errors.Is(err, ErrNoValidators):
				t.Fatalf("err = %v, want the read error", err)
			case tt.openErr:
				// The trie-open error is formatted with %v by the state object, so only its text survives.
				if !strings.Contains(err.Error(), "can't create storage trie") || !strings.Contains(err.Error(), errInjectedRead.Error()) {
					t.Fatalf("err = %v, want storage trie open error", err)
				}
			case !errors.Is(err, errInjectedRead):
				t.Fatalf("err = %v, want %v", err, errInjectedRead)
			}

			if n := e.bc.CurrentBlock().NumberU64(); n != 0 {
				t.Fatalf("head block moved to #%d", n)
			}
			if n := e.bc.CurrentHeader().Number.Uint64(); n != 0 {
				t.Fatalf("head header moved to #%d", n)
			}
			if e.bc.HasBlock(hash, 1) {
				t.Fatal("gap block written")
			}
			if hasKey(t, e.db, "posv-", hash) {
				t.Fatal("gap snapshot written")
			}
			if hasKey(t, e.db, "posv-election-", hash) {
				t.Fatal("election record written")
			}
			// The original engine must not hold the failed election: with the header present it
			// rebuilds the snapshot inheriting G's set, without it it has nothing to build from.
			if tt.headerPresent {
				if e.bc.GetHeaderByHash(hash) == nil {
					t.Fatal("preloaded gap header removed")
				}
				checkSignersNext(t, engine, e.bc, e.block.Header(), e.g)
			} else if _, err := engine.GetSnapshot(e.bc, e.block.Header()); !errors.Is(err, consensus.ErrUnknownAncestor) {
				t.Fatalf("GetSnapshot err = %v, want %v", err, consensus.ErrUnknownAncestor)
			}

			// Retry with readable storage: A wins, in memory and on disk.
			if _, err := e.bc.WriteBlockWithState(e.block, nil, nil, e.postState(t, e.bc.StateCache()), false); err != nil {
				t.Fatalf("retry: %v", err)
			}
			checkSignersNext(t, engine, e.bc, e.block.Header(), e.a)
			checkSignersNext(t, posv.New(e.bc.Config().Posv, e.db), e.bc, e.block.Header(), e.a)
			if vs, err := posv.ReadElection(e.db, hash); err != nil || len(vs) != 1 || vs[0] != e.a {
				t.Fatalf("election record = %v (err %v), want [%v]", vs, err, e.a)
			}
		})
	}
}

// With state snapshots on, a snapshot layer that errors sends 0x88 reads to the
// trie, where a failed read still fails the gap block. A layer that answers
// hides the trie fault. Layers error only when stale (flattened over) or not yet
// generated; both take this branch.
func TestUpdateValidatorsSnapshotFallbackReadFailure(t *testing.T) {
	e := newElectionFaultTest(t, false, false)
	defer e.bc.Stop()
	snaps := e.bc.Snapshots()
	if snaps == nil {
		t.Fatal("snapshots disabled")
	}
	// Flatten the parent's diff layer, so the disk layer serves 0x88.
	if err := snaps.Cap(e.parent, 0); err != nil {
		t.Fatal(err)
	}
	faulty := &faultyStateDatabase{
		Database:  e.bc.StateCache(),
		contract:  crypto.Keccak256Hash(e.contract.Bytes()),
		failSlots: map[common.Hash]bool{candidateCapSlot(e.a): true},
	}
	open := func(sdb state.Database) *state.StateDB {
		st, err := state.New(e.parent, sdb, snaps)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	// A live layer answers, so the faulty trie is never read.
	batch := e.db.NewBatch()
	if _, err := e.bc.UpdateValidators(e.block.Header(), open(faulty), batch); err != nil {
		t.Fatalf("UpdateValidators with a live snapshot layer: %v", err)
	}
	faultySt, cleanSt := open(faulty), open(e.bc.StateCache())

	// Flatten a child state into the disk layer, turning the parent layer stale.
	child := open(e.bc.StateCache())
	child.SetNonce(common.HexToAddress("0xc0"), 1)
	root, err := child.Commit(true)
	if err != nil {
		t.Fatal(err)
	}
	if err := snaps.Cap(root, 0); err != nil {
		t.Fatal(err)
	}

	_, err = e.bc.WriteBlockWithState(e.block, nil, nil, faultySt, false)
	if !errors.Is(err, errInjectedRead) {
		t.Fatalf("WriteBlockWithState err = %v, want %v", err, errInjectedRead)
	}
	if e.bc.HasBlock(e.block.Hash(), 1) || hasKey(t, e.db, "posv-", e.block.Hash()) || hasKey(t, e.db, "posv-election-", e.block.Hash()) {
		t.Fatal("gap block or election written")
	}
	// The same fallback, reading a sound trie, elects A.
	if _, err := e.bc.WriteBlockWithState(e.block, nil, nil, cleanSt, false); err != nil {
		t.Fatalf("WriteBlockWithState from the trie: %v", err)
	}
	if vs, err := posv.ReadElection(e.db, e.block.Hash()); err != nil || len(vs) != 1 || vs[0] != e.a {
		t.Fatalf("election record = %v (err %v), want [%v]", vs, err, e.a)
	}
}

// A candidate whose stake is really zero is read without error and stays a candidate.
func TestUpdateValidatorsKeepsZeroStakeCandidate(t *testing.T) {
	a, z := common.HexToAddress("0x0a"), common.HexToAddress("0x0c")
	bc, db, block, st := newGapTestChain(t, func(st *state.StateDB) {
		setCandidateCaps(st, []common.Address{a, z}, []int64{100, 0})
	})
	defer bc.Stop()

	if _, err := bc.WriteBlockWithState(block, nil, nil, st, false); err != nil {
		t.Fatalf("WriteBlockWithState: %v", err)
	}
	if vs, err := posv.ReadElection(db, block.Hash()); err != nil || len(vs) != 2 || vs[0] != a || vs[1] != z {
		t.Fatalf("election record = %v (err %v), want [%v %v]", vs, err, a, z)
	}
}

// With both heads at the gap block, the gap snapshot is byte-for-byte what the previous writer,
// SetCheckpointSigners at CurrentHeader with the election read at head, stored.
func TestWriteBlockWithStateGapSnapshotMatchesLegacyWriter(t *testing.T) {
	elected := []common.Address{common.HexToAddress("0x0a"), common.HexToAddress("0x0b")}
	bc, db, block, st := newGapTestChain(t, func(st *state.StateDB) { setCandidates(st, elected) })
	defer bc.Stop()

	if _, err := bc.WriteBlockWithState(block, nil, nil, st, false); err != nil {
		t.Fatalf("WriteBlockWithState: %v", err)
	}
	if bc.CurrentBlock().Hash() != block.Hash() || bc.CurrentHeader().Hash() != block.Hash() {
		t.Fatal("heads not aligned at the gap block")
	}
	key := append([]byte("posv-"), block.Hash().Bytes()...)
	got, err := db.Get(key)
	if err != nil {
		t.Fatal(err)
	}
	legacyDB := rawdb.NewMemoryDatabase()
	if err := posv.New(bc.Config().Posv, legacyDB).SetCheckpointSigners(bc, bc.CurrentHeader(), elected); err != nil {
		t.Fatal(err)
	}
	want, err := legacyDB.Get(key)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("gap snapshot = %s, legacy writer stored %s", got, want)
	}
}

// The gap block's election is also recorded under its own key, in election order, which here
// differs from address order. The generic snapshot writer, which takes any list, does not write it.
func TestWriteBlockWithStateStoresElectionRecord(t *testing.T) {
	elected := []common.Address{common.HexToAddress("0x0b"), common.HexToAddress("0x0a")} // caps 100, 99
	bc, db, block, st := newGapTestChain(t, func(st *state.StateDB) { setCandidates(st, elected) })
	defer bc.Stop()

	if _, err := bc.WriteBlockWithState(block, nil, nil, st, false); err != nil {
		t.Fatalf("WriteBlockWithState: %v", err)
	}
	if vs, err := posv.ReadElection(db, block.Hash()); err != nil || len(vs) != 2 || vs[0] != elected[0] || vs[1] != elected[1] {
		t.Fatalf("election record = %v (err %v), want %v", vs, err, elected)
	}

	otherDB := rawdb.NewMemoryDatabase()
	if err := posv.New(bc.Config().Posv, otherDB).SetCheckpointSigners(bc, block.Header(), []common.Address{common.HexToAddress("0x0c")}); err != nil {
		t.Fatal(err)
	}
	if hasKey(t, otherDB, "posv-election-", block.Hash()) {
		t.Fatal("SetCheckpointSigners wrote an election record")
	}
}

// splitHeadsAtGap7 makes headers #2..#7 on top of block #1 canonical and moves the header head
// to gap block #7, as in header-first sync, while no block past genesis has been executed.
func splitHeadsAtGap7(t *testing.T, bc *BlockChain, db ethdb.Database, block *types.Block) *types.Header {
	t.Helper()
	parent := block.Header()
	for n := uint64(2); n <= 7; n++ {
		h := &types.Header{
			ParentHash: parent.Hash(),
			Number:     new(big.Int).SetUint64(n),
			Root:       common.HexToHash("0x07"), // #7's state, electing another set, is never read
			Difficulty: big.NewInt(1),
			GasLimit:   parent.GasLimit,
			BaseFee:    parent.BaseFee,
			Extra:      make([]byte, posv.ExtraVanity+posv.ExtraSeal),
		}
		rawdb.WriteHeader(db, h)
		rawdb.WriteCanonicalHash(db, h.Hash(), n)
		parent = h
	}
	rawdb.WriteCanonicalHash(db, block.Hash(), 1)
	if (parent.Number.Uint64()+bc.Config().Posv.Gap)%bc.Config().Posv.Epoch != 0 {
		t.Fatalf("#%d is not a gap block", parent.Number)
	}
	bc.hc.SetCurrentHeader(parent)
	return parent
}

// With the header head at a later gap block (#7) and the block head behind it, executing gap
// block #1 records #1's own election under #1's hash. The previous writer read the head state
// but keyed it by the head header, storing #1's election under #7's hash.
func TestWriteBlockWithStateSplitHeadsKeysElectionByGapBlock(t *testing.T) {
	elected := []common.Address{common.HexToAddress("0x0a")}
	bc, db, block, st := newGapTestChain(t, func(st *state.StateDB) { setCandidates(st, elected) })
	defer bc.Stop()

	gap7 := splitHeadsAtGap7(t, bc, db, block)

	if _, err := bc.WriteBlockWithState(block, nil, nil, st, false); err != nil {
		t.Fatalf("WriteBlockWithState: %v", err)
	}
	if bc.CurrentBlock().Hash() != block.Hash() || bc.CurrentHeader().Hash() != gap7.Hash() {
		t.Fatalf("heads = block #%d, header #%d, want block #1, header #7", bc.CurrentBlock().NumberU64(), bc.CurrentHeader().Number)
	}
	checkSignersNext(t, posv.New(bc.Config().Posv, db), bc, block.Header(), elected[0])
	if vs, err := posv.ReadElection(db, block.Hash()); err != nil || len(vs) != 1 || vs[0] != elected[0] {
		t.Fatalf("election record = %v (err %v), want %v", vs, err, elected)
	}
	if hasKey(t, db, "posv-", gap7.Hash()) || hasKey(t, db, "posv-election-", gap7.Hash()) {
		t.Fatal("election written under the header head's gap block #7")
	}
}

// The sort rule follows the gap block's height, not the header head's. Gap block #1 is executed
// while the header head is gap block #7. Seven candidates with equal stake and a cap of six
// make the two rules elect different sets: the legacy sort keeps candidate 0, the Atlas sort
// keeps candidate 6. With Atlas at #2 only the header head is past activation.
func TestUpdateValidatorsAtlasSortFollowsGapBlock(t *testing.T) {
	candidates := make([]common.Address, 7)
	for i := range candidates {
		candidates[i] = common.BigToAddress(big.NewInt(int64(0xa0 + i)))
	}
	pick := func(idx ...int) []common.Address {
		vs := make([]common.Address, len(idx))
		for i, j := range idx {
			vs[i] = candidates[j]
		}
		return vs
	}
	tests := []struct {
		name  string
		atlas int64
		want  []common.Address
	}{
		{"gap block before Atlas, header head after", 2, pick(0, 5, 4, 3, 2, 1)},
		{"gap block and header head after Atlas", 1, pick(6, 5, 4, 3, 2, 1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bc, db, block, st := newGapTestChain(t,
				func(st *state.StateDB) { setCandidateCaps(st, candidates, []int64{1, 1, 1, 1, 1, 1, 1}) },
				func(cfg *params.ChainConfig) {
					cfg.AtlasBlock = big.NewInt(tt.atlas)
					// Forks ordered after Atlas may not activate before it.
					for _, f := range []**big.Int{&cfg.AtlasRefreshBlock, &cfg.PrometheusBlock, &cfg.BerlinBlock, &cfg.LondonBlock} {
						*f = big.NewInt(tt.atlas)
					}
					cfg.Viction.ValidatorMaxCount = 6
				})
			defer bc.Stop()
			gap7 := splitHeadsAtGap7(t, bc, db, block)
			if !bc.Config().IsAtlas(gap7.Number) {
				t.Fatal("header head #7 is before Atlas")
			}
			if _, err := bc.WriteBlockWithState(block, nil, nil, st, false); err != nil {
				t.Fatalf("WriteBlockWithState: %v", err)
			}
			vs, err := posv.ReadElection(db, block.Hash())
			if err != nil || !reflect.DeepEqual(vs, tt.want) {
				t.Fatalf("election record = %v (err %v), want %v", vs, err, tt.want)
			}
			snap, err := posv.New(bc.Config().Posv, db).GetSnapshot(bc, block.Header())
			if err != nil {
				t.Fatalf("GetSnapshot: %v", err)
			}
			if len(snap.SignersNext) != len(tt.want) {
				t.Fatalf("SignersNext = %v, want %v", snap.SignersNext, tt.want)
			}
			for _, a := range tt.want {
				if _, ok := snap.SignersNext[a]; !ok {
					t.Fatalf("SignersNext = %v, want %v", snap.SignersNext, tt.want)
				}
			}
		})
	}
}

var errDiskFull = errors.New("no space left on device")

// fullDisk fails every batch write.
type fullDisk struct{ ethdb.Database }

type fullDiskBatch struct{ ethdb.Batch }

func (d fullDisk) NewBatch() ethdb.Batch { return fullDiskBatch{d.Database.NewBatch()} }

func (fullDiskBatch) Write() error { return errDiskFull }

// The real engines import core, these keep an empty state.
type testTradingEngine struct {
	TradingEngine
	cache tradingstate.Database
}

func (e testTradingEngine) GetStateCache() tradingstate.Database { return e.cache }

func (e testTradingEngine) GetTradingState(*types.Block, common.Address) (*tradingstate.TradingStateDB, error) {
	return tradingstate.New(tradingstate.EmptyRoot, e.cache)
}

type testLendingEngine struct {
	LendingEngine
	cache lendingstate.Database
}

func (e testLendingEngine) GetStateCache() lendingstate.Database { return e.cache }

func (e testLendingEngine) GetLendingState(*types.Block, common.Address) (*lendingstate.LendingStateDB, error) {
	return lendingstate.New(lendingstate.EmptyRoot, e.cache)
}

// A block whose native state was not written must not become the head: its child could never
// be imported, and importing it again would skip it as known.
func TestInsertChainNativeStateWriteFailure(t *testing.T) {
	for name, archive := range map[string]bool{"full": false, "archive": true} {
		t.Run(name, func(t *testing.T) {
			e := newElectionTest(t)
			e.config.Viction.ValidatorMaxCount = 1
			blocks := e.soloChain(12) // native trading starts after the first checkpoint, #10
			e.config.TIPNativeTradingBlock = common.Big0

			bc := openChain(t, e, archive)
			defer bc.Stop()
			setDisks := func(trading, lending ethdb.Database) {
				bc.SetTradingEngine(testTradingEngine{cache: tradingstate.NewDatabase(trading)})
				bc.SetLendingEngine(testLendingEngine{cache: lendingstate.NewDatabase(lending)})
			}
			insertElectionBlocks(t, bc, blocks[:10]...)

			disk := rawdb.NewMemoryDatabase()
			for _, disks := range [][2]ethdb.Database{{fullDisk{disk}, disk}, {disk, fullDisk{disk}}} {
				setDisks(disks[0], disks[1])
				if _, err := bc.InsertChain(blocks[10:]); !errors.Is(err, errDiskFull) {
					t.Fatalf("err = %v, want %v", err, errDiskFull)
				}
				if head := bc.CurrentBlock().NumberU64(); head != 10 {
					t.Fatalf("head = #%d after the failed write, want #10", head)
				}
			}
			setDisks(disk, disk)
			insertElectionBlocks(t, bc, blocks[10:]...)
		})
	}
}
