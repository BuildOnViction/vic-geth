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
	zgNoIssuer     = common.HexToAddress("0xb3") // reverts, no issuer, the fee goes to the zero address
	zgBurnAll      = common.HexToAddress("0xb4") // uses all its gas, capacity covers the gas limit but not twice the used gas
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
		zgBurnAll:      new(big.Int).Mul(big.NewInt(150000), gasPrice), // 100000 gas limit and used, then 50000 left
	}
	for _, token := range []common.Address{zgRevert, zgSucceed, zgNoMinFee, zgNoBalance, zgLowCapacity, zgNoCapacity, zgUnregistered, zgOneSponsored, zgLowBalance, zgNoIssuer, zgBurnAll} {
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
	statedb.SetCode(zgBurnAll, []byte{0xfe}) // INVALID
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
		}, zgNoIssuer, 90},
		{"failed contract creation", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			tx, _ := types.SignTx(types.NewContractCreation(0, big.NewInt(0), 100000, big.NewInt(0), []byte{0x60, 0x00, 0x60, 0x00, 0xfd}), types.LatestSigner(c), k)
			return []*types.Transaction{tx}
		}, zgRevert, 100},
		{"failed tx to an unregistered contract", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			return []*types.Transaction{makeZeroGasTx(0, zgUnregistered, 0, c, k)}
		}, zgUnregistered, 100},
		{"failed sponsored tx that uses all its gas", func(c *params.ChainConfig, k *ecdsa.PrivateKey) []*types.Transaction {
			return []*types.Transaction{makeZeroGasTx(0, zgBurnAll, 0, c, k)}
		}, zgBurnAll, 90},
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
			if got := importer.VicGetVrc25Balance(zgNoIssuer, common.Address{}); tt.token == zgNoIssuer && got.Int64() != 10 {
				t.Errorf("import: zero address token balance = %v, want 10", got)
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

// Check that from TIPSigning every transaction to the block signing contract is applied without the
// EVM, whatever its data, on import and by the miner: the sender's nonce goes up, no fee or value moves,
// and the receipt succeeds with no gas used and one log from the contract.
func TestApplyTransactionPosvBlockSignAnyData(t *testing.T) {
	tests := []struct {
		name string
		data []byte
	}{
		{"exact sign call", append([]byte{0xe3, 0x41, 0xea, 0xa4}, make([]byte, 64)...)},
		{"empty data", nil},
		{"short data", []byte{0xe3, 0x41}},
		{"other method", append([]byte{0xde, 0xad, 0xbe, 0xef}, make([]byte, 64)...)},
		{"sign call with extra bytes", append(append([]byte{0xe3, 0x41, 0xea, 0xa4}, make([]byte, 64)...), 0x01)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config, base, key := setupZeroGasTestState(t, big.NewInt(0))
			from := crypto.PubkeyToAddress(key.PublicKey)
			sign, _ := types.SignTx(types.NewTransaction(0, blockSignerAddr, big.NewInt(1), 100000, big.NewInt(250000000), tt.data), types.LatestSigner(config), key)
			transfer, _ := types.SignTx(types.NewTransaction(1, common.HexToAddress("0xdd"), big.NewInt(0), 21000, big.NewInt(250000000), nil), types.LatestSigner(config), key)
			txs := []*types.Transaction{sign, transfer}
			miner, importer, mr, ir := applyAsMinerAndImport(t, config, base, txs)

			for name, receipts := range map[string]types.Receipts{"miner": mr, "import": ir} {
				r := receipts[0]
				if r.Status != types.ReceiptStatusSuccessful || r.GasUsed != 0 || r.CumulativeGasUsed != 0 {
					t.Errorf("%s: sign receipt status %d gas %d cumulative %d, want successful 0 0", name, r.Status, r.GasUsed, r.CumulativeGasUsed)
				}
				if len(r.Logs) != 1 || r.Logs[0].Address != blockSignerAddr {
					t.Errorf("%s: sign receipt logs = %v, want one log from %x", name, r.Logs, blockSignerAddr)
				}
				if receipts[1].CumulativeGasUsed != receipts[1].GasUsed {
					t.Errorf("%s: next tx cumulative gas %d, want its own gas %d", name, receipts[1].CumulativeGasUsed, receipts[1].GasUsed)
				}
			}
			for name, statedb := range map[string]*state.StateDB{"miner": miner, "import": importer} {
				if got := statedb.GetNonce(from); got != 2 {
					t.Errorf("%s: sender nonce = %d, want 2", name, got)
				}
				wantBalance := new(big.Int).Sub(base.GetBalance(from), new(big.Int).Mul(new(big.Int).SetUint64(ir[1].GasUsed), big.NewInt(250000000)))
				if got := statedb.GetBalance(from); got.Cmp(wantBalance) != 0 {
					t.Errorf("%s: sender balance = %v, want %v (only the second tx pays)", name, got, wantBalance)
				}
				if got := statedb.GetBalance(blockSignerAddr); got.Sign() != 0 {
					t.Errorf("%s: block signing contract balance = %v, want 0", name, got)
				}
			}
			if rm, ri := miner.IntermediateRoot(true), importer.IntermediateRoot(true); rm != ri {
				t.Errorf("state root: miner %x, import %x", rm, ri)
			}
		})
	}
}

