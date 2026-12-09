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

package miner

import (
	"bytes"
	"crypto/ecdsa"
	"math/big"
	"sort"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/event"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/params"
)

// Check that a PoSV validator sends exactly one sealing task per parent, empty
// or not, whether it is in turn or replaces an offline in-turn validator.
func TestWorkerPosvSealsOneBlockPerParent(t *testing.T) {
	tests := []struct {
		name      string
		self      int    // validator the worker mines as; block 2 is in turn for validator 1
		parentAge uint64 // seconds since block 1 was sealed
		epoch     uint64 // 2 makes block 2 a checkpoint
		pendingTx bool
		wantTxs   int
	}{
		// Validator 2 is one hop away and waits posvWaitPeriod (10s) after block 1.
		{"out-of-turn on resubmit timer, empty pool", 2, 9, 900, false, 0},
		{"out-of-turn on resubmit timer, pending tx", 2, 9, 900, true, 1},
		{"out-of-turn on new work, pending tx", 2, 12, 900, true, 1},
		{"in turn, empty pool", 1, 1, 900, false, 0},
		{"in turn, pending tx", 1, 1, 900, true, 1},
		// A checkpoint only carries state changes from Prepare and Finalize.
		{"in turn, checkpoint block, pending tx", 1, 1, 2, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, backend, tasks := setupPosvWorker(t, tt.self, tt.parentAge, tt.epoch, nil)
			if tt.pendingTx {
				tx, _ := types.SignTx(types.NewTransaction(0, testUserAddress, big.NewInt(1000), params.TxGas, big.NewInt(params.GWei), nil), types.HomesteadSigner{}, testBankKey)
				if err := backend.txPool.AddLocal(tx); err != nil {
					t.Fatal(err)
				}
			}
			w.start()

			var first *task
			select {
			case first = <-tasks:
			case <-time.After(5 * time.Second):
				t.Fatal("no block built")
			}
			if n := first.block.NumberU64(); n != 2 {
				t.Fatalf("block number = %d, want 2", n)
			}
			if n := len(first.block.Transactions()); n != tt.wantTxs {
				t.Fatalf("first sealing task has %d txs, want %d", n, tt.wantTxs)
			}
			// Resubmit ticks every second; none of them may send a second block.
			select {
			case extra := <-tasks:
				t.Fatalf("second sealing task for block %d with %d txs", extra.block.NumberU64(), len(extra.block.Transactions()))
			case <-time.After(1500 * time.Millisecond):
			}
		})
	}
}

