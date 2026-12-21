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
	"crypto/ecdsa"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/legacy/trading/tradingstate"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/trie"
)

var (
	zgRegistry = common.HexToAddress("0x8c0faeb5c6bed2129b8674f262fd45c4e9468bee")
	zgIssuer   = common.HexToAddress("0xbb")

	zgRevert       = common.HexToAddress("0xaa") // reverts, minFee 10, sender holds 100
	zgSucceed      = common.HexToAddress("0xab") // succeeds
	zgNoMinFee     = common.HexToAddress("0xac") // reverts, minFee 0
	zgNoBalance    = common.HexToAddress("0xad") // reverts, sender holds none
	zgLowCapacity  = common.HexToAddress("0xae") // reverts, capacity below the gas limit cost but above the used gas cost
	zgNoCapacity   = common.HexToAddress("0xaf") // reverts, capacity below the used gas cost
	zgUnregistered = common.HexToAddress("0xb0") // reverts, no capacity in the registry
	zgOneSponsored = common.HexToAddress("0xb1") // reverts, capacity covers the gas limit of one tx only
	zgLowBalance   = common.HexToAddress("0xb2") // reverts, sender holds 5, below minFee
	zgNoIssuer     = common.HexToAddress("0xb3") // reverts, no issuer to receive the fee
)

// posvNopFinalizeEngine skips block rewards, so Process leaves only the transactions' state changes.
type posvNopFinalizeEngine struct{ consensus.Engine }

func (posvNopFinalizeEngine) Finalize(consensus.ChainHeaderReader, *types.Header, *state.StateDB, []*types.Transaction, []*types.Header) {
}

// Set up a PoSV chain config with Atlas at atlas, and a state holding the VRC25 registry and the zg* tokens.
func setupZeroGasTestState(t *testing.T, atlas *big.Int) (*params.ChainConfig, *state.StateDB, *ecdsa.PrivateKey) {
	t.Helper()
	config := *testPosvConfig
	vc := *testPosvConfig.Viction
	vc.VRC25RegistryContract = zgRegistry
	config.Viction = &vc
	config.AtlasBlock = atlas

	key, _ := crypto.GenerateKey()
	from := crypto.PubkeyToAddress(key.PublicKey)
	statedb, _ := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	statedb.SetState(zgRegistry, state.StorageLocationFromSlot(1).Hash(), common.BigToHash(big.NewInt(1)))
	statedb.SetBalance(zgRegistry, big.NewInt(1e18)) // the registry pays the sponsored gas
	statedb.SetBalance(from, big.NewInt(1e18))

	gasPrice := (*big.Int)(vc.VRC25GasPrice)
	capacities := map[common.Address]*big.Int{
		zgRevert: big.NewInt(1e18), zgSucceed: big.NewInt(1e18), zgNoMinFee: big.NewInt(1e18), zgNoBalance: big.NewInt(1e18),
		zgLowBalance: big.NewInt(1e18), zgNoIssuer: big.NewInt(1e18),
		zgLowCapacity:  new(big.Int).Mul(big.NewInt(50000), gasPrice), // below 100000 gas, above about 21400 used
		zgNoCapacity:   big.NewInt(1),
		zgOneSponsored: new(big.Int).Mul(big.NewInt(120000), gasPrice), // 100000 gas limit, then about 98600 left
	}
	for _, token := range []common.Address{zgRevert, zgSucceed, zgNoMinFee, zgNoBalance, zgLowCapacity, zgNoCapacity, zgUnregistered, zgOneSponsored, zgLowBalance, zgNoIssuer} {
		statedb.SetCode(token, []byte{0x60, 0x00, 0x60, 0x00, 0xfd}) // PUSH1 0 PUSH1 0 REVERT
		if c := capacities[token]; c != nil {
			statedb.VicSetZeroGasCapacity(zgRegistry, token, c)
		}
		if token != zgNoMinFee {
			statedb.SetState(token, state.StorageLocationFromSlot(1).Hash(), common.BigToHash(big.NewInt(10))) // minFee
		}
		if token != zgNoIssuer {
			statedb.SetState(token, state.StorageLocationFromSlot(2).Hash(), common.BytesToHash(zgIssuer.Bytes())) // issuer
		}
		switch token {
		case zgNoBalance:
		case zgLowBalance:
			statedb.VicSetVrc25Balance(token, from, big.NewInt(5))
		default:
			statedb.VicSetVrc25Balance(token, from, big.NewInt(100))
		}
	}
	statedb.SetCode(zgSucceed, []byte{0x00}) // STOP
	statedb.Finalise(true)
	return &config, statedb, key
}