// Check that a transaction to the block signing contract still runs in the EVM before TIPSigning
// and on a chain without the Viction config.
func TestApplyTransactionPosvBlockSignEVM(t *testing.T) {
	config, base, key := setupZeroGasTestState(t, big.NewInt(0))
	beforeTIPSigning := *config
	beforeTIPSigning.TIPSigningBlock = big.NewInt(2)
	nonViction := *config
	nonViction.Viction = nil
	for name, c := range map[string]*params.ChainConfig{"before TIPSigning": &beforeTIPSigning, "non-Viction": &nonViction} {
		t.Run(name, func(t *testing.T) {
			tx, _ := types.SignTx(types.NewTransaction(0, blockSignerAddr, big.NewInt(0), 100000, big.NewInt(0), []byte{0x01}), types.LatestSigner(c), key)
			statedb := base.Copy()
			header := &types.Header{Number: big.NewInt(1), GasLimit: 84000000, Time: 1, Difficulty: big.NewInt(1)}
			used := uint64(0)
			receipt, err := ApplyTransaction(c, nil, &common.Address{}, new(GasPool).AddGas(header.GasLimit), statedb, header, tx, &used, vm.Config{})
			if err != nil {
				t.Fatal(err)
			}
			if receipt.GasUsed == 0 || len(receipt.Logs) != 0 {
				t.Errorf("receipt gas %d logs %d, want EVM gas and no logs", receipt.GasUsed, len(receipt.Logs))
			}
		})
	}
}

// Check that the bypass balance of an early block is set only for a transaction that runs in the EVM, not for one to the block signing contract.
func TestPreApplyTransactionPosvBypassBalanceSkipsBlockSign(t *testing.T) {
	from := common.HexToAddress("0x5248bfb72fd4f234e062d3e9bb76f08643004fcd") // bypass balance 29410 VIC at block 9073579
	block := types.NewBlockWithHeader(&types.Header{Number: big.NewInt(9073579)})
	for to, want := range map[common.Address]int64{blockSignerAddr: 0, common.HexToAddress("0xdd"): 29410} {
		tx := types.NewTransaction(0, to, big.NewInt(0), 21000, big.NewInt(0), nil)
		msg := types.NewMessage(from, &to, 0, big.NewInt(0), 21000, big.NewInt(0), big.NewInt(0), big.NewInt(0), nil, nil, false)
		statedb, _ := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
		if err := NewVictionProcessor(params.VictionChainConfig, nil, nil).PreApplyTransaction(block, tx, msg, statedb); err != nil {
			t.Fatal(err)
		}
		if got := new(big.Int).Div(statedb.GetBalance(from), big.NewInt(1e18)); got.Int64() != want {
			t.Errorf("tx to %x: sender balance = %v VIC, want %d", to, got, want)
		}
	}
}

// Check that the trace and state regeneration sequence (PreApplyTransaction, ApplyMessage, PostApplyTransaction
// on a processor from ForkAtBlock) charges the token fee against the capacity before the transaction.
func TestPostApplyTransactionPosvTraceSequenceUsesCapacityBeforeTx(t *testing.T) {
	config, statedb, key := setupZeroGasTestState(t, big.NewInt(0))
	tx := makeZeroGasTx(0, zgBurnAll, 0, config, key)
	header := &types.Header{Number: big.NewInt(1), GasLimit: 84000000, Time: 1, Difficulty: big.NewInt(1)}
	block := types.NewBlockWithHeader(header).WithBody([]*types.Transaction{tx}, nil)
	msg, err := tx.AsMessage(types.MakeSigner(config, header.Number), nil)
	if err != nil {
		t.Fatal(err)
	}
	vp := NewVictionProcessor(config, nil, nil).ForkAtBlock(statedb, header.Number)

	if err := vp.PreApplyTransaction(block, tx, msg, statedb); err != nil {
		t.Fatal(err)
	}
	blockCtx := vm.BlockContext{CanTransfer: CanTransfer, Transfer: Transfer, BlockNumber: header.Number, Time: new(big.Int), Difficulty: header.Difficulty, GasLimit: header.GasLimit}
	vmenv := vm.NewEVM(blockCtx, NewEVMTxContext(msg), statedb, config, vm.Config{})
	res, err := ApplyMessage(vmenv, msg, new(GasPool).AddGas(tx.Gas()), vp.ZeroGasPool())
	if err != nil {
		t.Fatal(err)
	}
	if err := vp.PostApplyTransaction(tx, msg, statedb, res.UsedGas, res.Failed()); err != nil {
		t.Fatal(err)
	}

	if !res.Failed() {
		t.Fatalf("transaction succeeded, want failed")
	}
	if got := statedb.VicGetVrc25Balance(zgBurnAll, crypto.PubkeyToAddress(key.PublicKey)); got.Int64() != 90 {
		t.Errorf("sender token balance = %v, want 90", got)
	}
}

