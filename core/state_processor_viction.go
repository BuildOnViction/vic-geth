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

package core

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/misc"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/legacy/lending/lendingstate"
	"github.com/ethereum/go-ethereum/legacy/trading/tradingstate"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/trie"
)

// Markers for Viction native system transactions handled without the EVM.
// NativeTxNone means the transaction is a regular EVM transaction.
const (
	NativeTxNone             = ""
	NativeTxTrading          = "trading"          // 0x91
	NativeTxTradingState     = "tradingState"     // 0x92
	NativeTxLending          = "lending"          // 0x93
	NativeTxLendingFinalized = "lendingFinalized" // 0x94
)

// VictionProcessor handles Viction-specific block and transaction logic.
type VictionProcessor struct {
	config        *params.ChainConfig // Chain configuration
	chain         *BlockChain         // Canonical block chain, nil for tx-only consumers
	engine        consensus.Engine    // Consensus engine; nil fails blocks once native trading is active
	lendingEngine LendingEngine       // Native lending engine
	tradingEngine TradingEngine       // Native trading engine

	blockNumber                *big.Int         // Current processing block number.
	zeroGasCapacities          types.BalanceMap // Remaining ZeroGas capacities.
	updatedZeroGasCapacities   types.BalanceMap // Updated ZeroGas capacities to be flushed to database.
	totalUsedZeroGasCapacities *big.Int         // Sum of capacities used during block processing.

	lendingStateDB       *lendingstate.LendingStateDB
	lendingCommittedRoot common.Hash

	tradingStateDB       *tradingstate.TradingStateDB
	tradingCommittedRoot common.Hash
}

// Return new Processor instance for new block production.
func NewVictionProcessor(config *params.ChainConfig, chain *BlockChain, engine consensus.Engine) *VictionProcessor {
	return &VictionProcessor{
		config: config,
		chain:  chain,
		engine: engine,
	}
}

// Return a deep copy of Processor.
func (p *VictionProcessor) Copy() *VictionProcessor {
	if p == nil {
		return nil
	}
	cp := &VictionProcessor{
		config:        p.config,
		chain:         p.chain,
		engine:        p.engine,
		lendingEngine: p.lendingEngine,
		tradingEngine: p.tradingEngine,
	}
	if p.blockNumber != nil {
		cp.blockNumber = new(big.Int).Set(p.blockNumber)
	}
	cp.zeroGasCapacities = p.zeroGasCapacities.Copy()
	cp.updatedZeroGasCapacities = p.updatedZeroGasCapacities.Copy()
	if p.totalUsedZeroGasCapacities != nil {
		cp.totalUsedZeroGasCapacities = new(big.Int).Set(p.totalUsedZeroGasCapacities)
	}
	if p.lendingStateDB != nil {
		cp.lendingStateDB = p.lendingStateDB.Copy()
	}
	cp.lendingCommittedRoot = p.lendingCommittedRoot
	if p.tradingStateDB != nil {
		cp.tradingStateDB = p.tradingStateDB.Copy()
	}
	cp.tradingCommittedRoot = p.tradingCommittedRoot
	return cp
}

// Return a Processor sharing the configuration and engines of p, with no block state.
func (p *VictionProcessor) fork() *VictionProcessor {
	if p == nil {
		return nil
	}
	return &VictionProcessor{
		config:        p.config,
		chain:         p.chain,
		engine:        p.engine,
		lendingEngine: p.lendingEngine,
		tradingEngine: p.tradingEngine,
	}
}

// Return a deep copy of Processor with transaction related state recalculated for the given block.
func (p *VictionProcessor) ForkAtBlock(statedb *state.StateDB, blockNum *big.Int) *VictionProcessor {
	fp := p.fork()
	if fp == nil {
		return nil
	}
	fp.blockNumber = new(big.Int).Set(blockNum)
	fp.snapshotCapacities(statedb, blockNum)
	return fp
}

