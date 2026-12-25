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
	"crypto/ecdsa"
	"errors"
	"math/big"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/trie"
)

var (
	electionA = common.HexToAddress("0x0a")
	electionB = common.HexToAddress("0x0b")
	electionC = common.HexToAddress("0x0c")

	// electionOther runs electionContractCode outside 0x88, so a transaction can
	// write storage the election never reads.
	electionOther = common.HexToAddress("0x99")

	// electionContractCode stores calldata word 1 at the slot in calldata word 0.
	electionContractCode = []byte{0x60, 0x20, 0x35, 0x60, 0x00, 0x35, 0x55, 0x00}
)

var errElectionStateFallback = errors.New("state fallback disabled in test")

// electionTestBackend reports no penalties, attestors or rewards. It fails the
// state fallback of checkpoint verification, so a checkpoint is accepted only
// against the gap snapshot.
type electionTestBackend struct{}

func (electionTestBackend) PosvGetAttestors(*types.Header, []common.Address, *params.VictionConfig, *state.StateDB) ([]int64, error) {
	return nil, nil
}

func (electionTestBackend) PosvGetCreatorAttestorPairs(*types.Header, *types.Header, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig) (map[common.Address]common.Address, uint64, error) {
	return nil, 0, nil
}

func (electionTestBackend) PosvGetEpochRewards(*types.Header, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig, consensus.ChainReader, *state.StateDB, log.Logger) (*posv.EpochReward, error) {
	return nil, nil
}

func (electionTestBackend) PosvDistributeEpochRewards(*types.Header, *posv.EpochReward, *state.StateDB) error {
	return nil
}

func (electionTestBackend) PosvGetPenalties(*types.Header, []common.Address, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig, consensus.ChainReader, *state.StateDB) ([]common.Address, error) {
	return nil, nil
}

func (electionTestBackend) PosvGetValidators(*types.Header, *params.ChainConfig, *params.VictionConfig, consensus.ChainReader) ([]common.Address, error) {
	return nil, errElectionStateFallback
}

// sealerAuthor credits fees to the signer of blocks not yet sealed, as import
// credits them to the recovered signer.
type sealerAuthor struct {
	*posv.Posv
	signer common.Address
}

func (s sealerAuthor) Author(*types.Header) (common.Address, error) { return s.signer, nil }

// electionTest is a PoSV chain (epoch 10, gap 5, two validators elected) sealed
// by a single genesis signer. Candidates S, A, B and C stake 100, 90, 80 and 70
// in the 0x88 contract, whose code lets a transaction rewrite any stake.
type electionTest struct {
	t        *testing.T
	config   *params.ChainConfig
	db       ethdb.Database
	genesis  *types.Block
	signer   common.Address
	key      *ecdsa.PrivateKey
	bank     common.Address
	bankKey  *ecdsa.PrivateKey
	contract common.Address
	builder  *BlockChain // separate chain whose processor and state cache build the blocks
}

