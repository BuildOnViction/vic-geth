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

package tracers

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/internal/ethapi"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
)

var (
	victionBlockSignAddr = common.HexToAddress("0x0000000000000000000000000000000000000089")
	victionTestGasPrice  = big.NewInt(params.GWei)
)

// accountProbe is the state of one account as seen by probeTracer.
type accountProbe struct {
	Exists  bool   `json:"exists"`
	Balance string `json:"balance"`
	Nonce   uint64 `json:"nonce"`
}

// Return a chain config with PoSV and Viction rules, block signing native from genesis and no Berlin or London, as on Viction.
// With prometheus set, the forks up to Prometheus start at genesis too, as the fork order requires.
func newVictionTestConfig(prometheus bool) *params.ChainConfig {
	config := *params.TestChainConfig
	config.BerlinBlock = nil
	config.LondonBlock = nil
	config.Posv = &params.PosvConfig{Period: 2, Epoch: 900, Gap: 450}
	config.Viction = &params.VictionConfig{
		ValidatorBlockSignContract: victionBlockSignAddr,
		VRC25GasPrice:              (*math.Decimal256)(big.NewInt(250000000)),
	}
	config.TIP2019Block = big.NewInt(0)
	config.TIPSigningBlock = big.NewInt(0)
	config.TIPRandomizeBlock = big.NewInt(0)
	config.TIPGasPriceBlock = big.NewInt(0)
	if prometheus {
		config.SaigonBlock = big.NewInt(0)
		config.AtlasBlock = big.NewInt(0)
		config.AtlasRefreshBlock = big.NewInt(0)
		config.PrometheusBlock = big.NewInt(0)
	}
	return &config
}

// Import n generated blocks into a chain built with the given config.
func newVictionTestBackend(t *testing.T, config *params.ChainConfig, gspec *core.Genesis, n int, generator func(i int, b *core.BlockGen)) *testBackend {
	t.Helper()
	backend := &testBackend{
		chainConfig: config,
		engine:      ethash.NewFaker(),
		chaindb:     rawdb.NewMemoryDatabase(),
	}
	gspec.Config = config
	gendb := rawdb.NewMemoryDatabase()
	genesis := gspec.MustCommit(gendb)
	blocks, _ := core.GenerateChain(config, genesis, backend.engine, gendb, n, generator)

	gspec.MustCommit(backend.chaindb)
	cacheConfig := &core.CacheConfig{
		TrieCleanLimit:    256,
		TrieDirtyLimit:    256,
		TrieTimeLimit:     5 * time.Minute,
		TrieDirtyDisabled: true,
	}
	chain, err := core.NewBlockChain(backend.chaindb, cacheConfig, config, backend.engine, vm.Config{}, nil, nil)
	if err != nil {
		t.Fatalf("failed to create tester chain: %v", err)
	}
	if n, err := chain.InsertChain(blocks); err != nil {
		t.Fatalf("block %d: failed to insert into chain: %v", n, err)
	}
	backend.chain = chain
	return backend
}

// Return a signed BlockSign.sign(uint256,bytes32) transaction to 0x89 for the parent of the block being generated.
func newBlockSigningTx(t *testing.T, b *core.BlockGen, signer Account, value *big.Int, gasLimit uint64, gasPrice *big.Int) *types.Transaction {
	t.Helper()
	parent := b.PrevBlock(-1)
	data := common.Hex2Bytes("e341eaa4")
	data = append(data, common.LeftPadBytes(parent.Number().Bytes(), 32)...)
	data = append(data, parent.Hash().Bytes()...)
	tx, err := types.SignTx(types.NewTransaction(b.TxNonce(signer.addr), victionBlockSignAddr, value, gasLimit, gasPrice, data), types.HomesteadSigner{}, signer.key)
	if err != nil {
		t.Fatalf("failed to sign block signing tx: %v", err)
	}
	return tx
}

// Return a signed transaction of 1 wei, which touches neither probed account.
func newTransferTx(t *testing.T, b *core.BlockGen, from Account, to common.Address) *types.Transaction {
	t.Helper()
	tx, err := types.SignTx(types.NewTransaction(b.TxNonce(from.addr), to, common.Big1, params.TxGas, victionTestGasPrice, nil), types.HomesteadSigner{}, from.key)
	if err != nil {
		t.Fatalf("failed to sign transfer tx: %v", err)
	}
	return tx
}

// Return a JS tracer that reports the state of addr once the traced transaction has run.
func probeTracer(addr common.Address) *string {
	code := fmt.Sprintf(`{
		step: function() {},
		fault: function() {},
		result: function(ctx, db) {
			var addr = toAddress(%q);
			return {exists: db.exists(addr), balance: db.getBalance(addr).toString(), nonce: db.getNonce(addr)};
		}
	}`, addr.Hex())
	return &code
}

