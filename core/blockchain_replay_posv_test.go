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
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/ethash"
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
	replayTradingState = common.HexToAddress("0x92")
	replayRewardee     = common.HexToAddress("0x77")
	replayReward       = big.NewInt(1000)
)

const (
	replayDexBlock   = 7  // holds only a 0x92 transaction, so it keeps #6's state root
	replayEmptyBlock = 12 // holds no transaction, so it keeps #11's state root
	replayCheckpoint = 20 // first checkpoint that pays epoch rewards
)

// replayRewardBackend pays replayReward at a rewarding checkpoint once it has
// read the receipts of every block of the window CalcRewardsForValidators walks.
// It fails, as GetBlockSignData does, on a block whose receipts are missing; the
// engine then pays nothing and the checkpoint's state root no longer matches.
type replayRewardBackend struct{ electionTestBackend }

func (replayRewardBackend) PosvGetEpochRewards(header *types.Header, _ *params.ChainConfig, posvConfig *params.PosvConfig, _ *params.VictionConfig, chain consensus.ChainReader, _ *state.StateDB, _ log.Logger) (*posv.EpochReward, error) {
	bc, ok := chain.(*BlockChain)
	if !ok {
		return nil, errors.New("chain reader is not a *BlockChain")
	}
	number := header.Number.Uint64()
	h := header
	for i := number - 1; i > number-2*posvConfig.Epoch; i-- {
		if h = chain.GetHeader(h.ParentHash, i); h == nil {
			return nil, fmt.Errorf("header %d not found", i)
		}
		block := chain.GetBlock(h.Hash(), i)
		if block == nil {
			return nil, fmt.Errorf("block %d body not found", i)
		}
		if len(block.Transactions()) != len(bc.GetReceiptsByHash(h.Hash())) {
			return nil, fmt.Errorf("block %d (%s) has mismatched number of transactions and receipts", i, h.Hash())
		}
	}
	return &posv.EpochReward{StakeholderRewards: map[common.Address]*big.Int{replayRewardee: replayReward}}, nil
}

func (replayRewardBackend) PosvDistributeEpochRewards(_ *types.Header, reward *posv.EpochReward, statedb *state.StateDB) error {
	if reward == nil {
		return nil
	}
	for a, v := range reward.StakeholderRewards {
		statedb.AddBalance(a, v)
	}
	return nil
}

// replayCountingValidator records the blocks that were executed: ValidateState
// runs only after a block's transactions were applied.
type replayCountingValidator struct {
	Validator
	executed map[uint64]int
}

func (v *replayCountingValidator) ValidateState(block *types.Block, statedb *state.StateDB, receipts types.Receipts, usedGas uint64) error {
	v.executed[block.NumberU64()]++
	return v.Validator.ValidateState(block, statedb, receipts, usedGas)
}

// countExecutions makes bc record the blocks it executes from now on.
func countExecutions(bc *BlockChain) map[uint64]int {
	v := &replayCountingValidator{Validator: bc.validator, executed: make(map[uint64]int)}
	bc.validator = v
	return v.executed
}

// replayFixture is a PoSV chain #1..#20 (epoch 10, gap 5, one validator) in the
// DEX era until Atlas at #11. Every block but the checkpoints writes storage of
// 0x99, except #7, which holds only a 0x92 trading state transaction applied by
// the real Viction processor and therefore keeps #6's state root. Checkpoint #20
// pays an epoch reward that reads the receipts of #1..#19.
type replayFixture struct {
	t        *testing.T
	config   *params.ChainConfig
	gspec    *Genesis
	key      *ecdsa.PrivateKey
	signer   common.Address
	blocks   []*types.Block // blocks[0] is the genesis
	receipts []types.Receipts
}