// Make a VRC25 transfer(0x01, 5) call to token.
func makeZeroGasTx(nonce uint64, token common.Address, gasPrice int64, config *params.ChainConfig, key *ecdsa.PrivateKey) *types.Transaction {
	data := append(common.Hex2Bytes(state.TransferMethodHex), make([]byte, 64)...)
	data[4+31], data[4+63] = 0x01, 5
	tx, _ := types.SignTx(types.NewTransaction(nonce, token, big.NewInt(0), 100000, big.NewInt(gasPrice), data), types.LatestSigner(config), key)
	return tx
}

// Apply txs at block 1 from the same state as the miner does (ApplyTransaction per tx) and as import does (Process).
func applyAsMinerAndImport(t *testing.T, config *params.ChainConfig, base *state.StateDB, txs []*types.Transaction) (miner, importer *state.StateDB, minerReceipts, importReceipts types.Receipts) {
	t.Helper()
	db := rawdb.NewMemoryDatabase()
	(&Genesis{Config: params.TestChainConfig}).MustCommit(db)
	bc, err := NewBlockChain(db, nil, params.TestChainConfig, ethash.NewFaker(), vm.Config{}, nil, nil) // EVM context only
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bc.Stop)
	coinbase := common.HexToAddress("0xcc")
	header := &types.Header{Number: big.NewInt(1), GasLimit: 84000000, Coinbase: coinbase, Time: 1, Difficulty: big.NewInt(1)}

	// As in worker.makeCurrent and worker.commitTransactions.
	miner = base.Copy()
	miner.SetLegacyRevert(config.IsViction() && !config.IsPrometheus(header.Number))
	gp, used := new(GasPool).AddGas(header.GasLimit), uint64(0)
	for i, tx := range txs {
		miner.Prepare(tx.Hash(), i)
		receipt, err := ApplyTransaction(config, bc, &coinbase, gp, miner, header, tx, &used, vm.Config{})
		if err != nil {
			t.Fatalf("miner: tx %d: %v", i, err)
		}
		minerReceipts = append(minerReceipts, receipt)
	}

	importer = base.Copy()
	block := types.NewBlockWithHeader(header).WithBody(txs, nil)
	importReceipts, _, _, err = NewStateProcessor(config, bc, posvNopFinalizeEngine{ethash.NewFaker()}).Process(block, importer, nil, vm.Config{})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	return miner, importer, minerReceipts, importReceipts
}