// Return the state of addr in the imported state of the given block.
func importedProbe(t *testing.T, backend *testBackend, number uint64, addr common.Address) accountProbe {
	t.Helper()
	statedb, err := backend.chain.StateAt(backend.chain.GetBlockByNumber(number).Root())
	if err != nil {
		t.Fatalf("failed to open imported state of block %d: %v", number, err)
	}
	return accountProbe{
		Exists:  statedb.Exist(addr),
		Balance: statedb.GetBalance(addr).String(),
		Nonce:   statedb.GetNonce(addr),
	}
}

// Trace block number with probeTracer(addr) and return the state the tracer saw after the transaction at index.
func tracedProbe(t *testing.T, api *API, number uint64, index int, addr common.Address) accountProbe {
	t.Helper()
	results, err := api.TraceBlockByNumber(context.Background(), rpc.BlockNumber(number), &TraceConfig{Tracer: probeTracer(addr)})
	if err != nil {
		t.Fatalf("failed to trace block %d: %v", number, err)
	}
	if len(results) <= index || results[index] == nil {
		t.Fatalf("block %d: no trace result for transaction %d", number, index)
	}
	if results[index].Error != "" {
		t.Fatalf("block %d: transaction %d trace failed: %s", number, index, results[index].Error)
	}
	raw, ok := results[index].Result.(json.RawMessage)
	if !ok {
		t.Fatalf("block %d: transaction %d trace result has type %T, want json.RawMessage", number, index, results[index].Result)
	}
	var probe accountProbe
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatalf("block %d: failed to decode probe %s: %v", number, raw, err)
	}
	return probe
}

func TestTraceBlockReportsReceiptGasForBlockSigningTx(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		gasLimit uint64
		gasPrice *big.Int
	}{
		{name: "zero gas price", gasLimit: 200000, gasPrice: common.Big0},
		{name: "positive gas price", gasLimit: 200000, gasPrice: victionTestGasPrice},
		{name: "zero gas limit", gasLimit: 0, gasPrice: common.Big0},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			accounts := newAccounts(1)
			genesis := &core.Genesis{Alloc: core.GenesisAlloc{
				accounts[0].addr: {Balance: big.NewInt(params.Ether)},
			}}
			backend := newVictionTestBackend(t, newVictionTestConfig(false), genesis, 1, func(i int, b *core.BlockGen) {
				b.AddTx(newBlockSigningTx(t, b, accounts[0], common.Big0, tt.gasLimit, tt.gasPrice))
			})
			receipts := backend.chain.GetReceiptsByHash(backend.chain.GetBlockByNumber(1).Hash())

			results, err := NewAPI(backend).TraceBlockByNumber(context.Background(), rpc.BlockNumber(1), nil)

			if err != nil {
				t.Fatalf("failed to trace block: %v", err)
			}
			if len(results) != 1 || results[0] == nil || results[0].Error != "" {
				t.Fatalf("want one successful trace result, have %+v", results)
			}
			result, ok := results[0].Result.(*ethapi.ExecutionResult)
			if !ok {
				t.Fatalf("trace result has type %T, want *ethapi.ExecutionResult", results[0].Result)
			}
			if result.Gas != receipts[0].GasUsed {
				t.Errorf("traced gas %d, want receipt gas %d", result.Gas, receipts[0].GasUsed)
			}
		})
	}
}

func TestTraceBlockSeesBlockSignerStateAsImported(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		gasPrice *big.Int
	}{
		{name: "zero gas price", gasPrice: common.Big0},
		{name: "positive gas price", gasPrice: victionTestGasPrice},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			accounts := newAccounts(3)
			genesis := &core.Genesis{Alloc: core.GenesisAlloc{
				accounts[0].addr: {Balance: big.NewInt(params.Ether)},
				accounts[1].addr: {Balance: big.NewInt(params.Ether)},
			}}
			backend := newVictionTestBackend(t, newVictionTestConfig(false), genesis, 1, func(i int, b *core.BlockGen) {
				b.AddTx(newBlockSigningTx(t, b, accounts[0], common.Big0, 200000, tt.gasPrice))
				b.AddTx(newTransferTx(t, b, accounts[1], accounts[2].addr))
			})
			want := importedProbe(t, backend, 1, accounts[0].addr)

			have := tracedProbe(t, NewAPI(backend), 1, 1, accounts[0].addr)

			if have != want {
				t.Errorf("block signer seen by the trace %+v, want imported %+v", have, want)
			}
		})
	}
}