func newReplayFixture(t *testing.T) *replayFixture {
	t.Helper()
	f := &replayFixture{t: t}
	f.key, _ = crypto.GenerateKey()
	f.signer = crypto.PubkeyToAddress(f.key.PublicKey)
	bankKey, _ := crypto.GenerateKey()
	bank := crypto.PubkeyToAddress(bankKey.PublicKey)
	contract := common.HexToAddress("0x88")
	f.config = &params.ChainConfig{
		ChainID: big.NewInt(89), HomesteadBlock: big.NewInt(0), EIP150Block: big.NewInt(0), EIP155Block: big.NewInt(0),
		EIP158Block: big.NewInt(0), ByzantiumBlock: big.NewInt(0), TIP2019Block: big.NewInt(0), TIPSigningBlock: big.NewInt(0),
		TIPRandomizeBlock: big.NewInt(0), TIPGasPriceBlock: big.NewInt(0), ConstantinopleBlock: big.NewInt(0),
		PetersburgBlock: big.NewInt(0), IstanbulBlock: big.NewInt(0),
		// Native trading from genesis; Atlas ends it at #11, so no block past the
		// first epoch needs the trading engine.
		TIPNativeTradingBlock: big.NewInt(0), SaigonBlock: big.NewInt(0), AtlasBlock: big.NewInt(11),
		Posv: &params.PosvConfig{Period: 2, Epoch: 10, Gap: 5},
		Viction: &params.VictionConfig{
			ValidatorContract: contract, ValidatorMaxCount: 1, TradingStateContract: replayTradingState,
		},
	}
	candidates := []common.Address{f.signer, electionA}
	storage := map[common.Hash]common.Hash{candidateCountSlot(): common.BigToHash(big.NewInt(int64(len(candidates))))}
	for i, a := range candidates {
		storage[candidateSlot(uint64(i))] = a.Hash()
		storage[candidateInfoSlot(a)] = a.Hash()
		storage[candidateCapSlot(a)] = common.BigToHash(big.NewInt(int64(100 - 10*i)))
	}
	extra := append(append(make([]byte, posv.ExtraVanity), f.signer[:]...), make([]byte, posv.ExtraSeal)...)
	f.gspec = &Genesis{
		Config: f.config, ExtraData: extra, GasLimit: params.GenesisGasLimit, Difficulty: big.NewInt(1),
		Timestamp: uint64(time.Now().Unix()) - 1000,
		Alloc: GenesisAlloc{
			bank:          {Balance: big.NewInt(params.Ether)},
			contract:      {Balance: new(big.Int), Nonce: 1, Code: electionContractCode, Storage: storage},
			electionOther: {Balance: new(big.Int), Nonce: 1, Code: electionContractCode},
		},
	}
	builderDB := f.newDB()
	engine := posv.New(f.config.Posv, builderDB)
	engine.SetBackend(replayRewardBackend{})
	builder, err := NewBlockChain(builderDB, nil, f.config, sealerAuthor{engine, f.signer}, vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer builder.Stop()

	f.blocks = []*types.Block{builder.Genesis()}
	f.receipts = []types.Receipts{nil}
	for n := uint64(1); n <= replayCheckpoint; n++ {
		parent := f.blocks[n-1]
		statedb, err := state.New(parent.Root(), builder.StateCache(), nil)
		if err != nil {
			t.Fatal(err)
		}
		signer := types.MakeSigner(f.config, new(big.Int).SetUint64(n))
		var (
			tx         *types.Transaction
			validators []common.Address
		)
		switch {
		case n == replayDexBlock:
			tx = types.NewTransaction(statedb.GetNonce(f.signer), replayTradingState, new(big.Int), 0, new(big.Int), nil)
			tx, err = types.SignTx(tx, signer, f.key)
		case n%f.config.Posv.Epoch == 0:
			validators = []common.Address{f.signer}
		case n == replayEmptyBlock:
		default:
			data := append(common.BigToHash(new(big.Int).SetUint64(n)).Bytes(), common.BigToHash(big.NewInt(1)).Bytes()...)
			tx = types.NewTransaction(statedb.GetNonce(bank), electionOther, new(big.Int), 100000, big.NewInt(1), data)
			tx, err = types.SignTx(tx, signer, bankKey)
		}
		if err != nil {
			t.Fatal(err)
		}
		var txs []*types.Transaction
		if tx != nil {
			txs = append(txs, tx)
		}
		extra := make([]byte, posv.ExtraVanity)
		for _, v := range validators {
			extra = append(extra, v[:]...)
		}
		header := &types.Header{
			ParentHash: parent.Hash(),
			Number:     new(big.Int).SetUint64(n),
			GasLimit:   parent.GasLimit(),
			Time:       parent.Time() + f.config.Posv.Period,
			Difficulty: big.NewInt(1),
			Extra:      append(extra, make([]byte, posv.ExtraSeal)...),
		}
		receipts, _, used, err := builder.Processor().Process(types.NewBlockWithHeader(header).WithBody(txs, nil), statedb, nil, vm.Config{})
		if err != nil {
			t.Fatalf("process #%d: %v", n, err)
		}
		header.GasUsed = used
		header.Root = statedb.IntermediateRoot(true)
		if _, err := statedb.Commit(true); err != nil {
			t.Fatal(err)
		}
		block := types.NewBlock(header, txs, nil, receipts, trie.NewStackTrie(nil))
		sealed := block.Header()
		sig, err := crypto.Sign(posv.SealHash(sealed).Bytes(), f.key)
		if err != nil {
			t.Fatal(err)
		}
		copy(sealed.Extra[len(sealed.Extra)-posv.ExtraSeal:], sig)
		block = block.WithSeal(sealed)
		// The reward of #20 reads the builder's blocks and receipts. Import would
		// need the bare engine, which credits fees of an unsealed block to nobody.
		rawdb.WriteBlock(builderDB, block)
		rawdb.WriteReceipts(builderDB, block.Hash(), n, receipts)
		f.blocks = append(f.blocks, block)
		f.receipts = append(f.receipts, receipts)
	}
	if f.blocks[replayDexBlock].Root() != f.blocks[replayDexBlock-1].Root() {
		t.Fatal("0x92 block changed the state root")
	}
	if f.blocks[replayDexBlock].TxHash() == types.EmptyRootHash {
		t.Fatal("0x92 block holds no transaction")
	}
	statedb, err := builder.StateAt(f.blocks[replayCheckpoint].Root())
	if err != nil {
		t.Fatal(err)
	}
	if got := statedb.GetBalance(replayRewardee); got.Cmp(replayReward) != 0 {
		t.Fatalf("builder checkpoint #%d reward = %v, want %v", replayCheckpoint, got, replayReward)
	}
	return f
}

func (f *replayFixture) newDB() ethdb.Database {
	db := rawdb.NewMemoryDatabase()
	f.gspec.MustCommit(db)
	return db
}

// newChain opens a chain on db with a fresh engine, as a node start does.
func (f *replayFixture) newChain(db ethdb.Database, cacheConfig *CacheConfig) *BlockChain {
	f.t.Helper()
	engine := posv.New(f.config.Posv, db)
	engine.SetBackend(replayRewardBackend{})
	bc, err := NewBlockChain(db, cacheConfig, f.config, engine, vm.Config{}, nil, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return bc
}

// span returns blocks #from..#to.
func (f *replayFixture) span(from, to int) types.Blocks {
	return types.Blocks(f.blocks[from : to+1])
}

// insert imports #from..#to, starting a new batch at each checkpoint.
func (f *replayFixture) insert(bc *BlockChain, from, to int) error {
	epoch := int(f.config.Posv.Epoch)
	for from <= to {
		end := (from/epoch+1)*epoch - 1
		if end > to {
			end = to
		}
		if n, err := bc.InsertChain(f.span(from, end)); err != nil {
			return fmt.Errorf("insert #%d..#%d: block #%d: %w", from, end, from+n, err)
		}
		from = end + 1
	}
	return nil
}

// storeWithoutState writes block #n as insertSideChain does: header, body and
// total difficulty, no receipts and no state of its own. Its state exists as
// soon as its parent's does, as both share one root.
func (f *replayFixture) storeWithoutState(bc *BlockChain, n int) {
	f.t.Helper()
	td := new(big.Int)
	for _, b := range f.blocks[:n+1] {
		td.Add(td, b.Difficulty())
	}
	if err := bc.writeBlockWithoutState(f.blocks[n], td); err != nil {
		f.t.Fatal(err)
	}
	if !bc.HasBlock(f.blocks[n].Hash(), uint64(n)) {
		f.t.Fatalf("#%d: want body stored", n)
	}
	if rawdb.HasReceipts(bc.db, f.blocks[n].Hash(), uint64(n)) {
		f.t.Fatalf("#%d: want no receipts stored", n)
	}
}

// checkSynced checks that bc reached checkpoint #20 with the uninterrupted
// chain's head and the epoch reward, and that #1..#20 hold the receipts the
// uninterrupted run produced.
func (f *replayFixture) checkSynced(bc *BlockChain) {
	f.t.Helper()
	if head := bc.CurrentBlock(); head.Hash() != f.blocks[replayCheckpoint].Hash() {
		f.t.Fatalf("head = #%v %x, want #%d %x", head.Number(), head.Hash(), replayCheckpoint, f.blocks[replayCheckpoint].Hash())
	}
	for n := 1; n <= replayCheckpoint; n++ {
		b := f.blocks[n]
		if !rawdb.HasReceipts(bc.db, b.Hash(), uint64(n)) {
			f.t.Errorf("#%d: receipts missing", n)
			continue
		}
		got := rawdb.ReadReceipts(bc.db, b.Hash(), uint64(n), f.config)
		if have, want := types.DeriveSha(got, trie.NewStackTrie(nil)), types.DeriveSha(f.receipts[n], trie.NewStackTrie(nil)); have != want || have != b.ReceiptHash() {
			f.t.Errorf("#%d: receipt root %x, want %x", n, have, want)
		}
	}
	statedb, err := bc.StateAt(bc.CurrentBlock().Root())
	if err != nil {
		f.t.Fatal(err)
	}
	if got := statedb.GetBalance(replayRewardee); got.Cmp(replayReward) != 0 {
		f.t.Errorf("checkpoint reward = %v, want %v", got, replayReward)
	}
}

// TestPosvReplayRestartAcrossTradingStateBlock reproduces the stuck checkpoint after an unclean stop end to end. A node
// imports #1..#6 and stops uncleanly, so their state is lost but their bodies and
// receipts stay, and the head is repaired back to genesis. #7..#9 then arrive:
// #6 has no state, so insertSideChain stores them without receipts and
// re-imports #1..#9. #7 keeps #6's state root, so once #6 is re-executed #7
// looks known in the middle of that batch. It must still be executed, else the
// reward of checkpoint #20 cannot read #7's receipts and #20 is a bad block.
func TestPosvReplayRestartAcrossTradingStateBlock(t *testing.T) {
	f := newReplayFixture(t)

	ref := f.newChain(f.newDB(), nil)
	defer ref.Stop()
	if err := f.insert(ref, 1, replayCheckpoint); err != nil {
		t.Fatalf("uninterrupted sync: %v", err)
	}
	f.checkSynced(ref)

	db := f.newDB()
	crashed := f.newChain(db, nil)
	if err := f.insert(crashed, 1, replayDexBlock-1); err != nil {
		t.Fatal(err)
	}
	// No Stop: the dirty state of #1..#6 never reaches the database. Stop flushes
	// state into the database, so it runs only after the test.
	crashed.StopInsert()
	t.Cleanup(crashed.Stop)

	bc := f.newChain(db, nil)
	defer bc.Stop()
	if n := bc.CurrentBlock().NumberU64(); n != 0 {
		t.Fatalf("head block after repair = #%d, want #0", n)
	}
	executed := countExecutions(bc)
	if err := f.insert(bc, replayDexBlock, replayCheckpoint); err != nil {
		t.Fatalf("import after restart: %v", err)
	}
	// The side-chain path re-executes #1..#6, whose state the stop lost, and #7.
	for n := 1; n <= replayDexBlock; n++ {
		if executed[uint64(n)] != 1 {
			t.Errorf("#%d executed %d times, want 1", n, executed[uint64(n)])
		}
	}
	f.checkSynced(bc)
}

// TestPosvReplayReceiptlessBlockInBatch: #7 is stored with its body and, through
// #6's root, its state, but without receipts, as the side-chain path leaves it.
// Whether the batch starts at #7's child, at #7 itself (leading known trim) or
// before it (known in the middle), #7 is executed once and the chain passes
// checkpoint #20 with the uninterrupted head.
func TestPosvReplayReceiptlessBlockInBatch(t *testing.T) {
	tests := []struct {
		name     string
		imported int // blocks #1..#imported are executed first
		from     int // then #from..#20 are inserted
	}{
		{"batch starts at the child", replayDexBlock - 1, replayDexBlock + 1},
		{"batch starts at the block", replayDexBlock - 1, replayDexBlock},
		{"block in the middle of the batch", replayDexBlock - 2, replayDexBlock - 1},
	}
	f := newReplayFixture(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f.t = t
			bc := f.newChain(f.newDB(), nil)
			defer bc.Stop()
			if err := f.insert(bc, 1, tt.imported); err != nil {
				t.Fatal(err)
			}
			f.storeWithoutState(bc, replayDexBlock)
			executed := countExecutions(bc)
			if err := f.insert(bc, tt.from, replayCheckpoint); err != nil {
				t.Fatalf("insert #%d..#%d: %v", tt.from, replayCheckpoint, err)
			}
			if executed[replayDexBlock] != 1 {
				t.Errorf("#%d executed %d times, want 1", replayDexBlock, executed[replayDexBlock])
			}
			f.checkSynced(bc)
		})
	}
}