// Check that a block the worker builds with a failed zero-gas transaction passes the
// import checks of another vic-geth node, whether the transaction is local or from a peer.
func TestWorkerPosvZeroGasFailedTxBlockImports(t *testing.T) {
	registry := common.HexToAddress("0x8c0faeb5c6bed2129b8674f262fd45c4e9468bee")
	revertToken, okToken := common.HexToAddress("0xaa"), common.HexToAddress("0xab")
	key, _ := crypto.GenerateKey()
	from := crypto.PubkeyToAddress(key.PublicKey)
	mod := func(config *params.ChainConfig, alloc core.GenesisAlloc) {
		config.SaigonBlock, config.AtlasBlock = big.NewInt(0), big.NewInt(0)
		config.Viction.VRC25RegistryContract = registry
		config.Viction.VRC25GasPrice = (*math.Decimal256)(big.NewInt(250000000))
		registryStorage := map[common.Hash]common.Hash{state.StorageLocationFromSlot(1).Hash(): common.BigToHash(big.NewInt(1))}
		for token, code := range map[common.Address][]byte{revertToken: {0x60, 0x00, 0x60, 0x00, 0xfd}, okToken: {0x00}} { // REVERT, STOP
			registryStorage[state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(2), token.Hash().Bytes()).Hash()] = common.BigToHash(big.NewInt(1e18)) // capacity
			alloc[token] = core.GenesisAccount{Balance: big.NewInt(0), Code: code, Storage: map[common.Hash]common.Hash{
				state.StorageLocationFromSlot(1).Hash(): common.BigToHash(big.NewInt(10)),                        // minFee
				state.StorageLocationFromSlot(2).Hash(): common.BytesToHash(common.HexToAddress("0xbb").Bytes()), // issuer
				state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(0), from.Hash().Bytes()).Hash(): common.BigToHash(big.NewInt(100)), // balance
			}}
		}
		alloc[registry] = core.GenesisAccount{Balance: big.NewInt(1e18), Storage: registryStorage}
		alloc[from] = core.GenesisAccount{Balance: big.NewInt(1e18)}
	}
	data := append(common.Hex2Bytes(state.TransferMethodHex), make([]byte, 64)...)
	data[4+31], data[4+63] = 0x01, 5

	tests := []struct {
		name      string
		to        common.Address
		gasPrice  int64
		local     bool
		wantToken int64 // sender's token balance left, from 100 (minFee 10)
	}{
		{"failed, gas price 0, local", revertToken, 0, true, 90},
		{"failed, gas price 0, from a peer", revertToken, 0, false, 90},
		{"failed, normal gas price, from a peer", revertToken, 250000000, false, 90},
		{"succeeds, gas price 0, local", okToken, 0, true, 100},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, backend, tasks := setupPosvWorker(t, 1, 1, 900, mod)
			config := backend.chain.Config()
			tx, _ := types.SignTx(types.NewTransaction(0, tt.to, big.NewInt(0), 100000, big.NewInt(tt.gasPrice), data), types.LatestSigner(config), key)
			var err error
			if tt.local {
				err = backend.txPool.AddLocal(tx)
			} else {
				err = backend.txPool.AddRemotesSync([]*types.Transaction{tx})[0]
			}
			if err != nil {
				t.Fatalf("pool rejected the tx: %v", err)
			}
			w.start()
			var built *task
			select {
			case built = <-tasks:
			case <-time.After(5 * time.Second):
				t.Fatal("no block built")
			}
			if n := len(built.block.Transactions()); n != 1 {
				t.Fatalf("block has %d txs, want 1", n)
			}
			if got := built.state.VicGetVrc25Balance(tt.to, from); got.Int64() != tt.wantToken {
				t.Errorf("worker: sender token balance = %v, want %d", got, tt.wantToken)
			}

			// What another node runs on import: process the block on the parent state, then validate it.
			chain := backend.chain
			statedb, err := state.New(chain.GetBlockByNumber(1).Root(), chain.StateCache(), nil)
			if err != nil {
				t.Fatal(err)
			}
			receipts, _, usedGas, err := chain.Processor().Process(built.block, statedb, nil, vm.Config{})
			if err != nil {
				t.Fatalf("import: process: %v", err)
			}
			if err := chain.Validator().ValidateState(built.block, statedb, receipts, usedGas); err != nil {
				t.Errorf("import: %v", err)
			}
		})
	}
}

