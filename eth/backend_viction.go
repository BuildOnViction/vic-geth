// Copyright 2014 The go-ethereum Authors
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

package eth

import (
	"errors"
	"fmt"
	"sync"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/internal/victionapi"
	"github.com/ethereum/go-ethereum/legacy/lending"
	"github.com/ethereum/go-ethereum/legacy/trading"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/node"
	"github.com/ethereum/go-ethereum/params"
	lru "github.com/hashicorp/golang-lru"
)

const recentBlockSigners = 10500 // Number of recent block sign transactions to keep in memory

// Create a new block with attestor's signature. Only accept non-attested block.
func (s *Ethereum) PosvAttestBlock(
	block *types.Block,
) (*types.Block, error) {
	config := s.blockchain.Config()
	posvConfig := config.Posv
	header := block.Header()

	eb, wallet, err := s.getEtherbaseWallet()
	if err != nil || eb.IsZero() {
		return nil, nil
	}
	checkpointHeader := posv.GetCheckpointHeader(posvConfig, header, nil, s.blockchain)
	return victionapi.AttestBlock(block, checkpointHeader, config, posvConfig, eb, wallet)
}

// Check that a block is sealed by a creator authorized at its height.
func (s *Ethereum) PosvVerifyCreator(block *types.Block) error {
	return s.engine.(*posv.Posv).VerifyCreator(s.blockchain, block.Header())
}

// Check whether a block is a checkpoint whose parent state is not stored yet.
func (s *Ethereum) PosvAwaitsParentState(block *types.Block) bool {
	number := block.NumberU64()
	return number > 0 && s.blockchain.Config().Posv.IsCheckpointBlock(number) &&
		!s.blockchain.HasBlockAndState(block.ParentHash(), number-1)
}

// Get attestors from list of validators.
func (s *Ethereum) PosvGetAttestors(
	header *types.Header, validators []common.Address,
	victionConfig *params.VictionConfig, statedb *state.StateDB,
) ([]int64, error) {
	if statedb == nil {
		var err error
		if statedb, err = s.posvParentState(header); err != nil {
			return nil, err
		}
	}
	return victionapi.GetAttestorsFromState(validators, victionConfig, statedb)
}

// posvParentState returns the post-state of header's parent, read on header's own branch.
// The head state is not a substitute: a side-branch checkpoint was built on another state.
func (s *Ethereum) posvParentState(header *types.Header) (*state.StateDB, error) {
	number := header.Number.Uint64()
	parent := s.blockchain.GetHeader(header.ParentHash, number-1)
	if parent == nil {
		return nil, fmt.Errorf("parent %x of block %d not found", header.ParentHash, number)
	}
	statedb, err := s.blockchain.StateAt(parent.Root)
	if err != nil {
		return nil, fmt.Errorf("state of block %d parent %x: %w", number, header.ParentHash, err)
	}
	return statedb, nil
}

// Get creator-attestor pairs from the state.
func (s *Ethereum) PosvGetCreatorAttestorPairs(
	header, checkpointHeader *types.Header,
	config *params.ChainConfig, posvConfig *params.PosvConfig, victionConfig *params.VictionConfig,
) (map[common.Address]common.Address, uint64, error) {
	if config.Viction == nil || checkpointHeader == nil {
		return nil, 0, victionapi.ErrInvalidAttestorList
	}
	pairs, offset, err := victionapi.GetCreatorAttestorPairsFromCheckpointHeader(config, config.Posv, header, checkpointHeader)
	if err == nil || err != victionapi.ErrNoValidator {
		return pairs, offset, err
	}

	number := header.Number.Uint64()
	checkpointNumber := checkpointHeader.Number.Uint64()
	log.Warn("[Backend] Get Creator-Attestor Pairs from checkpoint header failed. Retry with state", "checkpoint", checkpointNumber, "number", number)
	stateAtCheckpoint, err := s.blockchain.StateAt(checkpointHeader.Root)
	if err != nil {
		return nil, 0, err
	}
	return victionapi.GetCreatorAttestorPairsFromState(config, posvConfig, header, checkpointHeader, stateAtCheckpoint)
}