// Return a copy of Processor that has prepared statedb, the parent state of block, as import does before the
// block's first transaction, so the block's transactions can be replayed outside import (e.g. for tracing).
// Of the native trading and lending work import does there, only the lending liquidation changes statedb: the native
// state, which a node may not be able to open (e.g. its tries were pruned), is opened only for a liquidation block.
// If its tries are missing from the node's database, the block is prepared as ForkForLightBlock prepares it, without
// the lending liquidation; any other failure to open it is returned.
func (p *VictionProcessor) ForkForBlock(block *types.Block, statedb *state.StateDB) (*VictionProcessor, error) {
	fp := p.fork()
	if fp == nil {
		return nil, nil
	}
	if err := fp.prepareBlockState(block, statedb); err != nil {
		return nil, err
	}
	header := block.Header()
	if fp.isSupported() && fp.hasNativeExchangeState(header.Number) && fp.isLendingLiquidationBlock(header.Number) {
		snapshot := statedb.Snapshot()
		if err := fp.openNativeExchangeState(header, statedb); err != nil {
			var missing *trie.MissingNodeError
			if !errors.As(err, &missing) {
				return nil, err
			}
			log.Warn("Replaying block without its lending liquidation, native state unavailable", "number", header.Number, "hash", block.Hash(), "err", err)
			statedb.RevertToSnapshot(snapshot)
			fp.tradingStateDB, fp.lendingStateDB = nil, nil
			return fp, nil
		}
		if err := fp.processLendingLiquidation(header, statedb); err != nil {
			return nil, err
		}
	}
	return fp, nil
}

// Same as ForkForBlock, without the native trading and lending state, which a light client cannot open:
// lending liquidations at the start of the block are not replayed.
func (p *VictionProcessor) ForkForLightBlock(block *types.Block, statedb *state.StateDB) (*VictionProcessor, error) {
	fp := p.fork()
	if fp == nil {
		return nil, nil
	}
	if err := fp.prepareBlockState(block, statedb); err != nil {
		return nil, err
	}
	return fp, nil
}

// Return original balances snapshot.
// Pre-Atlas the returned map is the processor's live per-block capacity pool:
// StateTransition.buyGasZG checks sponsor capacity against it while
// processing, and processZeroGas decrements it after each applied transaction.
func (p *VictionProcessor) ZeroGasPool() types.BalanceMap {
	if p == nil {
		return nil
	}
	return p.zeroGasCapacities
}

// Pre block processing: - Prepare internal state for block processing - Active Viction-specific hard forks.
func (p *VictionProcessor) PreBlockProcess(block *types.Block, statedb *state.StateDB) error {
	if err := p.prepareBlockState(block, statedb); err != nil {
		return err
	}
	if !p.isSupported() {
		return nil
	}

	header := block.Header()
	if p.hasNativeExchangeState(header.Number) {
		if err := p.openNativeExchangeState(header, statedb); err != nil {
			return err
		}
		if err := p.processLendingLiquidation(header, statedb); err != nil {
			return err
		}
	}

	signer := types.MakeSigner(p.config, header.Number)
	types.CacheSigners(signer, block.Transactions())

	return nil
}

// Prepare the block state that needs no native trading or lending engine: revert rule, checkpoint check,
// ZeroGas pool, hard forks.
func (p *VictionProcessor) prepareBlockState(block *types.Block, statedb *state.StateDB) error {
	// Legacy revert behavior applies only on Viction until the Prometheus fork.
	statedb.SetLegacyRevert(p.config.IsViction() && !p.config.IsPrometheus(block.Number()))
	if !p.isSupported() {
		return nil
	}

	header := block.Header()
	// Only the chain's own processor checks checkpoints (state regeneration runs a copy). It runs
	// before any state change, so the fields are checked against the untouched parent state.
	if p.chain != nil && p == p.chain.VictionProcessor() {
		if err := p.chain.posvValidateCheckpoint(header, statedb); err != nil {
			return err
		}
	}
	p.blockNumber = new(big.Int).Set(header.Number)
	p.snapshotCapacities(statedb, header.Number)

	p.lendingStateDB = nil
	p.lendingCommittedRoot = common.Hash{}
	p.tradingStateDB = nil
	p.tradingCommittedRoot = common.Hash{}

	misc.ApplyPosvHardForks(statedb, p.config, p.config.Viction, header.Number)
	return nil
}

