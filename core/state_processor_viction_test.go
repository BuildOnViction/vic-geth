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
	"github.com/ethereum/go-ethereum/params"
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