// Calculate rewards at the end of each epoch.
// Returns an error when the header's parent is unavailable, including at the genesis block.
func (s *Ethereum) PosvGetEpochRewards(
	header *types.Header,
	config *params.ChainConfig, posvConfig *params.PosvConfig, victionConfig *params.VictionConfig,
	chainReader consensus.ChainReader, statedb *state.StateDB, logger log.Logger,
) (*posv.EpochReward, error) {
	number := header.Number.Uint64()
	if number == 0 {
		// Genesis has no parent header; the number-1 lookup below would underflow.
		return nil, errors.New("epoch reward is not available at the genesis block")
	}
	preCheckpointHeader := chainReader.GetHeader(header.ParentHash, number-1)
	if preCheckpointHeader == nil {
		return nil, fmt.Errorf("parent header of block %d not found", number)
	}
	preCheckpointState, err := s.BlockChain().StateAt(preCheckpointHeader.Root)
	if err != nil {
		logger.Warn("[Backend] Get preCheckpoint state failed. Fallback to checkpoint state", "number", number-1, "hash", header.ParentHash, "err", err)
		preCheckpointState = statedb
	}

	return victionapi.CalcRewardPerEpoch(header, config, posvConfig, victionConfig, chainReader, preCheckpointState, s.blockchain, s.blockSignersCache, logger)
}

// Add balance rewards to the state.
func (s *Ethereum) PosvDistributeEpochRewards(
	header *types.Header, epochReward *posv.EpochReward,
	state *state.StateDB,
) error {
	if state == nil || epochReward == nil {
		return nil
	}

	rewardAmount, stakeholderCount := victionapi.DistributeStakeholderRewards(state, epochReward)
	log.Info("[Backend] Distributed epoch rewards", "block", header.Number.Uint64(), "stakeholderCount", stakeholderCount, "totalReward", rewardAmount.String())
	return nil
}

// Penalize validators for creating bad block or not creating block at all.
func (s *Ethereum) PosvGetPenalties(
	header *types.Header, validators []common.Address,
	config *params.ChainConfig, posvConfig *params.PosvConfig, victionConfig *params.VictionConfig,
	chainReader consensus.ChainReader, statedb *state.StateDB,
) ([]common.Address, error) {
	if config.IsTIPSigning(header.Number) {
		return victionapi.PenalizeValidatorsTIPSigning(header, validators, config, posvConfig, victionConfig, chainReader, s.BlockChain(), s.blockSignersCache)
	}
	if statedb == nil {
		var err error
		if statedb, err = s.posvParentState(header); err != nil {
			return nil, err
		}
	}
	return victionapi.PenalizeValidatorsDefault(header, config, posvConfig, victionConfig, chainReader, s.BlockChain(), statedb)
}

// Get eligble validators from the state.
func (s *Ethereum) PosvGetValidators(
	header *types.Header,
	config *params.ChainConfig, victionConfig *params.VictionConfig,
	chainReader consensus.ChainReader,
) ([]common.Address, error) {
	if header == nil {
		return []common.Address{}, victionapi.ErrNilHeader
	}
	statedb, err := s.blockchain.StateAt(header.Root)
	if err != nil {
		return nil, err
	}
	return victionapi.GetValidators(header, config, victionConfig, statedb)
}

// PosvRandomNumber submits the Randomize transaction due at block to the
// txpool. Legacy built it together with the BlockSign, so it is sent under the
// same signer check as PosvSignBlock.
func (s *Ethereum) PosvRandomNumber(
	block *types.Block,
) error {
	eb, wallet, ok := s.posvSignerWallet()
	if !ok {
		return nil
	}
	config := s.blockchain.Config()
	return victionapi.SubmitRandomNumberTransaction(block, config, config.Posv, config.Viction, s.blockchain, s.ChainDb(), eb, wallet, s.txPool)
}

// PosvSignBlock submits the BlockSign transaction of block to the txpool.
func (s *Ethereum) PosvSignBlock(
	block *types.Block,
) error {
	eb, wallet, ok := s.posvSignerWallet()
	if !ok {
		return nil
	}
	config := s.blockchain.Config()
	return victionapi.SubmitBlockSignTransaction(block, config, config.Viction, s.blockchain, eb, wallet, s.txPool)
}