// Check that a transaction applied by the miner leaves the same state as on import, so another
// node accepts the block, and that a failed zero-gas transaction pays its fee in the token.
func TestApplyTransactionPosvMatchesImport(t *testing.T) {
	tests := []struct {
		name      string
		txs       func(*params.ChainConfig, *ecdsa.PrivateKey) []*types.Transaction
		token     common.Address
		wantToken int64 // sender's token balance left, from 100 (minFee 10)
	}{
		{"failed zero-gas tx, gas price 0", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			return []*types.Transaction{makeZeroGasTx(0, zgRevert, 0, c, k)}
		}, zgRevert, 90},
		{"failed zero-gas tx, normal gas price", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			return []*types.Transaction{makeZeroGasTx(0, zgRevert, 250000000, c, k)}
		}, zgRevert, 90},
		{"two failed zero-gas txs in one block", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			return []*types.Transaction{makeZeroGasTx(0, zgRevert, 0, c, k), makeZeroGasTx(1, zgRevert, 0, c, k)}
		}, zgRevert, 80},
		{"successful zero-gas tx", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			return []*types.Transaction{makeZeroGasTx(0, zgSucceed, 0, c, k)}
		}, zgSucceed, 100},
		{"failed tx, token minFee 0", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			return []*types.Transaction{makeZeroGasTx(0, zgNoMinFee, 0, c, k)}
		}, zgNoMinFee, 100},
		{"failed tx, sender holds no token", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			return []*types.Transaction{makeZeroGasTx(0, zgNoBalance, 0, c, k)}
		}, zgNoBalance, 0},
		// Not sponsored, the capacity does not cover the gas limit, but import still charges the token fee.
		{"failed tx, capacity below the gas limit cost", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			return []*types.Transaction{makeZeroGasTx(0, zgLowCapacity, 0, c, k)}
		}, zgLowCapacity, 90},
		{"failed tx, capacity below the used gas cost", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			return []*types.Transaction{makeZeroGasTx(0, zgNoCapacity, 0, c, k)}
		}, zgNoCapacity, 100},
		// The first tx is sponsored and lowers the capacity, the second one reads it and is not sponsored.
		{"capacity runs out within the block", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			return []*types.Transaction{makeZeroGasTx(0, zgOneSponsored, 0, c, k), makeZeroGasTx(1, zgOneSponsored, 0, c, k)}
		}, zgOneSponsored, 80},
		{"failed tx, sender holds less than minFee", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			return []*types.Transaction{makeZeroGasTx(0, zgLowBalance, 0, c, k)}
		}, zgLowBalance, 0},
		{"failed tx, token has no issuer", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			return []*types.Transaction{makeZeroGasTx(0, zgNoIssuer, 0, c, k)}
		}, zgNoIssuer, 100},
		{"failed contract creation", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			tx, _ := types.SignTx(types.NewContractCreation(0, big.NewInt(0), 100000, big.NewInt(0), []byte{0x60, 0x00, 0x60, 0x00, 0xfd}), types.LatestSigner(c), k)
			return []*types.Transaction{tx}
		}, zgRevert, 100},
		{"failed tx to an unregistered contract", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			return []*types.Transaction{makeZeroGasTx(0, zgUnregistered, 0, c, k)}
		}, zgUnregistered, 100},
		{"block-sign tx, then a failed zero-gas tx", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			return []*types.Transaction{makeBlockSignerTx(0, 0, common.Hash{}, k), makeZeroGasTx(1, zgRevert, 0, c, k)}
		}, zgRevert, 90},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config, base, key := setupZeroGasTestState(t, big.NewInt(0))
			from := crypto.PubkeyToAddress(key.PublicKey)
			miner, importer, mr, ir := applyAsMinerAndImport(t, config, base, tt.txs(config, key))

			for i := range mr {
				if mr[i].Status != ir[i].Status || mr[i].GasUsed != ir[i].GasUsed {
					t.Errorf("tx %d: miner status %d gas %d, import status %d gas %d", i, mr[i].Status, mr[i].GasUsed, ir[i].Status, ir[i].GasUsed)
				}
			}
			if got := miner.VicGetVrc25Balance(tt.token, from); got.Int64() != tt.wantToken {
				t.Errorf("miner: sender token balance = %v, want %d", got, tt.wantToken)
			}
			if got := importer.VicGetVrc25Balance(tt.token, from); got.Int64() != tt.wantToken {
				t.Errorf("import: sender token balance = %v, want %d", got, tt.wantToken)
			}
			if rm, ri := miner.IntermediateRoot(true), importer.IntermediateRoot(true); rm != ri {
				t.Errorf("state root: miner %x, import %x", rm, ri)
			}
		})
	}
}

// Check that before Atlas ApplyTransaction keeps its previous behavior and charges no token fee:
// the per-block ZeroGas capacity pool of that era is not kept by ApplyTransaction.
func TestApplyTransactionPosvBeforeAtlasNoTokenFee(t *testing.T) {
	config, base, key := setupZeroGasTestState(t, big.NewInt(10))
	miner, _, mr, _ := applyAsMinerAndImport(t, config, base, []*types.Transaction{makeZeroGasTx(0, zgRevert, 0, config, key)})
	if mr[0].Status != types.ReceiptStatusFailed {
		t.Fatalf("receipt status = %d, want failed", mr[0].Status)
	}
	if got := miner.VicGetVrc25Balance(zgRevert, crypto.PubkeyToAddress(key.PublicKey)); got.Int64() != 100 {
		t.Errorf("sender token balance = %v, want 100", got)
	}
}