// TestPosvReplayReceiptlessHead: the head itself lost its receipts (a datadir damaged by
// an older binary). The next import replays it on its own parent state, restores the
// receipts and keeps it canonical without a reorg onto itself.
func TestPosvReplayReceiptlessHead(t *testing.T) {
	f := newReplayFixture(t)
	bc := f.newChain(f.newDB(), nil)
	defer bc.Stop()
	if err := f.insert(bc, 1, replayDexBlock); err != nil {
		t.Fatal(err)
	}
	head := bc.CurrentBlock()
	rawdb.DeleteReceipts(bc.db, head.Hash(), head.NumberU64())
	var logged bytes.Buffer
	defer log.Root().SetHandler(log.Root().GetHandler())
	log.Root().SetHandler(log.StreamHandler(&logged, log.LogfmtFormat()))
	sideCh := make(chan ChainSideEvent, 64)
	sub := bc.SubscribeChainSideEvent(sideCh)
	defer sub.Unsubscribe()
	executed := countExecutions(bc)
	if err := f.insert(bc, replayDexBlock+1, replayCheckpoint); err != nil {
		t.Fatalf("insert #%d..#%d: %v", replayDexBlock+1, replayCheckpoint, err)
	}
	if executed[replayDexBlock] != 1 {
		t.Errorf("head #%d executed %d times, want 1", replayDexBlock, executed[replayDexBlock])
	}
	// Upstream breaks the equal-TD tie at random: either a reorg onto itself or a side event.
	if strings.Contains(logged.String(), "Impossible reorg") {
		t.Error("replaying the head reorged it onto itself")
	}
	for len(sideCh) > 0 {
		if ev := <-sideCh; ev.Block.Hash() == head.Hash() {
			t.Error("replaying the head reported it as a side block")
		}
	}
	f.checkSynced(bc)
}