func newElectionTest(t *testing.T) *electionTest {
	t.Helper()
	e := &electionTest{t: t, contract: common.HexToAddress("0x88")}
	e.key, _ = crypto.GenerateKey()
	e.signer = crypto.PubkeyToAddress(e.key.PublicKey)
	e.bankKey, _ = crypto.GenerateKey()
	e.bank = crypto.PubkeyToAddress(e.bankKey.PublicKey)
	e.config = &params.ChainConfig{
		ChainID: big.NewInt(89), HomesteadBlock: big.NewInt(0), EIP150Block: big.NewInt(0), EIP155Block: big.NewInt(0),
		EIP158Block: big.NewInt(0), ByzantiumBlock: big.NewInt(0), TIP2019Block: big.NewInt(0), TIPSigningBlock: big.NewInt(0),
		TIPRandomizeBlock: big.NewInt(0), TIPGasPriceBlock: big.NewInt(0), ConstantinopleBlock: big.NewInt(0),
		PetersburgBlock: big.NewInt(0), IstanbulBlock: big.NewInt(0),
		Posv:    &params.PosvConfig{Period: 2, Epoch: 10, Gap: 5},
		Viction: &params.VictionConfig{ValidatorContract: e.contract, ValidatorMaxCount: 2},
	}
	candidates := []common.Address{e.signer, electionA, electionB, electionC}
	storage := map[common.Hash]common.Hash{candidateCountSlot(): common.BigToHash(big.NewInt(int64(len(candidates))))}
	for i, a := range candidates {
		storage[candidateSlot(uint64(i))] = a.Hash()
		storage[candidateInfoSlot(a)] = a.Hash() // owner
		storage[candidateCapSlot(a)] = common.BigToHash(big.NewInt(int64(100 - 10*i)))
	}
	extra := append(append(make([]byte, posv.ExtraVanity), e.signer[:]...), make([]byte, posv.ExtraSeal)...)
	gspec := &Genesis{
		Config: e.config, ExtraData: extra, GasLimit: params.GenesisGasLimit, Difficulty: big.NewInt(1),
		Timestamp: uint64(time.Now().Unix()) - 1000,
		Alloc: GenesisAlloc{
			e.bank:        {Balance: big.NewInt(params.Ether)},
			e.contract:    {Balance: new(big.Int), Nonce: 1, Code: electionContractCode, Storage: storage},
			electionOther: {Balance: new(big.Int), Nonce: 1, Code: electionContractCode},
		},
	}
	e.db = rawdb.NewMemoryDatabase()
	e.genesis = gspec.MustCommit(e.db)

	builderDB := rawdb.NewMemoryDatabase()
	gspec.MustCommit(builderDB)
	engine := posv.New(e.config.Posv, builderDB)
	engine.SetBackend(electionTestBackend{})
	builder, err := NewBlockChain(builderDB, nil, e.config, sealerAuthor{engine, e.signer}, vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(builder.Stop)
	e.builder = builder
	return e
}

// newChain opens a chain on the test database with a fresh engine, as a node
// start does.
func (e *electionTest) newChain(shouldPreserve func(*types.Block) bool) *BlockChain {
	e.t.Helper()
	engine := posv.New(e.config.Posv, e.db)
	engine.SetBackend(electionTestBackend{})
	bc, err := NewBlockChain(e.db, nil, e.config, engine, vm.Config{}, shouldPreserve, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	return bc
}

// build returns a block sealed by the genesis signer on parent. Each stakes entry
// is sent to 0x88 as a transaction setting that candidate's stake. A checkpoint
// carries validators in its extra-data.
func (e *electionTest) build(parent *types.Block, stakes map[common.Address]int64, validators []common.Address) *types.Block {
	e.t.Helper()
	st, err := state.New(parent.Root(), e.builder.StateCache(), nil)
	if err != nil {
		e.t.Fatal(err)
	}
	number := new(big.Int).Add(parent.Number(), common.Big1)
	extra := make([]byte, posv.ExtraVanity)
	for _, v := range validators {
		extra = append(extra, v[:]...)
	}
	header := &types.Header{
		ParentHash: parent.Hash(),
		Number:     number,
		GasLimit:   parent.GasLimit(),
		Time:       parent.Time() + e.config.Posv.Period,
		Difficulty: big.NewInt(1), // one validator, always in turn
		Extra:      append(extra, make([]byte, posv.ExtraSeal)...),
	}
	// Sort the candidates so the transaction order, and the block, is deterministic.
	addrs := make([]common.Address, 0, len(stakes))
	for a := range stakes {
		addrs = append(addrs, a)
	}
	sort.Slice(addrs, func(i, j int) bool { return bytes.Compare(addrs[i][:], addrs[j][:]) < 0 })
	var txs []*types.Transaction
	for i, a := range addrs {
		data := append(candidateCapSlot(a).Bytes(), common.BigToHash(big.NewInt(stakes[a])).Bytes()...)
		tx := types.NewTransaction(st.GetNonce(e.bank)+uint64(i), e.contract, new(big.Int), 100000, big.NewInt(1), data)
		signed, err := types.SignTx(tx, types.MakeSigner(e.config, number), e.bankKey)
		if err != nil {
			e.t.Fatal(err)
		}
		txs = append(txs, signed)
	}
	receipts, _, used, err := e.builder.Processor().Process(types.NewBlockWithHeader(header).WithBody(txs, nil), st, nil, vm.Config{})
	if err != nil {
		e.t.Fatal(err)
	}
	for _, r := range receipts {
		if r.Status != types.ReceiptStatusSuccessful {
			e.t.Fatalf("stake transaction failed in block #%v", number)
		}
	}
	header.GasUsed = used
	header.Root = st.IntermediateRoot(e.config.IsEIP158(number))
	if _, err := st.Commit(e.config.IsEIP158(number)); err != nil {
		e.t.Fatal(err)
	}
	block := types.NewBlock(header, txs, nil, receipts, trie.NewStackTrie(nil))
	sealed := block.Header()
	sig, err := crypto.Sign(posv.SealHash(sealed).Bytes(), e.key)
	if err != nil {
		e.t.Fatal(err)
	}
	copy(sealed.Extra[len(sealed.Extra)-posv.ExtraSeal:], sig)
	return block.WithSeal(sealed)
}

// extend builds n empty blocks on parent and returns them.
func (e *electionTest) extend(parent *types.Block, n int) []*types.Block {
	e.t.Helper()
	blocks := make([]*types.Block, n)
	for i := range blocks {
		blocks[i] = e.build(parent, nil, nil)
		parent = blocks[i]
	}
	return blocks
}

func insertElectionBlocks(t *testing.T, bc *BlockChain, blocks ...*types.Block) {
	t.Helper()
	if n, err := bc.InsertChain(blocks); err != nil {
		t.Fatalf("InsertChain of block #%v: %v", blocks[n].Number(), err)
	}
}

func sortedAddresses(vs []common.Address) []common.Address {
	out := append([]common.Address(nil), vs...)
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i][:], out[j][:]) < 0 })
	return out
}