// Open the native trading/lending state DBs on top of the parent block.
func (p *VictionProcessor) openNativeExchangeState(header *types.Header, statedb *state.StateDB) error {
	if p.chain == nil {
		return fmt.Errorf("native_trading: chain context unavailable at block %d", header.Number)
	}
	if p.engine == nil {
		return fmt.Errorf("native_trading: consensus engine unavailable at block %d", header.Number)
	}
	if p.tradingEngine == nil {
		return fmt.Errorf("native_trading: trading engine not initialized at block %d", header.Number)
	}
	if p.lendingEngine == nil {
		return fmt.Errorf("native_lending: lending engine not initialized at block %d", header.Number)
	}
	parent := p.chain.GetBlock(header.ParentHash, header.Number.Uint64()-1)
	if parent == nil {
		return fmt.Errorf("native_trading: parent block %d not found", header.Number.Uint64()-1)
	}
	parentAuthor, err := p.engine.Author(parent.Header())
	if err != nil {
		return fmt.Errorf("native_trading: failed to recover parent block author at block %d: %w", header.Number, err)
	}

	tradingState, err := p.tradingEngine.GetTradingState(parent, parentAuthor)
	if err != nil {
		return fmt.Errorf("native_trading: failed to open StateDB at block %d: %w", header.Number, err)
	}
	p.tradingStateDB = tradingState

	isEpochStart := header.Number.Uint64()%p.config.Posv.Epoch == 0
	if isEpochStart {
		if err := p.tradingEngine.UpdateMediumPriceBeforeEpoch(
			header.Number.Uint64()/p.config.Posv.Epoch,
			tradingState, statedb,
		); err != nil {
			return fmt.Errorf("native_trading: failed to exec UpdateMediumPriceBeforeEpoch at block %d: %w", header.Number, err)
		}
	}

	lendingState, err := p.lendingEngine.GetLendingState(parent, parentAuthor)
	if err != nil {
		return fmt.Errorf("native_lending: failed to open StateDB at block %d: %w", header.Number, err)
	}
	p.lendingStateDB = lendingState

	return nil
}

// Report whether the block at number runs on the native trading and lending state of its parent.
func (p *VictionProcessor) hasNativeExchangeState(number *big.Int) bool {
	return p.config.IsNativeTradingEnabled(number) && number.Uint64() > p.config.Posv.Epoch
}

// Report whether the block at number is the block of its epoch that runs the lending liquidation.
func (p *VictionProcessor) isLendingLiquidationBlock(number *big.Int) bool {
	return number.Uint64()%p.config.Posv.Epoch == p.config.Viction.LendingLiquidateTradeBlock
}

// Process the epoch-scheduled lending liquidation on the opened native state DBs.
func (p *VictionProcessor) processLendingLiquidation(header *types.Header, statedb *state.StateDB) error {
	if !p.isLendingLiquidationBlock(header.Number) || !p.IsLendingInitialized() {
		return nil
	}
	_, _, _, _, _, err := p.lendingEngine.ProcessLiquidationData(header, p.chain, statedb, p.tradingStateDB, p.lendingStateDB)
	if err != nil {
		return fmt.Errorf("native_lending: failed to exec ProcessLiquidationData at block %d: %w", header.Number, err)
	}
	log.Info("[NativeLending] Epoch liquidation processed", "block", header.Number.Uint64())
	return nil
}

