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
			w, backend, tasks := setupPosvWorker(t, tt.self, tt.parentAge, tt.epoch)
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

// Set up a PoSV worker on a chain with validators [V0 V1 V2] in genesis and
// block 1 sealed by V0 parentAge seconds ago, so block 2 is in turn for V1. The
// worker mines as validators[self]. Sealing is skipped, every task is sent to
// the returned channel.
func setupPosvWorker(t *testing.T, self int, parentAge uint64, epoch uint64) (*worker, *testWorkerBackend, chan *task) {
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
	gspec := &core.Genesis{Config: config, ExtraData: extra, GasLimit: params.GenesisGasLimit, Difficulty: big.NewInt(1),
		Timestamp: now - parentAge - config.Posv.Period, Alloc: core.GenesisAlloc{
			testBankAddress: {Balance: testBankFunds},
			// Gap blocks elect from the validator contract; keep the genesis set.
			config.Viction.ValidatorContract: {Balance: new(big.Int), Nonce: 1, Storage: candidateStorage(validators)},
		}}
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