// checkElection checks that gap block gap elected want, in election order: in the
// snapshot bc's engine serves and in the election record.
func checkElection(t *testing.T, bc *BlockChain, db ethdb.Database, gap *types.Header, want []common.Address) {
	t.Helper()
	snap, err := bc.Engine().(*posv.Posv).GetSnapshot(bc, gap)
	if err != nil {
		t.Errorf("GetSnapshot of gap block #%v: %v", gap.Number, err)
	} else {
		got := make([]common.Address, 0, len(snap.SignersNext))
		for a := range snap.SignersNext {
			got = append(got, a)
		}
		if got = sortedAddresses(got); !equalAddresses(got, sortedAddresses(want)) {
			t.Errorf("gap snapshot #%v SignersNext = %v, want %v", gap.Number, got, sortedAddresses(want))
		}
	}
	if vs, err := posv.ReadElection(db, gap.Hash()); err != nil || !equalAddresses(vs, want) {
		t.Errorf("election record of gap block #%v = %v (err %v), want %v", gap.Number, vs, err, want)
	}
}

// checkPrepare checks that the engine prepares the checkpoint on parent with want
// as its validators.
func checkPrepare(t *testing.T, bc *BlockChain, parent *types.Block, want []common.Address) {
	t.Helper()
	header := &types.Header{ParentHash: parent.Hash(), Number: new(big.Int).Add(parent.Number(), common.Big1)}
	if err := bc.Engine().Prepare(bc, header); err != nil {
		t.Errorf("Prepare checkpoint #%v: %v", header.Number, err)
		return
	}
	if got := posv.ExtractValidatorsFromCheckpointHeader(header); !equalAddresses(got, sortedAddresses(want)) {
		t.Errorf("prepared checkpoint #%v validators = %v, want %v", header.Number, got, sortedAddresses(want))
	}
}