// Post block processing: - Commit Trading/Lending/ZeroGas journal to database.
func (p *VictionProcessor) PostBlockProcess(block *types.Block, statedb *state.StateDB) error {
	if !p.isSupported() {
		return nil
	}

	p.flushRemainCapacities(statedb)

	// IMPORTANT: tradingStateDB.Commit() must be called BEFORE IntermediateRoot().
	// IntermediateRoot calls trie.Hash() which collapses in-memory dirty nodes into hash nodes.
	// A subsequent trie.Commit() on a fully-hashed trie finds no dirty nodes and writes nothing to trie.Database.dirties.
	// If Commit() runs first, it flushes dirty nodes into trie.Database.dirties; trie.Database.Commit() can then persist them to LevelDB.
	if p.IsTradingInitialized() {
		root, err := p.commitNativeExchangeState(block, "native_trading", "[NativeTrading]", p.tradingStateDB.Commit, GetTradingStateRoot)
		if err != nil {
			return err
		}
		p.tradingCommittedRoot = root
	}

	if p.IsLendingInitialized() {
		root, err := p.commitNativeExchangeState(block, "native_lending", "[NativeLending]", p.lendingStateDB.Commit, GetLendingStateRoot)
		if err != nil {
			return err
		}
		p.lendingCommittedRoot = root
	}

	return nil
}

// Pre transaction processing: - Fix incorrect balances for early blocks. - Prohibit blacklisted addresses.
func (p *VictionProcessor) PreApplyTransaction(block *types.Block, tx *types.Transaction, msg types.Message, statedb *state.StateDB) error {
	if !p.isSupported() {
		return nil
	}

	header := block.Header()
	if val := p.config.Viction.GetBypassBalance(header.Number.Uint64(), msg.From()); val != nil {
		statedb.SetBalance(msg.From(), val)
	}
	if sender, receiver := misc.ValidateVictionBlackList(p.config, msg.From(), tx.To(), header.Number); sender || receiver {
		return ErrBlacklistedAddress
	}

	return nil
}

// Handle Viction own transactions without the EVM.
// Return (false, nil, nil) for regular transactions.
func (p *VictionProcessor) ApplyNativeTransaction(tx *types.Transaction, header *types.Header, statedb *state.StateDB, usedGas *uint64) (bool, *types.Receipt, error) {
	if !p.isSupported() || tx.To() == nil {
		return false, nil, nil
	}
	// 0x89 — Block signing.
	if isNativeBlockSigning(p.config, tx.To(), tx.Data(), header.Number) {
		return p.applyBlockSigningTransaction(tx, header, statedb, usedGas)
	}

	switch NativeTransactionKind(p.config, tx, header) {
	case NativeTxNone:
		return false, nil, nil
	case NativeTxTradingState, NativeTxLendingFinalized:
		return p.applyEmptyTransaction(tx, header, statedb, usedGas)
	case NativeTxTrading:
		if batch, err := tradingstate.DecodeTxMatchesBatch(tx.Data()); err == nil {
			return p.applyTradingTransaction(tx, header, statedb, usedGas, batch)
		}
	case NativeTxLending:
		if batch, err := lendingstate.DecodeTxLendingBatch(tx.Data()); err == nil {
			return p.applyLendingTransaction(tx, header, statedb, usedGas, batch)
		}
	}
	return false, nil, nil
}

// Post transaction processing: - Apply zero-gas.
func (p *VictionProcessor) PostApplyTransaction(tx *types.Transaction, msg types.Message, statedb *state.StateDB, usedGas uint64, failed bool) error {
	if !p.isSupported() {
		return nil
	}
	p.processZeroGas(statedb, tx, msg.From(), usedGas, failed)
	return nil
}