// Check that the fee goes to the owner the block's validator had before the transaction, even when the
// transaction changes that owner, on import and by the miner. At TIPGasPrice itself the fee still goes to
// the coinbase, the fork is exclusive.
func TestTransitionDbPosvFeeToOwnerBeforeTx(t *testing.T) {
	var (
		validatorContract = common.HexToAddress("0x88")
		coinbase          = common.HexToAddress("0xcc") // as in applyAsMinerAndImport
		oldOwner          = common.HexToAddress("0x01d0")
		newOwner          = common.HexToAddress("0x02d0")
		gasPrice          = big.NewInt(250000000)
	)
	ownerSlot := state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(1), coinbase.Hash().Bytes()).Hash()
	// PUSH20 newOwner PUSH32 ownerSlot SSTORE STOP
	code := append([]byte{0x73}, newOwner.Bytes()...)
	code = append(append(code, 0x7f), ownerSlot.Bytes()...)
	code = append(code, 0x55, 0x00)

	tests := []struct {
		name        string
		tipGasPrice *big.Int
		wantOwner   bool // fee goes to the old owner, else to the coinbase
	}{
		{"after TIPGasPrice", big.NewInt(0), true},
		{"at TIPGasPrice", big.NewInt(1), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config, base, key := setupZeroGasTestState(t, nil)
			config.Viction.ValidatorContract = validatorContract
			config.TIPGasPriceBlock = tt.tipGasPrice
			base.SetCode(validatorContract, code)
			base.SetState(validatorContract, ownerSlot, common.BytesToHash(oldOwner.Bytes()))
			base.Finalise(true)

			tx, _ := types.SignTx(types.NewTransaction(0, validatorContract, big.NewInt(0), 100000, gasPrice, nil), types.LatestSigner(config), key)
			miner, importer, mr, ir := applyAsMinerAndImport(t, config, base, []*types.Transaction{tx})
			if mr[0].Status != types.ReceiptStatusSuccessful || mr[0].GasUsed != ir[0].GasUsed {
				t.Fatalf("miner status %d gas %d, import gas %d", mr[0].Status, mr[0].GasUsed, ir[0].GasUsed)
			}
			fee := new(big.Int).Mul(new(big.Int).SetUint64(ir[0].GasUsed), gasPrice)
			wantOld, wantCoinbase := fee, new(big.Int)
			if !tt.wantOwner {
				wantOld, wantCoinbase = new(big.Int), fee
			}
			for name, statedb := range map[string]*state.StateDB{"miner": miner, "import": importer} {
				if got := statedb.VicGetValidatorOwner(validatorContract, coinbase); got != newOwner {
					t.Errorf("%s: owner after tx = %x, want %x", name, got, newOwner)
				}
				if got := statedb.GetBalance(oldOwner); got.Cmp(wantOld) != 0 {
					t.Errorf("%s: old owner balance = %v, want %v", name, got, wantOld)
				}
				if got := statedb.GetBalance(newOwner); got.Sign() != 0 {
					t.Errorf("%s: new owner balance = %v, want 0", name, got)
				}
				if got := statedb.GetBalance(coinbase); got.Cmp(wantCoinbase) != 0 {
					t.Errorf("%s: coinbase balance = %v, want %v", name, got, wantCoinbase)
				}
			}
			if rm, ri := miner.IntermediateRoot(true), importer.IntermediateRoot(true); rm != ri {
				t.Errorf("state root: miner %x, import %x", rm, ri)
			}
		})
	}
}

// Check that on mainnet block processing rejects a transaction to the lending lock address 0x11 from
// the blacklist fork on.
func TestPreApplyTransactionPosvBlacklistLendingLockAddress(t *testing.T) {
	key, _ := crypto.GenerateKey()
	lock := common.HexToAddress("0x0000000000000000000000000000000000000011")
	tx, _ := types.SignTx(types.NewTransaction(0, lock, big.NewInt(0), 21000, big.NewInt(0), nil), types.HomesteadSigner{}, key)
	msg, _ := tx.AsMessage(types.HomesteadSigner{}, nil)
	statedb, _ := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	for number, want := range map[int64]error{9349099: nil, 9349100: ErrBlacklistedAddress} {
		block := types.NewBlockWithHeader(&types.Header{Number: big.NewInt(number)})
		vp := NewVictionProcessor(params.VictionChainConfig, nil, nil)
		if err := vp.PreApplyTransaction(block, tx, msg, statedb); !errors.Is(err, want) {
			t.Errorf("block %d: err = %v, want %v", number, err, want)
		}
	}
}