// Check that a chain without PoSV and Viction configs charges no token fee, even with Atlas set.
func TestApplyTransactionNonPosvNoTokenFee(t *testing.T) {
	_, base, key := setupZeroGasTestState(t, big.NewInt(0))
	config := *params.TestChainConfig
	config.AtlasBlock = big.NewInt(0)
	tx := makeZeroGasTx(0, zgRevert, params.GWei, &config, key)

	statedb := base.Copy()
	header := &types.Header{Number: big.NewInt(1), GasLimit: 84000000, Time: 1, Difficulty: big.NewInt(1), BaseFee: big.NewInt(params.InitialBaseFee)}
	used := uint64(0)
	receipt, err := ApplyTransaction(&config, nil, &common.Address{}, new(GasPool).AddGas(header.GasLimit), statedb, header, tx, &used, vm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Status != types.ReceiptStatusFailed {
		t.Fatalf("receipt status = %d, want failed", receipt.Status)
	}
	if got := statedb.VicGetVrc25Balance(zgRevert, crypto.PubkeyToAddress(key.PublicKey)); got.Int64() != 100 {
		t.Errorf("sender token balance = %v, want 100", got)
	}
}

var (
	replayBlockSignAddr = common.HexToAddress("0x0000000000000000000000000000000000000089")
	replayEmptyAddr     = common.HexToAddress("0x000000000000000000000000000000000000e0e0")
)

// forkForReplay is one way a node prepares a Viction processor to replay a block.
type forkForReplay struct {
	name string
	fork func(p *VictionProcessor, block *types.Block, statedb *state.StateDB) (*VictionProcessor, error)
}

var replayForks = []forkForReplay{
	{
		name: "full node",
		fork: func(p *VictionProcessor, block *types.Block, statedb *state.StateDB) (*VictionProcessor, error) {
			return p.ForkForBlock(block, statedb)
		},
	},
	{
		name: "light node",
		fork: func(p *VictionProcessor, block *types.Block, statedb *state.StateDB) (*VictionProcessor, error) {
			return p.ForkForLightBlock(block, statedb)
		},
	},
}

// Return a PoSV chain config with block signing native from tipSigning and the geth revert rule from prometheus.
func newReplayTestConfig(tipSigning, prometheus *big.Int) *params.ChainConfig {
	config := *params.TestChainConfig
	config.Posv = &params.PosvConfig{Period: 2, Epoch: 900, Gap: 450}
	config.Viction = &params.VictionConfig{ValidatorBlockSignContract: replayBlockSignAddr}
	config.TIPSigningBlock = tipSigning
	config.PrometheusBlock = prometheus
	return &config
}

// Return a parent state holding an existing empty account and, if withContract, the block-signing contract code.
func newReplayTestState(t *testing.T, withContract bool) *state.StateDB {
	t.Helper()
	db := state.NewDatabase(rawdb.NewMemoryDatabase())
	seed, err := state.New(common.Hash{}, db, nil)
	if err != nil {
		t.Fatalf("failed to create seed state: %v", err)
	}
	if withContract {
		seed.SetCode(replayBlockSignAddr, []byte{0x00})
	}
	seed.CreateAccount(replayEmptyAddr)
	root, err := seed.Commit(false)
	if err != nil {
		t.Fatalf("failed to commit seed state: %v", err)
	}
	statedb, err := state.New(root, db, nil)
	if err != nil {
		t.Fatalf("failed to open seed state: %v", err)
	}
	return statedb
}

func TestForkForReplayRemovesBlockSignContractAtTIPSigning(t *testing.T) {
	tests := []struct {
		name         string
		number       int64
		wantContract bool
	}{
		{name: "block before TIPSigning keeps the contract", number: 1, wantContract: true},
		{name: "TIPSigning block removes the contract", number: 2, wantContract: false},
	}
	for _, rf := range replayForks {
		for _, tt := range tests {
			t.Run(rf.name+"/"+tt.name, func(t *testing.T) {
				p := NewVictionProcessor(newReplayTestConfig(big.NewInt(2), nil), nil, nil)
				statedb := newReplayTestState(t, true)
				block := types.NewBlockWithHeader(&types.Header{Number: big.NewInt(tt.number)})
				want := newReplayTestState(t, tt.wantContract).IntermediateRoot(true)

				_, err := rf.fork(p, block, statedb)

				if err != nil {
					t.Fatalf("failed to prepare block %d: %v", tt.number, err)
				}
				if have := statedb.IntermediateRoot(true); have != want {
					t.Errorf("prepared state root %x, want the root of the state with contract=%t %x", have, tt.wantContract, want)
				}
			})
		}
	}
}

func TestForkForReplayUsesLegacyRevertBeforePrometheus(t *testing.T) {
	tests := []struct {
		name       string
		prometheus *big.Int
		wantExists bool
	}{
		{name: "legacy revert before Prometheus deletes the emptied account", prometheus: big.NewInt(2), wantExists: false},
		{name: "geth revert from Prometheus keeps the emptied account", prometheus: big.NewInt(1), wantExists: true},
	}
	for _, rf := range replayForks {
		for _, tt := range tests {
			t.Run(rf.name+"/"+tt.name, func(t *testing.T) {
				p := NewVictionProcessor(newReplayTestConfig(nil, tt.prometheus), nil, nil)
				statedb := newReplayTestState(t, false)
				block := types.NewBlockWithHeader(&types.Header{Number: big.NewInt(1)})

				if _, err := rf.fork(p, block, statedb); err != nil {
					t.Fatalf("failed to prepare block 1: %v", err)
				}
				snapshot := statedb.Snapshot()
				statedb.AddBalance(replayEmptyAddr, big.NewInt(1))
				statedb.RevertToSnapshot(snapshot)
				statedb.Finalise(true)

				if exists := statedb.Exist(replayEmptyAddr); exists != tt.wantExists {
					t.Errorf("emptied account exists %t, want %t", exists, tt.wantExists)
				}
			})
		}
	}
}

// Return a BlockSign.sign(uint256,bytes32) message to 0x89 from `from`.
func newBlockSigningMessage(from common.Address, nonce uint64, checkNonce bool) types.Message {
	data := append(common.Hex2Bytes("e341eaa4"), make([]byte, 64)...)
	gasPrice := big.NewInt(params.GWei)
	return types.NewMessage(from, &replayBlockSignAddr, nonce, big.NewInt(1000), 200000, gasPrice, gasPrice, gasPrice, data, nil, checkNonce)
}

// Return an EVM for block number on a state where `from` holds 1 ether at stateNonce, with block signing native from block 2.
func newReplayTestEVM(t *testing.T, number int64, from common.Address, stateNonce uint64) *vm.EVM {
	t.Helper()
	config := newReplayTestConfig(big.NewInt(2), nil)
	config.BerlinBlock = nil
	config.LondonBlock = nil
	statedb := newReplayTestState(t, false)
	statedb.SetBalance(from, big.NewInt(params.Ether))
	statedb.SetNonce(from, stateNonce)
	blockCtx := vm.BlockContext{
		CanTransfer: CanTransfer,
		Transfer:    Transfer,
		BlockNumber: big.NewInt(number),
		GasLimit:    10000000,
		Difficulty:  common.Big0,
	}
	return vm.NewEVM(blockCtx, vm.TxContext{}, statedb, config, vm.Config{})
}

func TestApplyReplayMessageAppliesBlockSigningNatively(t *testing.T) {
	from := common.HexToAddress("0x000000000000000000000000000000000000f00d")
	tests := []struct {
		name       string
		stateNonce uint64
		msgNonce   uint64
		checkNonce bool
		wantErr    error
		wantNonce  uint64
	}{
		{name: "matching nonce bumps it", stateNonce: 3, msgNonce: 3, checkNonce: true, wantNonce: 4},
		{name: "nonce too high is rejected", stateNonce: 3, msgNonce: 4, checkNonce: true, wantErr: ErrNonceTooHigh, wantNonce: 3},
		{name: "nonce too low is rejected", stateNonce: 3, msgNonce: 2, checkNonce: true, wantErr: ErrNonceTooLow, wantNonce: 3},
		{name: "unchecked nonce bumps the state nonce", stateNonce: 3, msgNonce: 0, checkNonce: false, wantNonce: 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			evm := newReplayTestEVM(t, 2, from, tt.stateNonce)

			result, err := ApplyReplayMessage(evm, newBlockSigningMessage(from, tt.msgNonce, tt.checkNonce), new(GasPool).AddGas(10000000), nil)

			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error %v, want %v", err, tt.wantErr)
			}
			if err == nil && result.UsedGas != 0 {
				t.Errorf("used gas %d, want 0", result.UsedGas)
			}
			if nonce := evm.StateDB.GetNonce(from); nonce != tt.wantNonce {
				t.Errorf("sender nonce %d, want %d", nonce, tt.wantNonce)
			}
			if balance := evm.StateDB.GetBalance(from); balance.Cmp(big.NewInt(params.Ether)) != 0 {
				t.Errorf("sender balance %v, want %v: no fee or value may move", balance, big.NewInt(params.Ether))
			}
		})
	}
}