func equalAddresses(a, b []common.Address) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestElectionSideChainGapBlockPromotedByReorg: a gap block first executed on a
// lighter fork, then made canonical by a reorg, elects from its own post-state
// under its own hash, and the next checkpoint on its fork is prepared and
// accepted with that election, also after a restart.
// The previous writer elected from the canonical head's state and keyed the
// result by the head header, so the fork's gap block kept the genesis set.
func TestElectionSideChainGapBlockPromotedByReorg(t *testing.T) {
	e := newElectionTest(t)
	common4 := e.extend(e.genesis, 4)

	// Canonical fork: gap block X elects E1 = [C S].
	x5 := e.build(common4[3], map[common.Address]int64{electionC: 700}, nil)
	xTail := e.extend(x5, 2)
	e1 := []common.Address{electionC, e.signer}

	// Competing fork: gap block Y elects E2 = [B A], unlike address order.
	y5 := e.build(common4[3], map[common.Address]int64{electionB: 600, electionA: 500}, nil)
	yTail := e.extend(y5, 4) // #6..#9
	e2 := []common.Address{electionB, electionA}
	y10 := e.build(yTail[3], nil, sortedAddresses(e2))
	stale10 := e.build(yTail[3], nil, []common.Address{e.signer})

	// Ties keep the X fork, so only a strictly heavier Y fork reorgs.
	xFork := map[common.Hash]bool{x5.Hash(): true, xTail[0].Hash(): true, xTail[1].Hash(): true}
	bc := e.newChain(func(b *types.Block) bool { return xFork[b.Hash()] })
	insertElectionBlocks(t, bc, append(append(common4, x5), xTail...)...)
	insertElectionBlocks(t, bc, y5, yTail[0])
	if head := bc.CurrentBlock(); head.Hash() != xTail[1].Hash() {
		t.Fatalf("head = #%v, want X fork #7", head.Number())
	}
	if !bc.HasBlockAndState(y5.Hash(), 5) {
		t.Fatal("gap block Y not executed as a side block")
	}
	insertElectionBlocks(t, bc, yTail[1:]...)
	if head := bc.CurrentBlock(); head.Hash() != yTail[3].Hash() {
		t.Fatalf("head = #%v %x, want Y fork #9", head.Number(), head.Hash())
	}
	if h := bc.GetHeaderByNumber(5); h.Hash() != y5.Hash() {
		t.Fatal("gap block Y not canonical after the reorg")
	}

	checkElection(t, bc, e.db, x5.Header(), e1)
	checkElection(t, bc, e.db, y5.Header(), e2)
	checkPrepare(t, bc, yTail[3], e2)

	// Restart: a fresh engine finds the election on disk.
	bc.Stop()
	bc = e.newChain(nil)
	defer bc.Stop()
	if head := bc.CurrentBlock(); head.Hash() != yTail[3].Hash() {
		t.Fatalf("head after restart = #%v, want Y fork #9", head.Number())
	}
	checkElection(t, bc, e.db, x5.Header(), e1)
	checkElection(t, bc, e.db, y5.Header(), e2)
	checkPrepare(t, bc, yTail[3], e2)

	// The snapshot check fails, state is refused by the backend; the recorded election refutes it.
	if _, err := bc.InsertChain(types.Blocks{stale10}); err == nil || errors.Is(err, posv.ErrCheckpointDataUnavailable) || !strings.Contains(err.Error(), "invalid validator list") {
		t.Errorf("checkpoint with the genesis set: err = %v, want an invalid validator list", err)
	}
	if _, err := bc.InsertChain(types.Blocks{y10}); err != nil {
		t.Errorf("checkpoint with Y's election rejected: %v", err)
	} else if head := bc.CurrentBlock(); head.Hash() != y10.Hash() {
		t.Errorf("head = #%v, want checkpoint #10", head.Number())
	}
}

// TestElectionSplitHeadsReexecutedGapBlock: after an unclean stop the head
// block is repaired back to genesis, the last block with state, while the
// header head stays at #8. Re-importing from gap block #5 hits its stateless
// parent, so the side-chain path re-executes #1..#8. The re-executed #5 records
// its election under #5's hash, never under the header head's. The next
// checkpoint is accepted with it, and after a restart it is still prepared
// with it. The previous writer keyed the re-executed election by the header
// head #8.
func TestElectionSplitHeadsReexecutedGapBlock(t *testing.T) {
	e := newElectionTest(t)
	// #1 changes state, so no block past genesis shares its root.
	blocks := []*types.Block{e.build(e.genesis, map[common.Address]int64{electionC: 71}, nil)}
	blocks = append(blocks, e.extend(blocks[0], 3)...)
	gap := e.build(blocks[3], map[common.Address]int64{electionB: 600, electionA: 500}, nil)
	blocks = append(append(blocks, gap), e.extend(gap, 4)...) // #1..#9
	e2 := []common.Address{electionB, electionA}
	checkpoint := e.build(blocks[8], nil, sortedAddresses(e2))
	head8 := blocks[7]

	crashed := e.newChain(nil)
	insertElectionBlocks(t, crashed, blocks[:8]...)
	// No Stop: the dirty state of #1..#8 never reaches the database. Stop the
	// crashed chain only after the test, since Stop flushes state into the database.
	crashed.StopInsert()
	t.Cleanup(crashed.Stop)
	// Drop what the first run wrote for #5, so only the re-execution can write it.
	for _, prefix := range []string{"posv-", "posv-election-"} {
		if err := e.db.Delete(append([]byte(prefix), gap.Hash().Bytes()...)); err != nil {
			t.Fatal(err)
		}
		if hasKey(t, e.db, prefix, gap.Hash()) {
			t.Fatalf("%s#5 still stored before the re-import", prefix)
		}
	}

	bc := e.newChain(nil)
	if n := bc.CurrentBlock().NumberU64(); n != 0 {
		t.Fatalf("head block after repair = #%d, want #0", n)
	}
	if h := bc.CurrentHeader(); h.Hash() != head8.Hash() {
		t.Fatalf("head header after repair = #%v, want #8", h.Number)
	}
	insertElectionBlocks(t, bc, blocks[4:8]...)
	if b, h := bc.CurrentBlock(), bc.CurrentHeader(); b.Hash() != head8.Hash() || h.Hash() != head8.Hash() {
		t.Fatalf("heads = block #%v, header #%v, want #8", b.Number(), h.Number)
	}

	check := func(bc *BlockChain) {
		t.Helper()
		checkElection(t, bc, e.db, gap.Header(), e2)
		if hasKey(t, e.db, "posv-", head8.Hash()) || hasKey(t, e.db, "posv-election-", head8.Hash()) {
			t.Error("election written under the header head #8")
		}
	}
	check(bc)
	insertElectionBlocks(t, bc, blocks[8])
	checkPrepare(t, bc, blocks[8], e2)
	if _, err := bc.InsertChain(types.Blocks{checkpoint}); err != nil {
		t.Errorf("checkpoint with #5's election rejected: %v", err)
	}

	bc.Stop()
	bc = e.newChain(nil)
	defer bc.Stop()
	check(bc)
	checkPrepare(t, bc, blocks[8], e2)
}