func TestTraceBlockSeesAccountEmptiedByRevertedCallAsImported(t *testing.T) {
	t.Parallel()

	var (
		emptyAddr    = common.HexToAddress("0x000000000000000000000000000000000000e0e0")
		revertorAddr = common.HexToAddress("0x000000000000000000000000000000000000aaaa")
	)
	// Send 1 wei to emptyAddr, then revert the whole call.
	revertorCode := []byte{
		byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.PUSH1), 0,
		byte(vm.PUSH1), 1,
		byte(vm.PUSH20),
	}
	revertorCode = append(revertorCode, emptyAddr.Bytes()...)
	revertorCode = append(revertorCode,
		byte(vm.GAS), byte(vm.CALL),
		byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.REVERT),
	)

	tests := []struct {
		name         string
		prometheus   bool
		wantImported bool
	}{
		{name: "legacy revert before prometheus deletes the account", prometheus: false, wantImported: false},
		{name: "geth revert from prometheus keeps the account", prometheus: true, wantImported: true},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			accounts := newAccounts(3)
			genesis := &core.Genesis{Alloc: core.GenesisAlloc{
				accounts[0].addr: {Balance: big.NewInt(params.Ether)},
				accounts[1].addr: {Balance: big.NewInt(params.Ether)},
				emptyAddr:        {Balance: common.Big0},
				revertorAddr:     {Balance: big.NewInt(params.Ether), Code: revertorCode},
			}}
			backend := newVictionTestBackend(t, newVictionTestConfig(tt.prometheus), genesis, 1, func(i int, b *core.BlockGen) {
				tx, err := types.SignTx(types.NewTransaction(b.TxNonce(accounts[0].addr), revertorAddr, common.Big0, 100000, victionTestGasPrice, nil), types.HomesteadSigner{}, accounts[0].key)
				if err != nil {
					t.Fatalf("failed to sign revertor tx: %v", err)
				}
				b.AddTx(tx)
				b.AddTx(newTransferTx(t, b, accounts[1], accounts[2].addr))
			})
			want := importedProbe(t, backend, 1, emptyAddr)
			if want.Exists != tt.wantImported {
				t.Fatalf("imported account exists %t, want %t: the fixture does not exercise the revert rule", want.Exists, tt.wantImported)
			}

			have := tracedProbe(t, NewAPI(backend), 1, 1, emptyAddr)

			if have != want {
				t.Errorf("account seen by the trace %+v, want imported %+v", have, want)
			}
		})
	}
}

// PrepareBlockReplay prepares the processor the way a full node does.
func (b *testBackend) PrepareBlockReplay(block *types.Block, statedb *state.StateDB) (*core.VictionProcessor, error) {
	return b.chain.VictionProcessor().ForkForBlock(block, statedb)
}

// Import one block holding a block-signing transaction from a funded account, and return the backend and the transaction.
func newBlockSigningTxBackend(t *testing.T) (*testBackend, *types.Transaction) {
	t.Helper()
	accounts := newAccounts(1)
	genesis := &core.Genesis{Alloc: core.GenesisAlloc{
		accounts[0].addr: {Balance: big.NewInt(params.Ether)},
	}}
	var signingTx *types.Transaction
	backend := newVictionTestBackend(t, newVictionTestConfig(false), genesis, 1, func(i int, b *core.BlockGen) {
		signingTx = newBlockSigningTx(t, b, accounts[0], common.Big0, 200000, common.Big0)
		b.AddTx(signingTx)
	})
	return backend, signingTx
}

func TestTraceTransactionReportsReceiptGasForBlockSigningTx(t *testing.T) {
	t.Parallel()

	backend, signingTx := newBlockSigningTxBackend(t)
	receipts := backend.chain.GetReceiptsByHash(backend.chain.GetBlockByNumber(1).Hash())

	result, err := NewAPI(backend).TraceTransaction(context.Background(), signingTx.Hash(), nil)

	if err != nil {
		t.Fatalf("failed to trace transaction: %v", err)
	}
	res, ok := result.(*ethapi.ExecutionResult)
	if !ok {
		t.Fatalf("trace result has type %T, want *ethapi.ExecutionResult", result)
	}
	if res.Gas != receipts[0].GasUsed {
		t.Errorf("traced gas %d, want receipt gas %d", res.Gas, receipts[0].GasUsed)
	}
}