func TestApplyReplayMessageUsesEVMBeforeTIPSigning(t *testing.T) {
	from := common.HexToAddress("0x000000000000000000000000000000000000f00d")
	evm := newReplayTestEVM(t, 1, from, 0)

	result, err := ApplyReplayMessage(evm, newBlockSigningMessage(from, 0, true), new(GasPool).AddGas(10000000), nil)

	if err != nil {
		t.Fatalf("failed to apply message: %v", err)
	}
	if result.UsedGas == 0 {
		t.Errorf("used no gas, want the EVM's intrinsic gas")
	}
	if balance := evm.StateDB.GetBalance(from); balance.Cmp(big.NewInt(params.Ether)) >= 0 {
		t.Errorf("sender balance %v, want less than %v after paying fee and value", balance, big.NewInt(params.Ether))
	}
}

// Of the native trading and lending work import does before a block's first transaction, only the lending liquidation
// changes the parent state, so a full node replaying a block opens that native state only for a liquidation block.
// A processor without a chain, which can't open the native state, shows that the other blocks don't open it.
func TestForkForBlockOpensNativeExchangeStateOnlyForLiquidation(t *testing.T) {
	tests := []struct {
		name   string
		number int64
	}{
		{name: "block without liquidation is replayed without native state", number: 905},
		{name: "epoch start block is replayed without native state", number: 1800},
		{name: "first block after native trading is replayed without native state", number: 901},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := newReplayTestConfig(nil, nil)
			config.TIPNativeTradingBlock = big.NewInt(1)
			config.Viction.LendingLiquidateTradeBlock = 10
			p := NewVictionProcessor(config, nil, nil)
			block := types.NewBlockWithHeader(&types.Header{Number: big.NewInt(tt.number)})

			statedb := newReplayTestState(t, false)
			fp, err := p.ForkForBlock(block, statedb)
			if err != nil {
				t.Fatalf("failed to prepare block %d: %v", tt.number, err)
			}
			if fp == nil {
				t.Fatalf("prepared block %d without a processor", tt.number)
			}

			lightState := newReplayTestState(t, false)
			if _, err := p.ForkForLightBlock(block, lightState); err != nil {
				t.Fatalf("failed to prepare block %d as a light node: %v", tt.number, err)
			}
			if got, want := statedb.IntermediateRoot(false), lightState.IntermediateRoot(false); got != want {
				t.Errorf("prepared state root %x, want %x as a light node prepares it", got, want)
			}
		})
	}
}