// Commit a native trading/lending state DB and verify the committed root against the root embedded in the block's system transaction
// (both roots are committed via the shared TradingStateContract, 0x92).
func (p *VictionProcessor) commitNativeExchangeState(
	block *types.Block,
	errPrefix, logTag string,
	commit func() (common.Hash, error),
	stateRoot func(*types.Block, common.Address, common.Address, *params.ChainConfig) common.Hash,
) (common.Hash, error) {
	root, err := commit()
	if err != nil {
		return common.Hash{}, fmt.Errorf("%s: failed to commit StateDB at block %d: %w", errPrefix, block.NumberU64(), err)
	}
	blockAuthor, err := p.engine.Author(block.Header())
	if err != nil {
		return common.Hash{}, fmt.Errorf("%s: failed to resolve block author at block %d: %w", errPrefix, block.NumberU64(), err)
	}
	expectRoot := stateRoot(block, p.config.Viction.TradingStateContract, blockAuthor, p.config)
	if root != expectRoot {
		return common.Hash{}, fmt.Errorf("%s: state root mismatch at block %d: got %s, expected %s", errPrefix, block.NumberU64(), root.Hex(), expectRoot.Hex())
	}
	log.Debug(logTag+" State root verified", "block", block.NumberU64(), "root", root.Hex())
	return root, nil
}

// Process block signing transaction (0x89).
func (p *VictionProcessor) applyBlockSigningTransaction(tx *types.Transaction, header *types.Header, statedb *state.StateDB, usedGas *uint64) (bool, *types.Receipt, error) {
	// Validate nonce BEFORE Finalise to avoid invalidating the snapshot
	// on error (the caller may need to RevertToSnapshot).
	from, err := types.Sender(types.MakeSigner(p.config, header.Number), tx)
	if err != nil {
		return true, nil, err
	}
	nonce := statedb.GetNonce(from)
	if err := checkBlockSigningNonce(nonce, tx.Nonce()); err != nil {
		return true, nil, err
	}
	root := p.finalizeIntermediateRoot(statedb, header)
	statedb.SetNonce(from, nonce+1)
	receipt := p.systemTransactionReceipt(root, tx, header, statedb, p.config.Viction.ValidatorBlockSignContract, usedGas)

	return true, receipt, nil
}

// Report whether a call to `to` with `data` at block number is a block-signing transaction (0x89) handled without the EVM.
func isNativeBlockSigning(config *params.ChainConfig, to *common.Address, data []byte, number *big.Int) bool {
	if config.Posv == nil || config.Viction == nil || !config.IsTIPSigning(number) {
		return false
	}
	return types.IsSigningCall(to, data, config.Viction.ValidatorBlockSignContract)
}

// Check the nonce of a block-signing transaction against its sender's nonce in the state.
func checkBlockSigningNonce(stateNonce, txNonce uint64) error {
	if stateNonce < txNonce {
		return ErrNonceTooHigh
	} else if stateNonce > txNonce {
		return ErrNonceTooLow
	}
	return nil
}

// Apply msg the way import applies its transaction, to replay a block outside import (e.g. for tracing).
// A block-signing transaction (0x89) is applied without the EVM, as ApplyNativeTransaction does: the sender's
// nonce is bumped, no fee is charged, no value is transferred and no gas is used. The EVM's tracer sees an empty
// call with no gas price and no value, as nothing is paid or transferred; evm's gas price is set to zero for it.
// Any other message is applied with ApplyMessage.
func ApplyReplayMessage(evm *vm.EVM, msg Message, gp *GasPool, zp types.BalanceMap) (*ExecutionResult, error) {
	if !isNativeBlockSigning(evm.ChainConfig(), msg.To(), msg.Data(), evm.Context.BlockNumber) {
		return ApplyMessage(evm, msg, gp, zp)
	}
	from := msg.From()
	nonce := evm.StateDB.GetNonce(from)
	if msg.CheckNonce() {
		if err := checkBlockSigningNonce(nonce, msg.Nonce()); err != nil {
			return nil, fmt.Errorf("%w: address %v, tx: %d state: %d", err, from.Hex(), msg.Nonce(), nonce)
		}
	}
	tracer := evm.Config.Tracer
	if evm.Config.Debug && tracer != nil {
		txContext := evm.TxContext
		txContext.GasPrice = new(big.Int)
		evm.Reset(txContext, evm.StateDB)
		tracer.CaptureStart(evm, from, *msg.To(), false, msg.Data(), msg.Gas(), new(big.Int))
	}
	evm.StateDB.SetNonce(from, nonce+1)
	if evm.Config.Debug && tracer != nil {
		tracer.CaptureEnd(nil, 0, 0, nil)
	}
	return &ExecutionResult{}, nil
}

