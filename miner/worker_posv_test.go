// Copyright 2015 The go-ethereum Authors
// (original work)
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
	"crypto/ecdsa"
	"math/big"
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
		// The fee goes to the owner of the block's author, which the import below cannot recover from
		// the unsealed block, so keep the validator contract empty. No gap block is built here.
		delete(alloc, config.Viction.ValidatorContract)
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
			tx, _ := types.SignTx(types.NewTransaction(0, tt.to, big.NewInt(0), 100000, big.NewInt(tt.gasPrice), data), types.NewEIP155Signer(config.ChainID), key)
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
			ValidatorContract:          common.HexToAddress("0x88"),
			ValidatorMaxCount:          150,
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
	alloc := core.GenesisAlloc{
		testBankAddress: {Balance: testBankFunds},
		// Gap blocks elect from the validator contract; keep the genesis set.
		config.Viction.ValidatorContract: {Balance: new(big.Int), Nonce: 1, Storage: candidateStorage(validators)},
	}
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

func (posvTestBackend) PosvGetAttestors(*types.Header, []common.Address, *params.VictionConfig, *state.StateDB) ([]int64, error) {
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
func (posvTestBackend) PosvGetPenalties(*types.Header, []common.Address, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig, consensus.ChainReader, *state.StateDB) ([]common.Address, error) {
	return nil, nil
}
func (posvTestBackend) PosvGetValidators(*types.Header, *params.ChainConfig, *params.VictionConfig, consensus.ChainReader) ([]common.Address, error) {
	return nil, nil
}

// candidateStorage lays out vs as candidates with descending caps in the
// validator contract (0x88) storage.
func candidateStorage(vs []common.Address) map[common.Hash]common.Hash {
	slot := state.StorageLocationFromSlot(3)
	storage := map[common.Hash]common.Hash{slot.Hash(): common.BigToHash(big.NewInt(int64(len(vs))))}
	for i, a := range vs {
		storage[state.StorageLocationOfDynamicArrayElement(slot, uint64(i), 160).Hash()] = a.Hash()
		info := state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(1), a.Hash().Bytes())
		storage[info.Hash()] = a.Hash() // owner
		storage[state.StorageLocationOfStructElement(info, common.Big1).Hash()] = common.BigToHash(big.NewInt(int64(100 - i)))
	}
	return storage
}

func TestExtractSpecialTransactionsForPosv(t *testing.T) {
	signer := types.HomesteadSigner{}
	keyA, _ := crypto.GenerateKey()
	keyB, _ := crypto.GenerateKey()
	addrA := crypto.PubkeyToAddress(keyA.PublicKey)
	addrB := crypto.PubkeyToAddress(keyB.PublicKey)

	special89 := common.HexToAddress("0x0000000000000000000000000000000000000089")
	special90 := common.HexToAddress("0x0000000000000000000000000000000000000090")
	normalTo := common.HexToAddress("0x00000000000000000000000000000000000000aa")

	// Account A: first three should be extracted (up to last special at nonce 2).
	a0, _ := types.SignTx(types.NewTransaction(0, special89, big.NewInt(1), 21000, big.NewInt(10), nil), signer, keyA)
	a1, _ := types.SignTx(types.NewTransaction(1, normalTo, big.NewInt(1), 21000, big.NewInt(9), nil), signer, keyA)
	a2, _ := types.SignTx(types.NewTransaction(2, special90, big.NewInt(1), 21000, big.NewInt(8), nil), signer, keyA)
	a3, _ := types.SignTx(types.NewTransaction(3, normalTo, big.NewInt(1), 21000, big.NewInt(7), nil), signer, keyA)

	// Account B: even with special destination, should not be extracted (not in signers allowlist).
	b0, _ := types.SignTx(types.NewTransaction(0, special89, big.NewInt(1), 21000, big.NewInt(6), nil), signer, keyB)
	b1, _ := types.SignTx(types.NewTransaction(1, normalTo, big.NewInt(1), 21000, big.NewInt(5), nil), signer, keyB)

	groups := map[common.Address]types.Transactions{
		addrA: types.Transactions{a0, a1, a2, a3},
		addrB: types.Transactions{b0, b1},
	}
	signers := map[common.Address]struct{}{
		addrA: {},
	}

	specialTxs := ExtractSpecialTransactionsForPosv(signer, groups, signers)

	if len(specialTxs) != 3 {
		t.Fatalf("expected 3 extracted special-prefix txs, got %d", len(specialTxs))
	}
	if specialTxs[0].Hash() != a0.Hash() || specialTxs[1].Hash() != a1.Hash() || specialTxs[2].Hash() != a2.Hash() {
		t.Fatalf("unexpected extracted special tx order")
	}

	txset := types.NewTransactionsByPriceAndNonce(signer, groups)
	var remain types.Transactions
	for tx := txset.Peek(); tx != nil; tx = txset.Peek() {
		remain = append(remain, tx)
		txset.Shift()
	}
	if len(remain) != 3 {
		t.Fatalf("expected 3 remaining txs, got %d", len(remain))
	}
	for _, tx := range remain {
		if tx.Hash() == a0.Hash() || tx.Hash() == a1.Hash() || tx.Hash() == a2.Hash() {
			t.Fatalf("extracted tx should not remain in normal tx set")
		}
	}
}

func TestExtractSpecialTransactionsForPosvNilSigners(t *testing.T) {
	signer := types.HomesteadSigner{}
	key, _ := crypto.GenerateKey()
	addr := crypto.PubkeyToAddress(key.PublicKey)
	special89 := common.HexToAddress("0x0000000000000000000000000000000000000089")
	normalTo := common.HexToAddress("0x00000000000000000000000000000000000000aa")

	t0, _ := types.SignTx(types.NewTransaction(0, special89, big.NewInt(1), 21000, big.NewInt(2), nil), signer, key)
	t1, _ := types.SignTx(types.NewTransaction(1, normalTo, big.NewInt(1), 21000, big.NewInt(1), nil), signer, key)
	groups := map[common.Address]types.Transactions{
		addr: types.Transactions{t0, t1},
	}

	specialTxs := ExtractSpecialTransactionsForPosv(signer, groups, nil)
	if len(specialTxs) != 0 {
		t.Fatalf("expected no special txs when signers is nil, got %d", len(specialTxs))
	}

	txset := types.NewTransactionsByPriceAndNonce(signer, groups)
	var got types.Transactions
	for tx := txset.Peek(); tx != nil; tx = txset.Peek() {
		got = append(got, tx)
		txset.Shift()
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 txs in normal set, got %d", len(got))
	}
	if got[0].Nonce() != 0 || got[1].Nonce() != 1 {
		t.Fatalf("unexpected nonce order for remaining txs")
	}
}