// TestPosvReplayReceiptlessHeadBeforeEmptyBlock: the head #11 lost its receipts and the next
// block, #12, is empty and keeps #11's root. One batch from #12 or its child replays #11 and
// imports every block, whether #12 is new, alone in its batch or already an unexecuted head.
// With such a head above a healthy #11, only #12 is replayed.
func TestPosvReplayReceiptlessHeadBeforeEmptyBlock(t *testing.T) {
	const empty = replayEmptyBlock
	tests := []struct {
		name      string
		healthy   bool // #11 has its receipts
		emptyHead bool // #12 is stored without receipts and is the head
		from, to  int  // the batch
	}{
		{"empty block starts the batch", false, false, empty, replayCheckpoint - 1},
		{"empty block alone", false, false, empty, empty},
		{"empty block is the head", false, true, empty + 1, replayCheckpoint - 1},
		{"batch starts at the empty head", false, true, empty, replayCheckpoint - 1},
		{"empty block is the head on a healthy block", true, true, empty + 1, replayCheckpoint - 1},
	}
	f := newReplayFixture(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f.t = t
			bc := f.newChain(f.newDB(), nil)
			defer bc.Stop()
			if err := f.insert(bc, 1, empty-1); err != nil {
				t.Fatal(err)
			}
			replays := 0
			if !tt.healthy {
				replays = 1
				rawdb.DeleteReceipts(bc.db, f.blocks[empty-1].Hash(), empty-1)
			}
			if tt.emptyHead {
				f.storeWithoutState(bc, empty)
				if err := bc.writeKnownBlock(f.blocks[empty]); err != nil {
					t.Fatal(err)
				}
			}
			executed := countExecutions(bc)
			if n, err := bc.InsertChain(f.span(tt.from, tt.to)); err != nil {
				t.Fatalf("insert #%d..#%d: block #%d: %v", tt.from, tt.to, tt.from+n, err)
			}
			if head := bc.CurrentBlock(); head.Hash() != f.blocks[tt.to].Hash() {
				t.Fatalf("head = #%v, want #%d", head.Number(), tt.to)
			}
			if executed[empty-1] != replays || executed[empty-2] != 0 {
				t.Errorf("#%d executed %d times and its parent %d, want %d and 0", empty-1, executed[empty-1], executed[empty-2], replays)
			}
			if err := f.insert(bc, tt.to+1, replayCheckpoint); err != nil {
				t.Fatal(err)
			}
			f.checkSynced(bc)
		})
	}
}