// Process transaction as null transaction for system transactions (0x92, 0x94).
func (p *VictionProcessor) applyEmptyTransaction(tx *types.Transaction, header *types.Header, statedb *state.StateDB, usedGas *uint64) (bool, *types.Receipt, error) {
	root := p.finalizeIntermediateRoot(statedb, header)
	receipt := p.systemTransactionReceipt(root, tx, header, statedb, *tx.To(), usedGas)

	return true, receipt, nil
}

// Process Trading order-matching batch transaction (0x91).
func (p *VictionProcessor) applyTradingTransaction(tx *types.Transaction, header *types.Header, statedb *state.StateDB, usedGas *uint64, batch tradingstate.TxMatchBatch) (bool, *types.Receipt, error) {
	root := p.finalizeIntermediateRoot(statedb, header)

	if !p.config.Posv.IsCheckpointBlock(header.Number.Uint64()) && p.IsTradingInitialized() {
		// Use the block author (recovered from header signature) as coinbase, not header.Coinbase which is zeroed in PoSV blocks.
		// The author is the address passed to ValidateTradingOrder -> DoSettleBalance for validator fee accounting.
		coinbase, err := p.engine.Author(header)
		if err != nil {
			return true, nil, fmt.Errorf("native_trading: failed to recover block author at block %d: %w", header.Number.Uint64(), err)
		}

		for i, txDataMatch := range batch.Data {
			order, err := txDataMatch.DecodeOrder()
			if err != nil {
				log.Warn("[NativeTrading] Failed to decode order, skipping", "index", i, "err", err)
				continue
			}

			orderBook := tradingstate.GetTradingOrderBookHash(order.BaseToken, order.QuoteToken)

			_, rejects, err := p.tradingEngine.CommitOrder(header, coinbase, p.chain, statedb, p.tradingStateDB, orderBook, order)
			if err != nil {
				return true, nil, fmt.Errorf("native_trading: failed to commit order index=%d order=%s: %w", i, order.Hash.Hex(), err)
			}

			if len(rejects) > 0 {
				log.Info("[NativeTrading] Orders rejected", "count", len(rejects))
			}
		}
	}

	receipt := p.systemTransactionReceipt(root, tx, header, statedb, *tx.To(), usedGas)

	return true, receipt, nil
}

// Process Lending order-matching batch transaction (0x93).
func (p *VictionProcessor) applyLendingTransaction(tx *types.Transaction, header *types.Header, statedb *state.StateDB, usedGas *uint64, batch lendingstate.TxLendingBatch) (bool, *types.Receipt, error) {
	root := p.finalizeIntermediateRoot(statedb, header)

	if !p.config.Posv.IsCheckpointBlock(header.Number.Uint64()) && p.IsLendingInitialized() {
		// Use the block author (recovered from header signature) as coinbase, not header.Coinbase which is zeroed in PoSV blocks.
		// The author is the address passed to ValidateLendingOrder -> DoSettleBalance for validator fee accounting.
		coinbase, err := p.engine.Author(header)
		if err != nil {
			return true, nil, fmt.Errorf("native_lending: failed to recover block author at block %d: %w", header.Number.Uint64(), err)
		}

		for i, order := range batch.Data {
			if order == nil {
				continue
			}
			lendingOrderBook := lendingstate.GetLendingOrderBookHash(order.LendingToken, order.Term)
			_, rejects, err := p.lendingEngine.CommitOrder(
				header, coinbase, p.chain, statedb,
				p.lendingStateDB, p.tradingStateDB, lendingOrderBook, order,
			)
			if err != nil {
				return true, nil, fmt.Errorf("native_lending: failed to commit order index=%d order=%s: %w", i, order.Hash.Hex(), err)
			}
			if len(rejects) > 0 {
				log.Info("[NativeLending] Orders rejected", "count", len(rejects))
			}
		}
	}

	receipt := p.systemTransactionReceipt(root, tx, header, statedb, *tx.To(), usedGas)

	return true, receipt, nil
}