// TestElectionGapBlockReadFailureNotImported: a failed read of 0x88 storage while
// importing gap block #5 fails InsertChain with that error and writes neither the
// block nor its election, on disk or in the engine. Once storage reads again, the
// same blocks import with the correct election, and the next checkpoint gets it,
// also after a restart. Without the check, S's stake reads as zero and the gap
// block is imported electing [C A].
func TestElectionGapBlockReadFailureNotImported(t *testing.T) {
	e := newElectionTest(t)
	prefix := e.extend(e.genesis, 4)
	gap := e.build(prefix[3], map[common.Address]int64{electionC: 700}, nil)
	tail := e.extend(gap, 4) // #6..#9
	want := []common.Address{electionC, e.signer}
	checkpoint := e.build(tail[3], nil, sortedAddresses(want))
	wrong := e.build(tail[3], nil, sortedAddresses([]common.Address{electionC, electionA}))

	// Snapshots off: with them, storage is read from the snapshot and never reaches
	// the storage trie the fault is injected in.
	cacheConfig := *defaultCacheConfig
	cacheConfig.SnapshotLimit = 0
	engine := posv.New(e.config.Posv, e.db)
	engine.SetBackend(electionTestBackend{})
	bc, err := NewBlockChain(e.db, &cacheConfig, e.config, engine, vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bc.Stop) // Stop is idempotent
	insertElectionBlocks(t, bc, prefix...)

	// Only the gap block's import reads through the fault, which fails S's stake.
	stateCache := bc.stateCache
	bc.stateCache = &faultyStateDatabase{
		Database:  stateCache,
		contract:  crypto.Keccak256Hash(e.contract.Bytes()),
		failSlots: map[common.Hash]bool{candidateCapSlot(e.signer): true},
	}
	n, err := bc.InsertChain(append(types.Blocks{gap}, tail...))
	bc.stateCache = stateCache
	if !errors.Is(err, errInjectedRead) || n != 0 {
		t.Fatalf("InsertChain = (%d, %v), want (0, %v)", n, err, errInjectedRead)
	}
	// The election must reject the block, not a later state commit.
	if !strings.Contains(err.Error(), "failed to read validators of gap block #5") {
		t.Errorf("InsertChain error %q does not come from the election", err)
	}
	if b, h := bc.CurrentBlock(), bc.CurrentHeader(); b.Hash() != prefix[3].Hash() || h.Hash() != prefix[3].Hash() {
		t.Errorf("heads = block #%v, header #%v, want #4", b.Number(), h.Number)
	}
	if bc.HasBlock(gap.Hash(), 5) {
		t.Error("gap block written")
	}
	if hasKey(t, e.db, "posv-", gap.Hash()) {
		t.Error("gap snapshot of #5 written")
	}
	if vs, err := posv.ReadElection(e.db, gap.Hash()); err == nil {
		t.Errorf("election %v recorded for #5", vs)
	}
	// Neither engine holds a snapshot of the unwritten gap block to serve.
	for name, eng := range map[string]*posv.Posv{"same": engine, "fresh": posv.New(e.config.Posv, e.db)} {
		if _, err := eng.GetSnapshot(bc, gap.Header()); !errors.Is(err, consensus.ErrUnknownAncestor) {
			t.Errorf("%s engine GetSnapshot of #5: err = %v, want %v", name, err, consensus.ErrUnknownAncestor)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	insertElectionBlocks(t, bc, append(types.Blocks{gap}, tail...)...)
	checkElection(t, bc, e.db, gap.Header(), want)
	checkPrepare(t, bc, tail[3], want)

	bc.Stop()
	bc = e.newChain(nil)
	defer bc.Stop()
	if head := bc.CurrentBlock(); head.Hash() != tail[3].Hash() {
		t.Fatalf("head after restart = #%v, want #9", head.Number())
	}
	checkElection(t, bc, e.db, gap.Header(), want)
	checkPrepare(t, bc, tail[3], want)
	// The snapshot check fails, state is refused by the backend; the recorded election refutes it.
	if _, err := bc.InsertChain(types.Blocks{wrong}); err == nil || errors.Is(err, posv.ErrCheckpointDataUnavailable) || !strings.Contains(err.Error(), "invalid validator list") {
		t.Errorf("checkpoint with [C A]: err = %v, want an invalid validator list", err)
	}
	if _, err := bc.InsertChain(types.Blocks{checkpoint}); err != nil {
		t.Errorf("checkpoint with [C S] rejected: %v", err)
	} else if head := bc.CurrentBlock(); head.Hash() != checkpoint.Hash() {
		t.Errorf("head = #%v, want checkpoint #10", head.Number())
	}
}

// TestElectionGapBlockStateCommitFailure: gap block #5 reads 0x88 cleanly, but
// its transaction's read of 0x99 storage fails, which only the state commit
// reports. The block batch, holding the block, the gap snapshot and the
// election record, is written and the snapshot published before the commit, so
// InsertChain fails with the read error while all three stay on disk and in the
// engine for a block without state. Heads stay at #4. The records match the
// re-execution, which a later import runs because the block has no state: it
// rewrites them with the same bytes, and the next checkpoint gets the election,
// also after a restart. Upstream geth 1.10.7 writes the block batch before the
// commit too; only the gap records are added to it.
func TestElectionGapBlockStateCommitFailure(t *testing.T) {
	e := newElectionTest(t)
	prefix := e.extend(e.genesis, 4)
	// The gap block's transaction stores into a slot of 0x99, unset at genesis,
	// whose read for SSTORE gas is the one failed. The read returns zero, the
	// true value, so execution and post-state root are as built.
	contract := e.contract
	e.contract = electionOther
	gap := e.build(prefix[3], map[common.Address]int64{electionA: 1}, nil)
	e.contract = contract
	tail := e.extend(gap, 4) // #6..#9
	want := []common.Address{e.signer, electionA}
	checkpoint := e.build(tail[3], nil, sortedAddresses(want))

	// Snapshots off, so storage is read from the trie the fault is injected in.
	cacheConfig := *defaultCacheConfig
	cacheConfig.SnapshotLimit = 0
	engine := posv.New(e.config.Posv, e.db)
	engine.SetBackend(electionTestBackend{})
	bc, err := NewBlockChain(e.db, &cacheConfig, e.config, engine, vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bc.Stop) // Stop is idempotent
	insertElectionBlocks(t, bc, prefix...)

	stateCache := bc.stateCache
	bc.stateCache = &faultyStateDatabase{
		Database:  stateCache,
		contract:  crypto.Keccak256Hash(electionOther.Bytes()),
		failSlots: map[common.Hash]bool{candidateCapSlot(electionA): true},
	}
	n, err := bc.InsertChain(append(types.Blocks{gap}, tail...))
	bc.stateCache = stateCache
	if !errors.Is(err, errInjectedRead) || n != 0 {
		t.Fatalf("InsertChain = (%d, %v), want (0, %v)", n, err, errInjectedRead)
	}
	// The election read succeeded; the state commit failed.
	if strings.Contains(err.Error(), "failed to read validators") {
		t.Fatalf("InsertChain error %q comes from the election, want the state commit", err)
	}
	if b, h := bc.CurrentBlock(), bc.CurrentHeader(); b.Hash() != prefix[3].Hash() || h.Hash() != prefix[3].Hash() {
		t.Errorf("heads = block #%v, header #%v, want #4", b.Number(), h.Number)
	}
	if rawdb.ReadCanonicalHash(e.db, 5) != (common.Hash{}) {
		t.Error("#5 canonical")
	}
	if !bc.HasBlock(gap.Hash(), 5) || bc.HasState(gap.Root()) {
		t.Errorf("gap block written = %v, state written = %v, want block without state",
			bc.HasBlock(gap.Hash(), 5), bc.HasState(gap.Root()))
	}
	if rawdb.ReadReceipts(e.db, gap.Hash(), 5, e.config) == nil {
		t.Error("receipts of #5 not written")
	}
	// Both records are on disk, with the election the block's state would give.
	snapKey := append([]byte("posv-"), gap.Hash().Bytes()...)
	electionKey := append([]byte("posv-election-"), gap.Hash().Bytes()...)
	snapBlob, _ := e.db.Get(snapKey)
	electionBlob, _ := e.db.Get(electionKey)
	if vs, err := posv.ReadElection(e.db, gap.Hash()); err != nil || !equalAddresses(vs, want) {
		t.Errorf("election record of #5 = %v (err %v), want %v", vs, err, want)
	}
	if snap, err := posv.New(e.config.Posv, e.db).GetSnapshot(bc, gap.Header()); err != nil {
		t.Errorf("fresh engine GetSnapshot of #5: %v", err)
	} else if _, ok := snap.SignersNext[electionA]; !ok || len(snap.SignersNext) != len(want) {
		t.Errorf("gap snapshot of #5 on disk SignersNext = %v, want %v", snap.SignersNext, want)
	}
	// The engine published the gap snapshot: with it gone from disk, the engine
	// still serves it from memory, while a fresh engine rebuilds #5 from headers
	// and inherits the genesis set.
	if err := e.db.Delete(snapKey); err != nil {
		t.Fatal(err)
	}
	checkElection(t, bc, e.db, gap.Header(), want)
	if snap, err := posv.New(e.config.Posv, e.db).GetSnapshot(bc, gap.Header()); err != nil || len(snap.SignersNext) != 1 {
		t.Errorf("fresh engine GetSnapshot of #5 = %v (err %v), want the genesis set", snap, err)
	}
	if t.Failed() {
		t.FailNow()
	}

	// Overwrite the election record, which nothing but tests reads. The
	// re-import must write both records again.
	if err := e.db.Put(electionKey, []byte("[]")); err != nil {
		t.Fatal(err)
	}
	insertElectionBlocks(t, bc, append(types.Blocks{gap}, tail...)...)
	if !bc.HasState(gap.Root()) {
		t.Error("re-import did not execute #5")
	}
	if blob, _ := e.db.Get(snapKey); !bytes.Equal(blob, snapBlob) {
		t.Error("re-executed gap snapshot differs from the one written before the failed commit")
	}
	if blob, _ := e.db.Get(electionKey); !bytes.Equal(blob, electionBlob) {
		t.Errorf("re-executed election record = %s, want %s", blob, electionBlob)
	}
	checkElection(t, bc, e.db, gap.Header(), want)
	checkPrepare(t, bc, tail[3], want)

	bc.Stop()
	bc = e.newChain(nil)
	defer bc.Stop()
	if head := bc.CurrentBlock(); head.Hash() != tail[3].Hash() {
		t.Fatalf("head after restart = #%v, want #9", head.Number())
	}
	checkElection(t, bc, e.db, gap.Header(), want)
	checkPrepare(t, bc, tail[3], want)
	if _, err := bc.InsertChain(types.Blocks{checkpoint}); err != nil {
		t.Errorf("checkpoint with [S A] rejected: %v", err)
	} else if head := bc.CurrentBlock(); head.Hash() != checkpoint.Hash() {
		t.Errorf("head = #%v, want checkpoint #10", head.Number())
	}
}

// electionForkTest is two forks split before gap block #5 that elect different single
// validators: X elects the signer S, Y elects A, which has no key here.
type electionForkTest struct {
	*electionTest
	common4, x, y []*types.Block // x: #5..#12, y: #5..#9
	yCheckpoint   *types.Block   // Y #10 listing Y's election
	yStale        *types.Block   // Y #10 listing X's election instead
	y11           *types.Block   // Y #11 by S, not elected on Y
}

func newElectionForkTest(t *testing.T) *electionForkTest {
	e := newElectionTest(t)
	e.config.Viction.ValidatorMaxCount = 1
	f := &electionForkTest{electionTest: e, common4: e.extend(e.genesis, 4)}
	x5 := e.build(f.common4[3], nil, nil)
	f.x = append([]*types.Block{x5}, e.extend(x5, 4)...)
	f.x = append(f.x, e.build(f.x[4], nil, []common.Address{e.signer}))
	f.x = append(f.x, e.extend(f.x[5], 2)...)
	y5 := e.build(f.common4[3], map[common.Address]int64{electionA: 500}, nil)
	f.y = append([]*types.Block{y5}, e.extend(y5, 4)...)
	f.yCheckpoint = e.build(f.y[4], nil, []common.Address{electionA})
	f.yStale = e.build(f.y[4], nil, []common.Address{e.signer})
	f.y11 = e.build(f.yCheckpoint, nil, nil)
	return f
}

// Import X up to #12 as the canonical chain. Checkpoints are inserted after the blocks
// before them, as the other tests here do: for a batch holding a canonical checkpoint and
// its predecessors, VerifyHeaders waits on the checkpoint's parent.
func (f *electionForkTest) canonicalX(t *testing.T) *BlockChain {
	bc := f.newChain(nil)
	insertElectionBlocks(t, bc, append(f.common4, f.x[:5]...)...)
	insertElectionBlocks(t, bc, f.x[5])
	insertElectionBlocks(t, bc, f.x[6:]...)
	return bc
}

// TestElectionForkCheckpointVerifiedOnItsOwnPath: a fork's checkpoint imported while the
// other fork is canonical is checked against its own gap block: Y #10 listing Y's election
// is accepted, Y #10 listing the canonical fork's election is refused. The block after
// Y's checkpoint, sealed by S, is refused even though S is the validator of the canonical
// checkpoint #10. The previous lookups by canonical number did the opposite in every case.
// The fork comes block by block: in one batch its checkpoint can be verified before its
// gap block is executed, which is a separate issue.
func TestElectionForkCheckpointVerifiedOnItsOwnPath(t *testing.T) {
	for _, tt := range []struct {
		name  string
		stale bool
	}{{"own election", false}, {"canonical fork's election", true}} {
		t.Run(tt.name, func(t *testing.T) {
			f := newElectionForkTest(t)
			bc := f.canonicalX(t)
			defer bc.Stop()
			checkpoint := f.yCheckpoint
			if tt.stale {
				checkpoint = f.yStale
			}
			_, err := bc.InsertChain(f.y)
			if err == nil {
				_, err = bc.InsertChain(types.Blocks{checkpoint})
			}
			if accepted := bc.HasBlock(checkpoint.Hash(), 10); accepted == tt.stale {
				t.Fatalf("Y checkpoint accepted = %v, want %v (err %v)", accepted, !tt.stale, err)
			}
			if head := bc.CurrentBlock(); head.Hash() != f.x[7].Hash() {
				t.Fatalf("head = #%v %x, want X #12", head.Number(), head.Hash())
			}
			if !tt.stale {
				if _, err := bc.InsertChain(types.Blocks{f.y11}); err == nil {
					t.Error("Y #11 by S accepted: S is not elected on Y")
				}
			}
		})
	}
	t.Run("Y canonical, X imported and then heavier", func(t *testing.T) {
		f := newElectionForkTest(t)
		bc := f.newChain(nil)
		defer bc.Stop()
		insertElectionBlocks(t, bc, append(f.common4, f.y...)...)
		insertElectionBlocks(t, bc, f.yCheckpoint)
		if head := bc.CurrentBlock(); head.Hash() != f.yCheckpoint.Hash() {
			t.Fatalf("head = #%v, want Y #10", head.Number())
		}
		for _, batch := range []types.Blocks{f.x[:5], f.x[5:6], f.x[6:]} {
			if n, err := bc.InsertChain(batch); err != nil {
				t.Fatalf("X block #%v refused: %v", batch[n].Number(), err)
			}
		}
		if head := bc.CurrentBlock(); head.Hash() != f.x[7].Hash() {
			t.Fatalf("head = #%v %x, want X #12", head.Number(), head.Hash())
		}
	})
}