func TestTraceTransactionGivesCallFrameForBlockSigningTx(t *testing.T) {
	t.Parallel()

	backend, signingTx := newBlockSigningTxBackend(t)
	callTracer := "callTracer"

	result, err := NewAPI(backend).TraceTransaction(context.Background(), signingTx.Hash(), &TraceConfig{Tracer: &callTracer})

	if err != nil {
		t.Fatalf("failed to trace transaction: %v", err)
	}
	raw, ok := result.(json.RawMessage)
	if !ok {
		t.Fatalf("trace result has type %T, want json.RawMessage", result)
	}
	var frame struct {
		Type    string         `json:"type"`
		To      common.Address `json:"to"`
		GasUsed hexutil.Uint64 `json:"gasUsed"`
	}
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatalf("failed to decode call frame %s: %v", raw, err)
	}
	if frame.Type != "CALL" || frame.To != victionBlockSignAddr || frame.GasUsed != 0 {
		t.Errorf("call frame %+v, want a CALL to %x that used no gas", frame, victionBlockSignAddr)
	}
}

func TestTraceTransactionGivesPrestateForBlockSigningTx(t *testing.T) {
	t.Parallel()

	accounts := newAccounts(1)
	genesis := &core.Genesis{Alloc: core.GenesisAlloc{
		accounts[0].addr: {Balance: big.NewInt(params.Ether)},
	}}
	var signingTx *types.Transaction
	backend := newVictionTestBackend(t, newVictionTestConfig(false), genesis, 1, func(i int, b *core.BlockGen) {
		signingTx = newBlockSigningTx(t, b, accounts[0], big.NewInt(1000), 200000, victionTestGasPrice)
		b.AddTx(signingTx)
	})
	prestateTracer := "prestateTracer"

	result, err := NewAPI(backend).TraceTransaction(context.Background(), signingTx.Hash(), &TraceConfig{Tracer: &prestateTracer})

	if err != nil {
		t.Fatalf("failed to trace transaction: %v", err)
	}
	raw, ok := result.(json.RawMessage)
	if !ok {
		t.Fatalf("trace result has type %T, want json.RawMessage", result)
	}
	var prestate map[common.Address]struct {
		Balance string `json:"balance"`
		Nonce   uint64 `json:"nonce"`
	}
	if err := json.Unmarshal(raw, &prestate); err != nil {
		t.Fatalf("failed to decode prestate %s: %v", raw, err)
	}
	want := map[common.Address]string{
		accounts[0].addr:     hexutil.EncodeBig(big.NewInt(params.Ether)),
		victionBlockSignAddr: hexutil.EncodeBig(common.Big0),
	}
	for addr, balance := range want {
		if have := prestate[addr].Balance; have != balance {
			t.Errorf("prestate balance of %x is %s, want %s", addr, have, balance)
		}
	}
}

// debug_traceCall simulates a call as eth_call does: a block-signing call runs the BlockSign contract in the EVM.
func TestTraceCallRunsBlockSigningCallInEVM(t *testing.T) {
	t.Parallel()

	accounts := newAccounts(1)
	genesis := &core.Genesis{Alloc: core.GenesisAlloc{
		accounts[0].addr:     {Balance: big.NewInt(params.Ether)},
		victionBlockSignAddr: {Balance: common.Big0, Code: []byte{byte(vm.STOP)}},
	}}
	backend := newVictionTestBackend(t, newVictionTestConfig(false), genesis, 1, func(i int, b *core.BlockGen) {
		b.AddTx(newTransferTx(t, b, accounts[0], common.Address{0x01}))
	})
	parent := backend.chain.GetBlockByNumber(0)
	data := common.Hex2Bytes("e341eaa4")
	data = append(data, common.LeftPadBytes(parent.Number().Bytes(), 32)...)
	data = append(data, parent.Hash().Bytes()...)
	args := ethapi.TransactionArgs{
		From: &accounts[0].addr,
		To:   &victionBlockSignAddr,
		Data: (*hexutil.Bytes)(&data),
	}

	result, err := NewAPI(backend).TraceCall(context.Background(), args, rpc.BlockNumberOrHashWithNumber(rpc.LatestBlockNumber), nil)

	if err != nil {
		t.Fatalf("failed to trace call: %v", err)
	}
	res, ok := result.(*ethapi.ExecutionResult)
	if !ok {
		t.Fatalf("trace result has type %T, want *ethapi.ExecutionResult", result)
	}
	head := backend.chain.CurrentBlock().Number()
	intrinsic, err := core.IntrinsicGas(data, nil, false, backend.chainConfig.IsHomestead(head), backend.chainConfig.IsEIP2028(head))
	if err != nil {
		t.Fatalf("failed to compute intrinsic gas: %v", err)
	}
	if res.Gas != intrinsic || len(res.StructLogs) != 1 {
		t.Errorf("traced gas %d with %d opcodes, want intrinsic gas %d with the contract's 1 opcode", res.Gas, len(res.StructLogs), intrinsic)
	}
}