// posvSignerWallet returns the etherbase and its wallet when the etherbase is
// a signer by the txpool's check at the head. Legacy signed blocks only then
// (victionchain/eth/backend.go:242-245), so the pools of other nodes admit the
// zero-price transactions it sends: a validator not re-elected at the gap
// block stops signing past it, and one elected there starts.
func (s *Ethereum) posvSignerWallet() (common.Address, accounts.Wallet, bool) {
	eb, wallet, err := s.getEtherbaseWallet()
	if err != nil || eb.IsZero() || s.txPool.IsSigner == nil || !s.txPool.IsSigner(eb) {
		return common.Address{}, nil, false
	}
	return eb, wallet, true
}

// Get current etherbase altogether with it signing wallet.
func (s *Ethereum) getEtherbaseWallet() (common.Address, accounts.Wallet, error) {
	eb, err := s.Etherbase()
	if err != nil || eb.IsZero() {
		return common.Address{}, nil, err
	}
	wallet, err := s.accountManager.Find(accounts.Account{Address: eb})
	if wallet == nil || err != nil {
		return common.Address{}, nil, err
	}
	return eb, wallet, nil
}

// posvSignerChain is the chain view the txpool signer check reads: the
// full-block head and headers by hash.
type posvSignerChain interface {
	Config() *params.ChainConfig
	CurrentBlock() *types.Block
	GetHeader(hash common.Hash, number uint64) *types.Header
}

// posvSigners reports whether an address is a PoSV signer at the full-block
// head, for the txpool's special-transaction exemptions. As in legacy, which
// read the snapshot at the head's parent (victionchain/eth/backend.go:576-595),
// the signers are the election of the newest gap block at or below the head's
// parent, as core.UpdateValidators recorded it from that block's post-state.
// The election keeps penalized validators, so their BlockSign transactions
// still reach the pool and they can come back; past the gap block it is the
// upcoming epoch's election, which the next checkpoint's comeback check reads.
//
// The gap block is found on the head's ancestry by parent hash. Before the
// first gap block, and as the upgrade fallback without the gap header or its
// election record, the validators of the head's checkpoint are the signers; a
// missing header or record is retried at every new head. Older records under
// the gap snapshot key may hold another block's election, so they are never
// read.
type posvSigners struct {
	chain posvSignerChain
	db    ethdb.KeyValueReader

	mu      sync.Mutex
	head    common.Hash      // full-block head the signers were last resolved for
	gap     uint64           // height of the gap block resolved for head
	hasGap  bool             // whether head is past the first gap block
	final   bool             // whether signers hold for every head with the same gap block
	signers []common.Address // signers at head
}

func (p *posvSigners) isSigner(addr common.Address) bool {
	return common.IndexOf(p.resolve(), addr) != -1
}

// posvNewestGap returns the height of the newest gap block at or below the
// parent of block number, and false before the first gap block.
func posvNewestGap(config *params.PosvConfig, number uint64) (uint64, bool) {
	if number == 0 {
		return 0, false
	}
	parent := number - 1
	if off := (parent + config.Gap) % config.Epoch; off <= parent {
		return parent - off, true
	}
	return 0, false
}