// TestPosvReplayReceiptlessBranch: #1 lost its receipts and one batch, with the gap block #5,
// continues the head or a branch below it. #1 is replayed and the batch followed, even where
// one of its blocks has the root of the canonical block at its height.
func TestPosvReplayReceiptlessBranch(t *testing.T) {
	stake := func(n int64) map[common.Address]int64 { return map[common.Address]int64{electionC: n} }
	tests := []struct {
		name  string
		main  []map[common.Address]int64 // stakes set by the canonical blocks from #2, nil for an empty block
		fork  int                        // height of the last common block
		first map[common.Address]int64   // stakes set by the batch's first block, the others are empty
	}{
		{"empty blocks on the head", nil, 1, nil},
		{"branch with other roots", []map[common.Address]int64{stake(800), stake(900)}, 1, nil},
		{"both branches empty from #1", []map[common.Address]int64{nil, nil}, 1, nil},
		{"both branches empty from #2", []map[common.Address]int64{nil, nil}, 2, nil},
		{"same transaction on both branches", []map[common.Address]int64{stake(800), nil}, 1, stake(800)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newElectionTest(t)
			main := []*types.Block{e.build(e.genesis, stake(700), nil)}
			for _, stakes := range tt.main {
				main = append(main, e.build(main[len(main)-1], stakes, nil))
			}
			e.config.Posv.Period++ // later blocks, so other hashes
			batch := []*types.Block{e.build(main[tt.fork-1], tt.first, nil)}
			batch = append(batch, e.extend(batch[0], 4)...)
			e.config.Posv.Period--

			bc := e.newChain(nil)
			defer bc.Stop()
			insertElectionBlocks(t, bc, main...)
			for _, b := range main[:tt.fork] {
				rawdb.DeleteReceipts(e.db, b.Hash(), b.NumberU64())
			}
			insertElectionBlocks(t, bc, batch...)
			if head := bc.CurrentBlock(); head.Hash() != batch[4].Hash() {
				t.Errorf("head = #%v %x, want the batch's #%v", head.Number(), head.Hash(), batch[4].Number())
			}
			for _, b := range append(main[:1:1], batch...) {
				if !rawdb.HasReceipts(e.db, b.Hash(), b.NumberU64()) {
					t.Errorf("#%v: receipts missing", b.Number())
				}
			}
		})
	}
}

// TestPosvReplayFalseBlockRefused: with #1 waiting for a replay, a branch starts with a false
// empty block, which has the root of its parent or of the canonical block. Its blocks are
// stored first, so they must also be executed when they arrive again.
func TestPosvReplayFalseBlockRefused(t *testing.T) {
	e := newElectionTest(t)
	first := e.build(e.genesis, map[common.Address]int64{electionC: 700}, nil)
	second := e.build(first, map[common.Address]int64{electionC: 800}, nil)
	reseal := func(header *types.Header) *types.Block {
		sig, err := crypto.Sign(posv.SealHash(header).Bytes(), e.key)
		if err != nil {
			t.Fatal(err)
		}
		copy(header.Extra[len(header.Extra)-posv.ExtraSeal:], sig)
		return types.NewBlockWithHeader(header)
	}
	for name, change := range map[string]func(*types.Header){
		"false gas used":           func(h *types.Header) { h.GasUsed = 4242 },
		"root of canonical block":  func(h *types.Header) { h.Root = second.Root() },
		"root of an earlier block": func(h *types.Header) { h.Root = e.genesis.Root() },
	} {
		t.Run(name, func(t *testing.T) {
			bc := e.newChain(nil)
			defer bc.Stop()
			insertElectionBlocks(t, bc, first, second)
			rawdb.DeleteReceipts(e.db, first.Hash(), 1)
			branch := e.extend(first, 3)
			header := branch[0].Header()
			change(header)
			branch[0] = reseal(header)
			for i := 1; i < len(branch); i++ {
				header := branch[i].Header()
				header.ParentHash, header.Root = branch[i-1].Hash(), branch[0].Root()
				branch[i] = reseal(header)
			}
			for _, batch := range [][]*types.Block{branch, branch, branch[1:], branch[2:]} {
				if _, err := bc.InsertChain(batch); err == nil {
					t.Errorf("batch from #%v accepted", batch[0].Number())
				}
				if head := bc.CurrentBlock(); head.Hash() != second.Hash() {
					t.Fatalf("head = #%v %x, want the canonical #2", head.Number(), head.Hash())
				}
			}
		})
	}
}