// Set up a PoSV worker on a chain with validators [V0 V1 V2] in genesis and
// block 1 sealed by V0 parentAge seconds ago, so block 2 is in turn for V1. The
// worker mines as validators[self]. Sealing is skipped, every task is sent to
// the returned channel. mod, if set, edits the chain config and genesis alloc.
func setupPosvWorker(t *testing.T, self int, parentAge uint64, epoch uint64, mod func(*params.ChainConfig, core.GenesisAlloc)) (*worker, *testWorkerBackend, chan *task) {
	t.Helper()
	keys := make([]*ecdsa.PrivateKey, 3)
	validators := make([]common.Address, 3)
	for i := range keys {
		keys[i], _ = crypto.GenerateKey()
		validators[i] = crypto.PubkeyToAddress(keys[i].PublicKey)
	}
	gap := uint64(5) // mainnet value, kept below the epoch length
	if epoch <= gap {
		gap = epoch - 1
	}
	config := &params.ChainConfig{
		ChainID: big.NewInt(89), HomesteadBlock: big.NewInt(0), EIP150Block: big.NewInt(0), EIP155Block: big.NewInt(0),
		EIP158Block: big.NewInt(0), ByzantiumBlock: big.NewInt(0), TIP2019Block: big.NewInt(0), TIPSigningBlock: big.NewInt(0),
		TIPRandomizeBlock: big.NewInt(0), TIPGasPriceBlock: big.NewInt(0), ConstantinopleBlock: big.NewInt(0),
		PetersburgBlock: big.NewInt(0), IstanbulBlock: big.NewInt(0),
		Posv: &params.PosvConfig{Period: 2, Epoch: epoch, Gap: gap},
		Viction: &params.VictionConfig{
			ValidatorBlockSignContract: common.HexToAddress("0x89"),
			RandomizerContract:         common.HexToAddress("0x90"),
			ValidatorSignInterval:      15,
		},
	}
	extra := make([]byte, posv.ExtraVanity)
	for _, v := range validators {
		extra = append(extra, v.Bytes()...)
	}
	extra = append(extra, make([]byte, posv.ExtraSeal)...)
	now := uint64(time.Now().Unix())
	alloc := core.GenesisAlloc{testBankAddress: {Balance: testBankFunds}}
	if mod != nil {
		mod(config, alloc)
	}
	gspec := &core.Genesis{Config: config, ExtraData: extra, GasLimit: params.GenesisGasLimit, Difficulty: big.NewInt(1),
		Timestamp: now - parentAge - config.Posv.Period, Alloc: alloc}
	db := rawdb.NewMemoryDatabase()
	genesis := gspec.MustCommit(db)

	engine := posv.New(config.Posv, db)
	engine.SetBackend(posvTestBackend{})
	chain, err := core.NewBlockChain(db, &core.CacheConfig{TrieDirtyDisabled: true}, config, engine, vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(chain.Stop)

	// Block 1 is sealed by V0 and written with the chain's own processor.
	header := &types.Header{ParentHash: genesis.Hash(), Number: big.NewInt(1), GasLimit: genesis.GasLimit(), Time: now - parentAge,
		Difficulty: big.NewInt(int64(len(validators))), UncleHash: types.EmptyUncleHash, TxHash: types.EmptyRootHash,
		ReceiptHash: types.EmptyRootHash, Extra: make([]byte, posv.ExtraVanity+posv.ExtraSeal)}
	statedb, err := state.New(genesis.Root(), chain.StateCache(), nil)
	if err != nil {
		t.Fatal(err)
	}
	receipts, logs, _, err := chain.Processor().Process(types.NewBlockWithHeader(header), statedb, nil, vm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	header.Root = statedb.IntermediateRoot(config.IsEIP158(header.Number))
	sig, err := crypto.Sign(posv.SealHash(header).Bytes(), keys[0])
	if err != nil {
		t.Fatal(err)
	}
	copy(header.Extra[posv.ExtraVanity:], sig)
	if _, err := chain.WriteBlockWithState(types.NewBlockWithHeader(header), receipts, logs, statedb, true); err != nil {
		t.Fatal(err)
	}

	pool := core.NewTxPool(testTxPoolConfig, config, chain)
	t.Cleanup(pool.Stop)
	backend := &testWorkerBackend{db: db, chain: chain, txPool: pool, genesis: gspec}

	engine.Authorize(validators[self], func(_ accounts.Account, _ string, data []byte) ([]byte, error) {
		return crypto.Sign(crypto.Keccak256(data), keys[self])
	})
	w := newWorker(testConfig, config, engine, backend, new(event.TypeMux), nil, false)
	w.setEtherbase(validators[self])
	tasks := make(chan *task, 16)
	w.newTaskHook = func(tk *task) { tasks <- tk }
	w.skipSealHook = func(*task) bool { return true }
	t.Cleanup(w.close)
	return w, backend, tasks
}

// posvTestBackend reports no penalties, attestors, rewards or contract validators.
type posvTestBackend struct{}

func (posvTestBackend) PosvGetAttestors(*types.Header, []common.Address, *params.VictionConfig) ([]int64, error) {
	return nil, nil
}
func (posvTestBackend) PosvGetCreatorAttestorPairs(*types.Header, *types.Header, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig) (map[common.Address]common.Address, uint64, error) {
	return nil, 0, nil
}
func (posvTestBackend) PosvGetEpochRewards(*types.Header, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig, consensus.ChainReader, *state.StateDB, log.Logger) (*posv.EpochReward, error) {
	return nil, nil
}
func (posvTestBackend) PosvDistributeEpochRewards(*types.Header, *posv.EpochReward, *state.StateDB) error {
	return nil
}
func (posvTestBackend) PosvGetPenalties(*types.Header, []common.Address, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig, consensus.ChainReader) ([]common.Address, error) {
	return nil, nil
}
func (posvTestBackend) PosvGetValidators(*types.Header, *params.ChainConfig, *params.VictionConfig, consensus.ChainReader) ([]common.Address, error) {
	return nil, nil
}

// posvPairsTestBackend pairs every creator with the next validator and reports the genesis validators.
type posvPairsTestBackend struct {
	posvTestBackend
	vals []common.Address
}

func (b posvPairsTestBackend) PosvGetCreatorAttestorPairs(*types.Header, *types.Header, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig) (map[common.Address]common.Address, uint64, error) {
	pairs := map[common.Address]common.Address{}
	for i, v := range b.vals {
		pairs[v] = b.vals[(i+1)%len(b.vals)]
	}
	return pairs, 0, nil
}
func (b posvPairsTestBackend) PosvGetValidators(*types.Header, *params.ChainConfig, *params.VictionConfig, consensus.ChainReader) ([]common.Address, error) {
	return b.vals, nil
}

// Check that a sealed and attested block changed in a way that keeps its signers is rejected: changed
// Penalties or NewAttestors (signed by the seal), or a high s seal or attestor signature. A block sealed
// by the engine itself still passes.
func TestPosvVerifyHeaderRejectsMalleatedBlock(t *testing.T) {
	highS := func(sig []byte) []byte {
		out := append([]byte{}, sig...)
		s := new(big.Int).SetBytes(out[32:64])
		new(big.Int).Sub(crypto.S256().Params().N, s).FillBytes(out[32:64])
		out[64] ^= 1
		return out
	}
	e := setupPosvAttestedChain(t)
	orig := e.next(t, true) // block 4, after the first epoch, sealed and attested
	if err := e.engine.VerifyHeader(e.chain, orig.Header(), true); err != nil {
		t.Fatalf("original block rejected: %v", err)
	}
	if _, err := e.chain.InsertChain(types.Blocks{orig}); err != nil {
		t.Fatalf("original block not imported: %v", err)
	}
	for _, tt := range []struct {
		name     string
		edit     func(h *types.Header)
		sealOnly bool // the attestor is checked only with seal=true, a sync (InsertChain, seal=false) skips it
	}{
		{"penalties", func(h *types.Header) { h.Penalties = bytes.Repeat([]byte{0xee}, common.AddressLength) }, false},
		{"new attestors", func(h *types.Header) { h.NewAttestors = []byte("junk") }, false},
		{"high s seal", func(h *types.Header) {
			seal := h.Extra[len(h.Extra)-posv.ExtraSeal:]
			copy(seal, highS(seal))
		}, false},
		{"high s attestor", func(h *types.Header) { h.Attestor = highS(h.Attestor) }, true},
	} {
		h := orig.Header()
		tt.edit(h)
		variant := types.NewBlockWithHeader(h)
		errV := e.engine.VerifyHeader(e.chain, h, true)
		if tt.sealOnly {
			if errV == nil {
				t.Errorf("%s: variant accepted", tt.name)
			}
			continue
		}
		_, errI := e.chain.InsertChain(types.Blocks{variant})
		if errV == nil || errI == nil || e.chain.HasBlock(variant.Hash(), variant.NumberU64()) {
			t.Errorf("%s: variant accepted (verify %v, insert %v)", tt.name, errV, errI)
		}
	}
	// A block sealed by the engine itself passes.
	sealed := e.seal(t, e.prepare(t, e.chain.CurrentBlock(), e.creator(5)))
	if err := e.engine.VerifyHeader(e.chain, sealed.Header(), false); err != nil {
		t.Errorf("block sealed by the engine rejected: %v", err)
	}
}

// Check that the snapshot recovers the right signers with the new seal hash: the creator of block 4 is
// recorded in Recents, also by an engine loading the snapshot from disk with empty caches (as after a
// restart), and cannot seal block 5 right after (recently signed).
func TestPosvSnapshotRecentsAfterRestart(t *testing.T) {
	e := setupPosvAttestedChain(t)
	block4 := e.next(t, true)
	if _, err := e.chain.InsertChain(types.Blocks{block4}); err != nil {
		t.Fatalf("block 4 not imported: %v", err)
	}
	creator := e.creator(4)
	for name, engine := range map[string]*posv.Posv{"same engine": e.engine, "engine loading from disk": posv.New(e.chain.Config().Posv, e.db)} {
		engine.SetBackend(posvPairsTestBackend{vals: e.vals})
		snap, err := engine.GetSnapshot(e.chain, block4.Header())
		if err != nil {
			t.Fatalf("%s: snapshot: %v", name, err)
		}
		if got := snap.Recents[4]; got != creator {
			t.Errorf("%s: Recents[4] = %v, want the creator %v", name, got.Hex(), creator.Hex())
		}
	}
	// The same creator seals block 5 right after block 4.
	h := e.prepare(t, block4, creator).Header()
	sig, _ := crypto.Sign(e.engine.SealHash(h).Bytes(), e.keyOf[creator])
	copy(h.Extra[len(h.Extra)-posv.ExtraSeal:], sig)
	pairs, _, _ := posvPairsTestBackend{vals: e.vals}.PosvGetCreatorAttestorPairs(nil, nil, nil, nil, nil)
	h.Attestor, _ = crypto.Sign(e.engine.SealHash(h).Bytes(), e.keyOf[pairs[creator]])
	if err := e.engine.VerifyHeader(e.chain, h, true); err == nil || err.Error() != "recently signed" {
		t.Errorf("creator of block 4 sealing block 5: err = %v, want recently signed", err)
	}
}

type posvAttestedChain struct {
	chain  *core.BlockChain
	engine *posv.Posv
	db     ethdb.Database
	vals   []common.Address
	keyOf  map[common.Address]*ecdsa.PrivateKey
}

// Set up a chain with epoch 3 and validators [V0 V1 V2], block n created by V(n%3) and attested by the
// next validator, with blocks 1 to 3 written directly (the gap block's election needs a validator contract).
func setupPosvAttestedChain(t *testing.T) *posvAttestedChain {
	t.Helper()
	keys := make([]*ecdsa.PrivateKey, 3)
	for i := range keys {
		keys[i], _ = crypto.GenerateKey()
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := crypto.PubkeyToAddress(keys[i].PublicKey), crypto.PubkeyToAddress(keys[j].PublicKey)
		return bytes.Compare(a[:], b[:]) < 0
	})
	e := &posvAttestedChain{keyOf: map[common.Address]*ecdsa.PrivateKey{}}
	for _, k := range keys {
		a := crypto.PubkeyToAddress(k.PublicKey)
		e.vals = append(e.vals, a)
		e.keyOf[a] = k
	}
	config := &params.ChainConfig{
		ChainID: big.NewInt(89), HomesteadBlock: big.NewInt(0), EIP150Block: big.NewInt(0), EIP155Block: big.NewInt(0),
		EIP158Block: big.NewInt(0), ByzantiumBlock: big.NewInt(0), TIP2019Block: big.NewInt(0), TIPSigningBlock: big.NewInt(0),
		TIPRandomizeBlock: big.NewInt(0), TIPGasPriceBlock: big.NewInt(0), ConstantinopleBlock: big.NewInt(0),
		PetersburgBlock: big.NewInt(0), IstanbulBlock: big.NewInt(0),
		Posv:    &params.PosvConfig{Period: 2, Epoch: 3, Gap: 1},
		Viction: &params.VictionConfig{ValidatorBlockSignContract: common.HexToAddress("0x89"), ValidatorSignInterval: 15},
	}
	extra := make([]byte, posv.ExtraVanity)
	for _, v := range e.vals {
		extra = append(extra, v.Bytes()...)
	}
	extra = append(extra, make([]byte, posv.ExtraSeal)...)
	gspec := &core.Genesis{Config: config, ExtraData: extra, GasLimit: params.GenesisGasLimit, Difficulty: big.NewInt(1),
		Timestamp: uint64(time.Now().Unix()) - 100}
	e.db = rawdb.NewMemoryDatabase()
	gspec.MustCommit(e.db)
	e.engine = posv.New(config.Posv, e.db)
	e.engine.SetBackend(posvPairsTestBackend{vals: e.vals})
	chain, err := core.NewBlockChain(e.db, &core.CacheConfig{TrieDirtyDisabled: true}, config, e.engine, vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(chain.Stop)
	e.chain = chain
	for n := 1; n <= 3; n++ {
		b := e.next(t, false)
		statedb, _ := state.New(chain.GetBlockByHash(b.ParentHash()).Root(), chain.StateCache(), nil)
		receipts, logs, _, err := chain.Processor().Process(b, statedb, nil, vm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		statedb.IntermediateRoot(true)
		if _, err := chain.WriteBlockWithState(b, receipts, logs, statedb, true); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func (e *posvAttestedChain) creator(n int) common.Address { return e.vals[n%3] }

// Next block on the head, signed by its creator and, when attest is set, by the next validator.
func (e *posvAttestedChain) next(t *testing.T, attest bool) *types.Block {
	parent := e.chain.CurrentBlock()
	n := int(parent.NumberU64()) + 1
	h := e.prepare(t, parent, e.creator(n)).Header()
	sig, _ := crypto.Sign(e.engine.SealHash(h).Bytes(), e.keyOf[e.creator(n)])
	copy(h.Extra[len(h.Extra)-posv.ExtraSeal:], sig)
	if attest {
		h.Attestor, _ = crypto.Sign(e.engine.SealHash(h).Bytes(), e.keyOf[e.creator(n+1)])
	}
	return types.NewBlockWithHeader(h)
}

// Block on parent by creator with the real Prepare and its state root, not sealed.
func (e *posvAttestedChain) prepare(t *testing.T, parent *types.Block, creator common.Address) *types.Block {
	e.engine.Authorize(creator, func(_ accounts.Account, _ string, data []byte) ([]byte, error) {
		return crypto.Sign(crypto.Keccak256(data), e.keyOf[creator])
	})
	h := &types.Header{ParentHash: parent.Hash(), Number: new(big.Int).Add(parent.Number(), common.Big1), GasLimit: parent.GasLimit(),
		UncleHash: types.EmptyUncleHash, TxHash: types.EmptyRootHash, ReceiptHash: types.EmptyRootHash}
	if err := e.engine.Prepare(e.chain, h); err != nil {
		t.Fatalf("prepare #%d: %v", h.Number, err)
	}
	h.Time = parent.Time() + 2
	statedb, _ := state.New(parent.Root(), e.chain.StateCache(), nil)
	if _, _, _, err := e.chain.Processor().Process(types.NewBlockWithHeader(h), statedb, nil, vm.Config{}); err != nil {
		t.Fatal(err)
	}
	h.Root = statedb.IntermediateRoot(true)
	return types.NewBlockWithHeader(h)
}

// Seal with the real engine.
func (e *posvAttestedChain) seal(t *testing.T, b *types.Block) *types.Block {
	results := make(chan *types.Block, 1)
	if err := e.engine.Seal(e.chain, b, results, make(chan struct{})); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-results:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("no sealed block")
	}
	return nil
}