// resolve returns the signers at the full-block head. The checkpoint and gap
// block are found on the head's own ancestry by parent hash, never by height,
// so a concurrent reorg cannot mix two chains.
func (p *posvSigners) resolve() []common.Address {
	config := p.chain.Config().Posv
	block := p.chain.CurrentBlock()
	if config == nil || block == nil {
		return nil
	}
	head := block.Header()
	hash := head.Hash()

	p.mu.Lock()
	defer p.mu.Unlock()
	if hash == p.head {
		return p.signers
	}
	number := head.Number.Uint64()
	cpNumber := number - number%config.Epoch
	gapNumber, hasGap := posvNewestGap(config, number)
	sameGap := p.hasGap == hasGap && p.gap == gapNumber
	// Only a final answer is reused, so a fallback is retried at the next head.
	reuse := p.final && sameGap
	low := cpNumber
	if hasGap && gapNumber < low {
		low = gapNumber
	}
	var cp, gap *types.Header
	for h := head; ; {
		// The last resolved head has the same gap block when it is an ancestor in the same window.
		if reuse && h.Hash() == p.head {
			p.head = hash
			return p.signers
		}
		n := h.Number.Uint64()
		if n == cpNumber {
			cp = h
		}
		if hasGap && n == gapNumber {
			gap = h
		}
		if n <= low {
			break
		}
		if h = p.chain.GetHeader(h.ParentHash, n-1); h == nil {
			log.Debug("[Backend][IsPosvSigner] Missing ancestor of the head", "head", number, "checkpoint", cpNumber, "gap", gapNumber)
			break
		}
	}
	logMiss := log.Info // once per gap block, then at debug level on each retry
	if sameGap {
		logMiss = log.Debug
	}
	var signers []common.Address
	final := false
	if gap != nil {
		if elected, err := posv.ReadElection(p.db, gap.Hash()); err == nil {
			signers, final = elected, true
		} else {
			logMiss("[Backend][IsPosvSigner] No election record, only checkpoint validators are signers", "gap", gapNumber, "err", err)
		}
	} else if hasGap {
		logMiss("[Backend][IsPosvSigner] Missing gap block, only checkpoint validators are signers", "gap", gapNumber)
	}
	if !final && cp != nil {
		signers = posv.ExtractValidatorsFromCheckpointHeader(cp)
		final = !hasGap // before the first gap block nothing is missing
	}
	p.head, p.gap, p.hasGap, p.final, p.signers = hash, gapNumber, hasGap, final, signers
	return signers
}

// Attach services required by Viction blockchain.
func (s *Ethereum) setupPosvBackend(chainConfig *params.ChainConfig, stack *node.Node) error {
	if !chainConfig.IsPosv() {
		return nil
	}

	posvEngine, ok := s.engine.(*posv.Posv)
	if !ok {
		return fmt.Errorf("posv config present but engine is %T, expected *posv.Posv", s.engine)
	}

	posvEngine.SetBackend(s)
	log.Info("[Backend] Set current backend reference to PoSV engine.")
	s.handler.blockFetcher.SetPosvBackend(s)
	log.Info("[Backend] Set current backend reference to BlockFetcher.")

	signers := &posvSigners{chain: s.blockchain, db: s.chainDb}
	s.txPool.IsSigner = signers.isSigner
	log.Info("[Backend] Wired PoSV txpool IsSigner callback.")

	if err := setupNativeExchange(s.blockchain, stack); err != nil {
		log.Error("failed to open Trading database", "err", err)
	}
	return nil
}

// Attach the PoSV services that importing blocks needs to a chain opened without a node.
// Must be called before any block is inserted.
func SetupPosvChain(chain *core.BlockChain, stack *node.Node) error {
	if !chain.Config().IsPosv() {
		return nil
	}
	posvEngine, ok := chain.Engine().(*posv.Posv)
	if !ok {
		return fmt.Errorf("posv config present but engine is %T, expected *posv.Posv", chain.Engine())
	}
	blockSignersCache, _ := lru.NewARC(recentBlockSigners)
	// The posv.PosvBackend methods read only these two fields.
	posvEngine.SetBackend(&Ethereum{blockchain: chain, blockSignersCache: blockSignersCache})

	if err := setupNativeExchange(chain, stack); err != nil {
		return fmt.Errorf("failed to open trading database: %w", err)
	}
	return nil
}

// Attach the native trading and lending engines to the chain.
func setupNativeExchange(chain *core.BlockChain, stack *node.Node) error {
	tradingStatedb, err := openTradingDatabase(stack)
	if err != nil {
		return err
	}
	tradingEngine := trading.NewWithDB(tradingStatedb, chain.Config())
	chain.SetTradingEngine(tradingEngine)
	chain.SetLendingEngine(lending.New(tradingStatedb, tradingEngine, chain.Config()))
	return nil
}

// Open Trading LevelDB for storing trasnsient data required for native trading/lending engine
func openTradingDatabase(stack *node.Node) (ethdb.Database, error) {
	return stack.OpenDatabase("trading", 256, 256, "eth/db/trading/", false)
}