// TestPosvReplayMinerNeedsReplayedAncestor: the miner cannot build on an empty head whose
// parent lost its receipts, which would bury that parent. A peer block repairs both.
func TestPosvReplayMinerNeedsReplayedAncestor(t *testing.T) {
	e := newElectionTest(t)
	first := e.build(e.genesis, map[common.Address]int64{electionC: 700}, nil)
	run := e.extend(first, 3)
	bc := e.newChain(nil)
	defer bc.Stop()
	insertElectionBlocks(t, bc, first, run[0])
	rawdb.DeleteReceipts(e.db, first.Hash(), 1)
	rawdb.DeleteReceipts(e.db, run[0].Hash(), 2)
	if err := minerWrite(t, bc, run[1]); !errors.Is(err, ErrUnacceptedBase) {
		t.Fatalf("err = %v, want ErrUnacceptedBase", err)
	}
	insertElectionBlocks(t, bc, run[1])
	if err := minerWrite(t, bc, run[2]); err != nil {
		t.Errorf("miner write after the repair: %v", err)
	}
}

// TestPosvReplayReceiptlessBlocksBelowHead: #11 and the empty #12 lost their receipts below
// the head #15, and the batch starts at #12. The known blocks after them do not end the
// batch, and #11 is replayed only when every block up to the head lost its receipts too.
func TestPosvReplayReceiptlessBlocksBelowHead(t *testing.T) {
	const empty, head = replayEmptyBlock, 15
	f := newReplayFixture(t)
	for _, tt := range []struct {
		name    string
		last    int // the last block without receipts
		replays int // executions of #11
	}{
		{"healthy head", empty, 0},
		{"head without receipts", head, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f.t = t
			bc := f.newChain(f.newDB(), nil)
			defer bc.Stop()
			if err := f.insert(bc, 1, head); err != nil {
				t.Fatal(err)
			}
			for n := empty - 1; n <= tt.last; n++ {
				rawdb.DeleteReceipts(bc.db, f.blocks[n].Hash(), uint64(n))
			}
			executed := countExecutions(bc)
			if err := f.insert(bc, empty, replayCheckpoint-1); err != nil {
				t.Fatal(err)
			}
			if got := bc.CurrentBlock(); got.Hash() != f.blocks[replayCheckpoint-1].Hash() {
				t.Errorf("head = #%v, want #%d", got.Number(), replayCheckpoint-1)
			}
			if executed[empty-1] != tt.replays {
				t.Errorf("#%d executed %d times, want %d", empty-1, executed[empty-1], tt.replays)
			}
		})
	}
}