// unopenableTradingEngine is a trading engine whose native state fails to open with err.
type unopenableTradingEngine struct {
	TradingEngine
	err error
}

func (e unopenableTradingEngine) GetTradingState(*types.Block, common.Address) (*tradingstate.TradingStateDB, error) {
	return nil, e.err
}

// Return a PoSV chain config whose block 910 is a lending liquidation block, and a full node's processor for it, on
// a chain holding the parent of the returned block 910, with a trading engine whose state fails to open with err.
func newLiquidationReplayTest(t *testing.T, tradingErr error) (*params.ChainConfig, *VictionProcessor, *types.Block) {
	t.Helper()
	config := newReplayTestConfig(nil, nil)
	config.TIPNativeTradingBlock = big.NewInt(1)
	config.Viction.LendingLiquidateTradeBlock = 10

	db := rawdb.NewMemoryDatabase()
	(&Genesis{Config: params.TestChainConfig}).MustCommit(db)
	bc, err := NewBlockChain(db, nil, params.TestChainConfig, ethash.NewFaker(), vm.Config{}, nil, nil) // block lookup only
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bc.Stop)
	parent := types.NewBlockWithHeader(&types.Header{Number: big.NewInt(909)})
	rawdb.WriteBlock(db, parent)
	block := types.NewBlockWithHeader(&types.Header{Number: big.NewInt(910), ParentHash: parent.Hash()})

	p := NewVictionProcessor(config, bc, ethash.NewFaker())
	p.SetTradingEngine(unopenableTradingEngine{err: tradingErr})
	p.SetLendingEngine(struct{ LendingEngine }{})
	return config, p, block
}