// Finalise or compute the intermediate state root for a system transaction.
func (p *VictionProcessor) finalizeIntermediateRoot(statedb *state.StateDB, header *types.Header) []byte {
	var root []byte
	if p.config.IsByzantium(header.Number) {
		statedb.Finalise(true)
	} else {
		root = statedb.IntermediateRoot(p.config.IsEIP158(header.Number)).Bytes()
	}
	return root
}

// Build the receipt for a system transaction, attaching a log for the target contract (zero gas used, cumulative gas preserved).
func (p *VictionProcessor) systemTransactionReceipt(root []byte, tx *types.Transaction, header *types.Header, statedb *state.StateDB, logAddress common.Address, usedGas *uint64) *types.Receipt {
	receipt := types.NewReceipt(root, false, *usedGas)
	receipt.TxHash = tx.Hash()
	receipt.GasUsed = 0

	logEntry := &types.Log{}
	logEntry.Address = logAddress
	logEntry.BlockNumber = header.Number.Uint64()
	statedb.AddLog(logEntry)
	receipt.Logs = statedb.GetLogs(tx.Hash(), header.Hash())
	receipt.Bloom = types.CreateBloom(types.Receipts{receipt})

	return receipt
}

func (p *VictionProcessor) isSupported() bool {
	if p == nil || p.config.Posv == nil || p.config.Viction == nil {
		return false
	}
	return true
}

// Create a snapshot of ZeroGas capacities.
func (p *VictionProcessor) snapshotCapacities(statedb *state.StateDB, blockNum *big.Int) {
	p.zeroGasCapacities = nil
	// Pre-Atlas: ZeroGas use block level gas pool.
	if !p.config.IsAtlas(blockNum) && p.config.Viction != nil && p.config.Viction.VRC25RegistryContract != (common.Address{}) {
		p.zeroGasCapacities = statedb.VicGetZeroGasCapacities(p.config.Viction.VRC25RegistryContract)
	}
	p.updatedZeroGasCapacities = make(types.BalanceMap)
	p.totalUsedZeroGasCapacities = new(big.Int)
}

// Handle ZeroGas fee for sponsored transactions.
func (p *VictionProcessor) processZeroGas(statedb *state.StateDB, tx *types.Transaction, from common.Address, usedGas uint64, failed bool) {
	if tx.To() == nil || p.blockNumber == nil {
		return
	}
	token := *tx.To()
	vicConfig := p.config.Viction

	// Atlas: ZeroGas use transaction level gas pool.
	if p.config.IsAtlas(p.blockNumber) && failed {
		zgcap := statedb.VicGetZeroGasCapacity(vicConfig.VRC25RegistryContract, tx.To())
		gasFee := new(big.Int).Mul(new(big.Int).SetUint64(usedGas), (*big.Int)(vicConfig.VRC25GasPrice))
		if zgcap != nil && zgcap.Cmp(gasFee) > 0 {
			PayTxFeeUsingToken(statedb, from, token)
		}
		return
	}

	// Pre-Atlas: ZeroGas use block level gas pool.
	if p.zeroGasCapacities == nil {
		return
	}
	zhcap, ok := p.zeroGasCapacities[token]
	if !ok || zhcap == nil {
		return
	}
	gasFee := new(big.Int).SetUint64(usedGas)
	if p.config.TIPGasPriceBlock != nil && p.blockNumber.Cmp(p.config.TIPGasPriceBlock) > 0 && vicConfig != nil && vicConfig.TRC21NewGasPrice != nil {
		gasFee = new(big.Int).Mul(gasFee, (*big.Int)(vicConfig.TRC21NewGasPrice))
	}
	if zhcap.Cmp(gasFee) > 0 {
		newCap := new(big.Int).Sub(zhcap, gasFee)
		p.zeroGasCapacities[token] = newCap
		p.updatedZeroGasCapacities[token] = newCap
		p.totalUsedZeroGasCapacities.Add(p.totalUsedZeroGasCapacities, gasFee)
		if failed {
			PayTxFeeUsingToken(statedb, from, token)
		}
	}
}