// TestPosvReplayHeadOtherChainsKeepUpstream: re-executing the head of a non-PoSV chain
// keeps upstream's equal-TD tie-break, which writes a preserved head as a side block.
func TestPosvReplayHeadOtherChainsKeepUpstream(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	genesis := (&Genesis{Config: params.TestChainConfig}).MustCommit(db)
	blocks, _ := GenerateChain(params.TestChainConfig, genesis, ethash.NewFaker(), db, 2, nil)
	preserveAll := func(*types.Block) bool { return true }
	bc, err := NewBlockChain(db, nil, params.TestChainConfig, ethash.NewFaker(), vm.Config{}, preserveAll, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer bc.Stop()
	if _, err := bc.InsertChain(blocks); err != nil {
		t.Fatal(err)
	}
	head := bc.CurrentBlock()
	statedb, err := bc.StateAt(blocks[0].Root())
	if err != nil {
		t.Fatal(err)
	}
	receipts, logs, _, err := bc.Processor().Process(head, statedb, nil, vm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	status, err := bc.WriteBlockWithState(head, receipts, logs, statedb, false)
	if err != nil {
		t.Fatal(err)
	}
	if status != SideStatTy {
		t.Errorf("re-executed preserved head written with status %v, want side (%v)", status, SideStatTy)
	}
	if bc.CurrentBlock().Hash() != head.Hash() {
		t.Errorf("head moved to %x, want %x", bc.CurrentBlock().Hash(), head.Hash())
	}
}

// TestPosvReplayEmptyStoredBlock: #12 holds no transaction and keeps #11's root. Stored
// without receipts, it is executed when it arrives, not skipped as known on that root.
func TestPosvReplayEmptyStoredBlock(t *testing.T) {
	f := newReplayFixture(t)
	const empty = replayEmptyBlock
	if f.blocks[empty].Root() != f.blocks[empty-1].Root() || len(f.blocks[empty].Transactions()) != 0 {
		t.Fatalf("#%d is not an empty block on its parent's root", empty)
	}
	bc := f.newChain(f.newDB(), nil)
	defer bc.Stop()
	if err := f.insert(bc, 1, empty-2); err != nil {
		t.Fatal(err)
	}
	f.storeWithoutState(bc, empty)
	executed := countExecutions(bc)
	if err := f.insert(bc, empty-1, replayCheckpoint); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if executed[empty] != 1 {
		t.Errorf("empty stored #%d executed %d times, want 1", empty, executed[empty])
	}
	if executed[empty-1] != 1 || executed[empty+1] != 1 {
		t.Errorf("neighbours executed %d and %d times, want 1 and 1", executed[empty-1], executed[empty+1])
	}
	f.checkSynced(bc)
}

// TestPosvReplayKnownBlockWithReceiptsSkipped: #7 already imported with its
// receipts is skipped as known when it arrives again, and only its child runs.
func TestPosvReplayKnownBlockWithReceiptsSkipped(t *testing.T) {
	f := newReplayFixture(t)
	bc := f.newChain(f.newDB(), nil)
	defer bc.Stop()
	if err := f.insert(bc, 1, replayDexBlock); err != nil {
		t.Fatal(err)
	}
	executed := countExecutions(bc)
	if err := f.insert(bc, replayDexBlock, replayCheckpoint); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if executed[replayDexBlock] != 0 {
		t.Errorf("#%d executed %d times, want 0", replayDexBlock, executed[replayDexBlock])
	}
	if executed[replayDexBlock+1] != 1 {
		t.Errorf("#%d executed %d times, want 1", replayDexBlock+1, executed[replayDexBlock+1])
	}
	f.checkSynced(bc)
}

// TestPosvReplayPrunedParentSideChain: with #1..#7 imported with receipts and the
// state lost in an unclean stop, the next batch hits a stateless parent and the
// side-chain path re-executes exactly the stateless blocks; #7, whose root #6's
// re-execution restores and whose receipts are stored, is skipped as known.
func TestPosvReplayPrunedParentSideChain(t *testing.T) {
	f := newReplayFixture(t)
	db := f.newDB()
	crashed := f.newChain(db, nil)
	if err := f.insert(crashed, 1, replayDexBlock); err != nil {
		t.Fatal(err)
	}
	crashed.StopInsert()
	t.Cleanup(crashed.Stop)

	bc := f.newChain(db, nil)
	defer bc.Stop()
	if n := bc.CurrentBlock().NumberU64(); n != 0 {
		t.Fatalf("head block after repair = #%d, want #0", n)
	}
	executed := countExecutions(bc)
	if err := f.insert(bc, replayDexBlock+1, replayCheckpoint); err != nil {
		t.Fatalf("insert: %v", err)
	}
	for n := 1; n <= replayCheckpoint; n++ {
		want := 1
		if n == replayDexBlock {
			want = 0
		}
		if executed[uint64(n)] != want {
			t.Errorf("#%d executed %d times, want %d", n, executed[uint64(n)], want)
		}
	}
	f.checkSynced(bc)
}

// TestPosvReplayFastSyncPivotNotReplayed: blocks #1..#7 arrive by fast sync with
// their receipts and #7 becomes the pivot. Importing from the pivot on executes
// neither the pivot nor anything below it.
func TestPosvReplayFastSyncPivotNotReplayed(t *testing.T) {
	f := newReplayFixture(t)
	const pivot = replayDexBlock

	// An archive chain holds the pivot's state to hand over, as state sync would.
	archiveDB := f.newDB()
	archive := f.newChain(archiveDB, &CacheConfig{TrieDirtyDisabled: true, TrieCleanLimit: 256, TrieTimeLimit: 5 * time.Minute})
	if err := f.insert(archive, 1, pivot); err != nil {
		t.Fatal(err)
	}
	archive.Stop()

	db := f.newDB()
	bc := f.newChain(db, nil)
	defer bc.Stop()
	headers := make([]*types.Header, 0, pivot)
	for _, b := range f.span(1, pivot) {
		headers = append(headers, b.Header())
	}
	if _, err := bc.InsertHeaderChain(headers, 1); err != nil {
		t.Fatalf("insert headers: %v", err)
	}
	if _, err := bc.InsertReceiptChain(f.span(1, pivot), f.receipts[1:pivot+1], 0); err != nil {
		t.Fatalf("insert receipts: %v", err)
	}
	it := archiveDB.NewIterator(nil, nil)
	for it.Next() {
		if len(it.Key()) == common.HashLength { // hash-keyed trie node
			if err := db.Put(it.Key(), it.Value()); err != nil {
				t.Fatal(err)
			}
		}
	}
	it.Release()
	if err := bc.FastSyncCommitHead(f.blocks[pivot].Hash()); err != nil {
		t.Fatalf("commit pivot: %v", err)
	}

	executed := countExecutions(bc)
	if err := f.insert(bc, pivot, replayCheckpoint); err != nil {
		t.Fatalf("insert from pivot: %v", err)
	}
	for n := 1; n <= pivot; n++ {
		if executed[uint64(n)] != 0 {
			t.Errorf("fast-synced #%d executed %d times, want 0", n, executed[uint64(n)])
		}
	}
	if executed[pivot+1] != 1 {
		t.Errorf("#%d executed %d times, want 1", pivot+1, executed[pivot+1])
	}
	f.checkSynced(bc)
}

// TestPosvReplayKnownBlocksNotReported: re-importing #7..#15 after #7 lost its receipts
// replays #7 and skips #8..#15 as known. They kept their receipts, so the upstream error
// for a known block skipped without receipts must not be logged.
func TestPosvReplayKnownBlocksNotReported(t *testing.T) {
	f := newReplayFixture(t)
	bc := f.newChain(f.newDB(), nil)
	defer bc.Stop()
	if err := f.insert(bc, 1, 15); err != nil {
		t.Fatal(err)
	}
	rawdb.DeleteReceipts(bc.db, f.blocks[replayDexBlock].Hash(), replayDexBlock)
	var logged bytes.Buffer
	defer log.Root().SetHandler(log.Root().GetHandler())
	log.Root().SetHandler(log.StreamHandler(&logged, log.LogfmtFormat()))
	executed := countExecutions(bc)
	if n, err := bc.InsertChain(f.span(replayDexBlock, 15)); err != nil {
		t.Fatalf("re-import #%d..#15: block #%d: %v", replayDexBlock, replayDexBlock+n, err)
	}
	reported := strings.Count(logged.String(), "skip known block execution without receipt")
	known := strings.Count(logged.String(), `msg="Inserted known block"`)
	if known != 15-replayDexBlock {
		t.Fatalf("fixture: %d blocks skipped as known, want #%d..#15", known, replayDexBlock+1)
	}
	if executed[replayDexBlock] != 1 || !rawdb.HasReceipts(bc.db, f.blocks[replayDexBlock].Hash(), replayDexBlock) {
		t.Errorf("#%d executed %d times, receipts restored %v", replayDexBlock, executed[replayDexBlock], rawdb.HasReceipts(bc.db, f.blocks[replayDexBlock].Hash(), replayDexBlock))
	}
	if reported != 0 {
		t.Errorf("%d known blocks with receipts reported as skipped without receipts", reported)
	}
	if bc.CurrentBlock().Hash() != f.blocks[15].Hash() {
		t.Errorf("head #%v, want #15", bc.CurrentBlock().Number())
	}
}

// TestPosvReplayKnownBlockNoFalseReceiptError: the side-chain replay of
// TestPosvReplayPrunedParentSideChain meets #7, which holds a transaction, as a known
// block in the middle of its batch. Its receipts are stored, so the upstream
// "Please file an issue" error for a known block without receipts must not be logged.
func TestPosvReplayKnownBlockNoFalseReceiptError(t *testing.T) {
	f := newReplayFixture(t)
	db := f.newDB()
	crashed := f.newChain(db, nil)
	if err := f.insert(crashed, 1, replayDexBlock); err != nil {
		t.Fatal(err)
	}
	crashed.StopInsert()
	t.Cleanup(crashed.Stop)

	bc := f.newChain(db, nil)
	defer bc.Stop()
	var logged bytes.Buffer
	defer log.Root().SetHandler(log.Root().GetHandler())
	log.Root().SetHandler(log.StreamHandler(&logged, log.LogfmtFormat()))
	executed := countExecutions(bc)
	if err := f.insert(bc, replayDexBlock+1, replayCheckpoint); err != nil {
		t.Fatalf("insert: %v", err)
	}
	known := false
	for _, line := range strings.Split(logged.String(), "\n") {
		known = known || strings.Contains(line, `msg="Inserted known block"`) && strings.Contains(line, fmt.Sprintf(" number=%d ", replayDexBlock))
	}
	if executed[replayDexBlock] != 0 || !known || len(f.blocks[replayDexBlock].Transactions()) == 0 {
		t.Fatalf("fixture: #%d with transactions not skipped as known in the batch", replayDexBlock)
	}
	if strings.Contains(logged.String(), "Please file an issue") {
		t.Errorf("false missing-receipt error logged for #%d, whose receipts are stored", replayDexBlock)
	}
	f.checkSynced(bc)
}

// TestPosvKnownWithReceiptsOtherChains: on a non-PoSV chain a known block keeps upstream's
// missing-receipt report, even when its receipts are stored.
func TestPosvKnownWithReceiptsOtherChains(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	genesis := (&Genesis{Config: params.TestChainConfig}).MustCommit(db)
	blocks, _ := GenerateChain(params.TestChainConfig, genesis, ethash.NewFaker(), db, 1, nil)
	bc, err := NewBlockChain(db, nil, params.TestChainConfig, ethash.NewFaker(), vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer bc.Stop()
	if _, err := bc.InsertChain(blocks); err != nil {
		t.Fatal(err)
	}
	if !rawdb.HasReceipts(bc.db, blocks[0].Hash(), 1) {
		t.Fatal("fixture: receipts of #1 not stored")
	}
	if bc.posvKnownWithReceipts(blocks[0]) {
		t.Error("non-PoSV chain: known block treated as PoSV, upstream's missing-receipt report would be silenced")
	}
}