// A full node that can't read the native state of a liquidation block from its database (e.g. its tries were pruned)
// replays the block as a light node does, without the liquidation, instead of refusing to replay it.
func TestForkForBlockReplaysLiquidationBlockWithoutMissingNativeState(t *testing.T) {
	missing := &trie.MissingNodeError{NodeHash: common.HexToHash("0x01")}
	_, p, block := newLiquidationReplayTest(t, missing)

	statedb := newReplayTestState(t, false)
	fp, err := p.ForkForBlock(block, statedb)
	if err != nil {
		t.Fatalf("failed to prepare liquidation block with missing native state: %v", err)
	}
	if fp == nil {
		t.Fatal("prepared liquidation block without a processor")
	}
	if fp.IsLendingInitialized() {
		t.Error("prepared liquidation block holds native state it could not open")
	}

	lightState := newReplayTestState(t, false)
	if _, err := p.ForkForLightBlock(block, lightState); err != nil {
		t.Fatalf("failed to prepare liquidation block as a light node: %v", err)
	}
	if got, want := statedb.IntermediateRoot(false), lightState.IntermediateRoot(false); got != want {
		t.Errorf("prepared state root %x, want %x as a light node prepares it", got, want)
	}
}

// A full node replays a liquidation block without its liquidation only when the native state is missing from its
// database: any other failure to open it (misconfigured node, missing block, engine error) fails the replay instead
// of tracing the block differently from how it was imported.
func TestForkForBlockFailsLiquidationBlockWhenNativeStateFailsToOpen(t *testing.T) {
	engineErr := errors.New("trading engine failure")
	tests := []struct {
		name  string
		setup func(t *testing.T) (*VictionProcessor, *types.Block)
	}{
		{
			name: "no chain",
			setup: func(t *testing.T) (*VictionProcessor, *types.Block) {
				config, _, block := newLiquidationReplayTest(t, nil)
				return NewVictionProcessor(config, nil, nil), block
			},
		},
		{
			name: "no trading engine",
			setup: func(t *testing.T) (*VictionProcessor, *types.Block) {
				_, p, block := newLiquidationReplayTest(t, nil)
				p.SetTradingEngine(nil)
				return p, block
			},
		},
		{
			name: "no lending engine",
			setup: func(t *testing.T) (*VictionProcessor, *types.Block) {
				_, p, block := newLiquidationReplayTest(t, nil)
				p.SetLendingEngine(nil)
				return p, block
			},
		},
		{
			name: "missing parent block",
			setup: func(t *testing.T) (*VictionProcessor, *types.Block) {
				_, p, _ := newLiquidationReplayTest(t, nil)
				return p, types.NewBlockWithHeader(&types.Header{Number: big.NewInt(910), ParentHash: common.HexToHash("0xdead")})
			},
		},
		{
			name: "trading engine error",
			setup: func(t *testing.T) (*VictionProcessor, *types.Block) {
				_, p, block := newLiquidationReplayTest(t, engineErr)
				return p, block
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, block := tt.setup(t)
			fp, err := p.ForkForBlock(block, newReplayTestState(t, false))
			if err == nil {
				t.Fatal("prepared liquidation block without its liquidation, want an error")
			}
			if fp != nil {
				t.Errorf("returned a processor with error %v", err)
			}
		})
	}
}