// Run PostApplyTransaction for a transaction applied by ApplyTransaction (the miner), so the block it builds
// gets the same state as on import. Atlas only: before Atlas the ZeroGas capacity pool is per block, which
// ApplyTransaction does not keep, so earlier blocks keep their previous behavior.
func posvPostApplyTransaction(config *params.ChainConfig, statedb *state.StateDB, header *types.Header, tx *types.Transaction, msg types.Message, receipt *types.Receipt) error {
	if !config.IsAtlas(header.Number) {
		return nil
	}
	vp := NewVictionProcessor(config, nil, nil).ForkAtBlock(statedb, header.Number)
	return vp.PostApplyTransaction(tx, msg, statedb, receipt.GasUsed, receipt.Status == types.ReceiptStatusFailed)
}

// Persist remaining ZeroGas capacities to database.
func (p *VictionProcessor) flushRemainCapacities(statedb *state.StateDB) {
	if p.zeroGasCapacities == nil || len(p.updatedZeroGasCapacities) == 0 || p.config.Viction == nil {
		return
	}
	statedb.VicSetZeroGasCapacities(p.config.Viction.VRC25RegistryContract, p.updatedZeroGasCapacities, p.totalUsedZeroGasCapacities)
}

// Try to determine Viction native transactions.
func NativeTransactionKind(config *params.ChainConfig, tx *types.Transaction, header *types.Header) string {
	if config == nil || config.Posv == nil || config.Viction == nil || tx.To() == nil {
		return NativeTxNone
	}
	vicConfig := config.Viction

	// 0x91 — Trading order-matching batch.
	if tx.IsTradingTransaction(vicConfig.TradingContract) && config.IsNativeTradingEnabled(header.Number) {
		if _, err := tradingstate.DecodeTxMatchesBatch(tx.Data()); err == nil {
			return NativeTxTrading
		}
	}
	// 0x92 — Trading state root commit.
	if *tx.To() == vicConfig.TradingStateContract && config.IsNativeTradingEnabled(header.Number) {
		return NativeTxTradingState
	}
	// 0x93 — Lending order-matching batch.
	if tx.IsLendingTransaction(vicConfig.LendingContract) && config.IsNativeTradingEnabled(header.Number) {
		if _, err := lendingstate.DecodeTxLendingBatch(tx.Data()); err == nil {
			return NativeTxLending
		}
	}
	// 0x94 — Lending finalized trade.
	if tx.IsLendingFinalizedTradeTransaction(vicConfig.LendingFinalizedContract) && config.IsNativeTradingEnabled(header.Number) {
		return NativeTxLendingFinalized
	}
	return NativeTxNone
}

// Perform post transaction adjustment to match block import behavior.
func PostTraceTx(statedb *state.StateDB, kind string, msg Message) {
	if kind == NativeTxNone {
		return
	}
	from := msg.From()
	statedb.SetNonce(from, statedb.GetNonce(from)-1)
}
