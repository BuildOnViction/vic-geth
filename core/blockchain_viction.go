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

package core

import (
	"errors"
	"fmt"
	"sort"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/prque"
	"github.com/ethereum/go-ethereum/common/sortlgc"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/trie"
	lru "github.com/hashicorp/golang-lru"
)

// Exported for the PoSV fetcher, which waits for future blocks itself.
const MaxTimeFutureBlocks = maxTimeFutureBlocks

// Return underlying VictionProcessor instance in the Proccesor.
func (bc *BlockChain) VictionProcessor() *VictionProcessor {
	p, ok := bc.processor.(*StateProcessor)
	if !ok || p == nil {
		return nil
	}
	return p.viction
}

// nativeTrieAccess groups the per-platform accessors needed to flush a native state trie.
type nativeTrieAccess struct {
	logTag string                                 // log prefix, e.g. "[NativeLending]"
	errTag string                                 // error prefix, e.g. "native_lending"
	ready  func(*VictionProcessor) bool           // reports whether the platform is initialized
	root   func(*VictionProcessor) common.Hash    // returns the last committed state root
	trieDB func(*VictionProcessor) *trie.Database // returns the platform trie DB, or nil if the engine is unset
	triegc *prque.Prque                           // deferred GC queue for the platform trie roots
}

// Return the per-blockchain accessors for the native lending trie.
func (bc *BlockChain) lendingTrieAccess() nativeTrieAccess {
	return nativeTrieAccess{
		logTag: "[NativeLending]",
		errTag: "native_lending",
		ready:  (*VictionProcessor).IsLendingInitialized,
		root:   (*VictionProcessor).CommittedLendingRoot,
		trieDB: func(p *VictionProcessor) *trie.Database {
			engine := p.LendingEngine()
			if engine == nil {
				return nil
			}
			return engine.GetStateCache().TrieDB()
		},
		triegc: bc.lendingTriegc,
	}
}

// Return the per-blockchain accessors for the native trading trie.
func (bc *BlockChain) tradingTrieAccess() nativeTrieAccess {
	return nativeTrieAccess{
		logTag: "[NativeTrading]",
		errTag: "native_trading",
		ready:  (*VictionProcessor).IsTradingInitialized,
		root:   (*VictionProcessor).CommittedTradingRoot,
		trieDB: func(p *VictionProcessor) *trie.Database {
			engine := p.TradingEngine()
			if engine == nil {
				return nil
			}
			return engine.GetStateCache().TrieDB()
		},
		triegc: bc.tradingTriegc,
	}
}

// Flush current block native state trie to LevelDB.
func (bc *BlockChain) commitNativeTrie(a nativeTrieAccess, block *types.Block) error {
	p := bc.VictionProcessor()
	if p == nil || !a.ready(p) {
		return nil
	}
	root := a.root(p)
	if root == (common.Hash{}) {
		return nil
	}
	if err := a.trieDB(p).Commit(root, false, nil); err != nil {
		return fmt.Errorf("%s: failed to commit Trie at block %d: %w", a.errTag, block.NumberU64(), err)
	}
	log.Debug(a.logTag+" Flushed Trie to disk", "block", block.NumberU64(), "root", root.Hex())
	return nil
}

// Flush current block native state trie in GC cache to LevelDB.
func (bc *BlockChain) commitNativeTrieDeferred(a nativeTrieAccess, block *types.Block) error {
	p := bc.VictionProcessor()
	if p == nil || !a.ready(p) {
		return nil
	}
	current := block.NumberU64()
	root := a.root(p)
	if root == (common.Hash{}) {
		return nil
	}
	trieDB := a.trieDB(p)
	trieDB.Reference(root, common.Hash{})
	a.triegc.Push(root, -int64(current))

	if err := trieDB.Commit(root, true, nil); err != nil {
		return fmt.Errorf("%s: failed to commit Trie at block %d: %w", a.errTag, current, err)
	}
	log.Debug(a.logTag+" Flushed Trie to disk", "block", current, "root", root.Hex())

	if current > TriesInMemory {
		// If we exceeded our memory allowance, flush matured singleton nodes to disk
		var (
			nodes, imgs = trieDB.Size()
			limit       = common.StorageSize(bc.cacheConfig.TrieDirtyLimit) * 1024 * 1024
		)
		if nodes > limit || imgs > 4*1024*1024 {
			trieDB.Cap(limit - ethdb.IdealBatchSize)
		}
		chosen := current - TriesInMemory
		for !a.triegc.Empty() {
			root, number := a.triegc.Pop()
			if uint64(-number) > chosen {
				a.triegc.Push(root, number)
				break
			}
			trieDB.Dereference(root.(common.Hash))
		}
	}
	return nil
}

// Flush all native state trie entries in GC cache to LevelDB.
func (bc *BlockChain) flushNativeTrieGCCache(a nativeTrieAccess) {
	p := bc.VictionProcessor()
	if bc.cacheConfig.TrieDirtyDisabled || p == nil {
		return
	}
	trieDB := a.trieDB(p)
	if trieDB == nil {
		return
	}
	for !a.triegc.Empty() {
		root := a.triegc.PopItem()
		if err := trieDB.Commit(root.(common.Hash), true, nil); err != nil {
			log.Error(a.logTag+" Failed to commit Trie on shutdown", "root", root, "err", err)
		}
		trieDB.Dereference(root.(common.Hash))
	}
}

// Inject the Native Trading Engine into the Processor.
func (bc *BlockChain) SetTradingEngine(engine TradingEngine) {
	p, ok := bc.processor.(*StateProcessor)
	if !ok {
		log.Error("[NativeTrading] Engine not installed: Processor is not a *StateProcessor")
		return
	}
	p.viction.SetTradingEngine(engine)
	log.Info("[NativeTrading] Engine installed on state processor")
}

// Inject the Native Lending Engine into the Processor.
func (bc *BlockChain) SetLendingEngine(engine LendingEngine) {
	p, ok := bc.processor.(*StateProcessor)
	if !ok {
		log.Error("[NativeLending] Engine not installed: Processor is not a *StateProcessor")
		return
	}
	p.viction.SetLendingEngine(engine)
	log.Info("[NativeLending] Engine installed on state processor")
}

// UpdateValidators elects the next epoch's validators when header is a gap block.
// It reads stateDB, the block's own post-state, never the chain heads, and stages
// the election as that block's snapshot into w, the batch holding the block itself,
// so block and election persist together on every path that writes block state.
// Call publish after w is written. Non-gap blocks stage nothing.
func (bc *BlockChain) UpdateValidators(header *types.Header, stateDB *state.StateDB, w ethdb.KeyValueWriter) (publish func(), err error) {
	posvConfig := bc.chainConfig.Posv
	if posvConfig == nil || (header.Number.Uint64()+posvConfig.Gap)%posvConfig.Epoch != 0 {
		return func() {}, nil
	}
	engine, ok := bc.Engine().(*posv.Posv)
	if !ok {
		return nil, ErrPosvRequired
	}
	log.Info("[Blockchain] Preparing new validators list for next epoch.")

	contractAddress := bc.chainConfig.Viction.ValidatorContract
	if contractAddress == (common.Address{}) {
		return nil, ErrNoValidatorContract
	}
	candidates := stateDB.VicGetCandidates(contractAddress)

	var validators []posv.ValidatorInfo
	for _, candidate := range candidates {
		if candidate.IsZero() {
			continue
		}
		_, cap := stateDB.VicGetValidatorInfo(contractAddress, candidate)
		validators = append(validators, posv.ValidatorInfo{Address: candidate, Capacity: cap})
	}
	// A failed read returns zero, which drops a candidate or ranks it last, so check before
	// ErrNoValidators and before staging: a partial read must not become the election.
	if err := stateDB.VicReadError(contractAddress); err != nil {
		return nil, fmt.Errorf("failed to read validators of gap block #%v (hash %x, root %x) from local state: %w", header.Number, header.Hash(), header.Root, err)
	}
	if len(validators) == 0 {
		return nil, fmt.Errorf("%w at gap block #%v (hash %x)", ErrNoValidators, header.Number, header.Hash())
	}

	if bc.Config().IsAtlas(header.Number) {
		sort.SliceStable(validators, func(i, j int) bool {
			return validators[i].Capacity.Cmp(validators[j].Capacity) >= 0
		})
	} else {
		sortlgc.Slice(validators, func(i, j int) bool {
			return validators[i].Capacity.Cmp(validators[j].Capacity) >= 0
		})
	}

	count := len(validators)
	if max := int(bc.chainConfig.Viction.ValidatorMaxCount); count > max {
		count = max
	}
	vs := make([]common.Address, 0, count)
	for _, v := range validators[:count] {
		vs = append(vs, v.Address)
	}
	publish, err = engine.StageCheckpointSigners(bc, header, vs, w)
	if err != nil {
		return nil, err
	}
	if err := posv.WriteElection(w, header.Hash(), vs); err != nil {
		return nil, err
	}
	log.Info("[Blockchain] Updated validators list for next epoch", "number", header.Number, "hash", header.Hash(), "signers", len(vs))
	return publish, nil
}

var (
	// ErrReplayStateUnavailable reports that a PoSV block cannot be executed because no
	// ancestor on its path has the state and checkpoint evidence to start from, or a
	// checkpoint's parent state is missing. It is missing local data, not an invalid block.
	ErrReplayStateUnavailable = fmt.Errorf("posv: no usable ancestor state to execute from: %w", posv.ErrCheckpointDataUnavailable)

	// ErrUnacceptedBase rejects a block written outside import whose parent's latest checkpoint
	// is not accepted: the parent's state is not trusted until an import replays that base.
	ErrUnacceptedBase = errors.New("posv: parent's checkpoint base not accepted")

	// errCheckpointNotAccepted rejects a reorg onto a checkpoint that was never validated.
	errCheckpointNotAccepted = errors.New("posv: reorg onto a checkpoint without validation record")
)

const posvCheckpointCacheSize = 256

// posvCheckpoints holds in-memory checkpoint results. Both are facts about a hash and never
// turn false, so they need no invalidation.
type posvCheckpoints struct {
	validated *lru.Cache // passed VerifyCheckpoint, record not yet written
	accepted  *lru.Cache // positive posvCheckpointAccepted results
}

func newPosvCheckpoints() posvCheckpoints {
	validated, _ := lru.New(posvCheckpointCacheSize)
	accepted, _ := lru.New(posvCheckpointCacheSize)
	return posvCheckpoints{validated: validated, accepted: accepted}
}

// posvEngine returns the PoSV engine, or nil when checkpoints are not validated at import.
func (bc *BlockChain) posvEngine() *posv.Posv {
	engine, _ := bc.engine.(*posv.Posv)
	return engine
}

func (bc *BlockChain) posvIsCheckpoint(number uint64) bool {
	return bc.chainConfig.Posv != nil && number > 0 && number%bc.chainConfig.Posv.Epoch == 0
}

// posvVerifyHeadersForImport verifies the headers of a batch insertChain executes. PoSV defers
// the checkpoint fields that need the parent state to posvValidateCheckpoint at import,
// which runs against the actual parent state and cannot stall on the head.
func (bc *BlockChain) posvVerifyHeadersForImport(headers []*types.Header, seals []bool) (chan<- struct{}, <-chan error) {
	if engine := bc.posvEngine(); engine != nil {
		return engine.VerifyHeadersForImport(bc, headers, seals)
	}
	return bc.engine.VerifyHeaders(bc, headers, seals)
}

// posvValidateCheckpoint checks a checkpoint's header fields against statedb, the untouched
// post-state of its parent, and marks it validated for the block writer.
// Other blocks pass.
func (bc *BlockChain) posvValidateCheckpoint(header *types.Header, statedb *state.StateDB) error {
	engine := bc.posvEngine()
	if engine == nil || !bc.posvIsCheckpoint(header.Number.Uint64()) {
		return nil
	}
	if err := bc.posvRecordGapElection(header); err != nil {
		return err
	}
	if err := engine.VerifyCheckpoint(bc, header, statedb); err != nil {
		return err
	}
	bc.posvCheckpoints.validated.Add(header.Hash(), struct{}{})
	return nil
}

// posvValidateCheckpointWrite validates, before it is written, a checkpoint that import did
// not validate: the miner writes its own blocks without PreBlockProcess.
func (bc *BlockChain) posvValidateCheckpointWrite(block *types.Block) error {
	if bc.posvEngine() == nil || !bc.posvIsCheckpoint(block.NumberU64()) || bc.posvCheckpoints.validated.Contains(block.Hash()) {
		return nil
	}
	parent := bc.GetHeader(block.ParentHash(), block.NumberU64()-1)
	if parent == nil {
		return consensus.ErrUnknownAncestor
	}
	statedb, err := bc.StateAt(parent.Root)
	if err != nil {
		return fmt.Errorf("%w: checkpoint #%d parent state: %v", ErrReplayStateUnavailable, block.NumberU64(), err)
	}
	return bc.posvValidateCheckpoint(block.Header(), statedb)
}

// posvCheckWriteBase refuses a block written by WriteBlockWithState (the miner) on a parent
// posvNeedsReplay rejects. Import checks the parent in ValidateBody instead.
func (bc *BlockChain) posvCheckWriteBase(block *types.Block) error {
	if bc.posvEngine() == nil || !bc.posvNeedsReplay(block.ParentHash(), block.NumberU64()-1) {
		return nil
	}
	return fmt.Errorf("%w: #%d parent %x", ErrUnacceptedBase, block.NumberU64(), block.ParentHash())
}

// posvReportable reports whether a block that failed import is bad, not only unverifiable
// from local data, so it may be stored as a bad block.
func posvReportable(err error) bool {
	return !errors.Is(err, posv.ErrCheckpointDataUnavailable)
}

// posvRecordCheckpoint persists the validation record of a checkpoint validated by
// posvValidateCheckpoint. Call it only after the checkpoint's state was committed: a
// record then means the checkpoint was executed on a parent posvNeedsReplay accepted
// (ValidateBody on import, posvCheckWriteBase on WriteBlockWithState).
func (bc *BlockChain) posvRecordCheckpoint(block *types.Block) error {
	hash := block.Hash()
	if !bc.posvCheckpoints.validated.Contains(hash) {
		return nil
	}
	bc.posvCheckpoints.validated.Remove(hash)
	if err := posv.WriteCheckpointValidated(bc.db, hash); err != nil {
		return err
	}
	bc.posvCheckpoints.accepted.Add(hash, struct{}{})
	return nil
}

// posvRecordTrustAnchor trusts the ancestry of a committed fast-sync pivot: its
// checkpoints were never executed here, so they have no validation records.
func (bc *BlockChain) posvRecordTrustAnchor(hash common.Hash) error {
	if bc.posvEngine() == nil {
		return nil
	}
	return posv.WriteTrustAnchor(bc.db, hash)
}

// posvKnownCanonical reports whether block is the full head or one of its ancestors. A replay that
// re-executes canonical blocks must not move the head back to one of them. Head
// ancestry, not the canonical number index, decides: after a header-only reorg the index
// can point at a block off the full head's branch, which must still be reorged onto.
func (bc *BlockChain) posvKnownCanonical(block *types.Block) bool {
	head := bc.CurrentBlock()
	if bc.posvEngine() == nil || block.NumberU64() > head.NumberU64() {
		return false
	}
	if block.NumberU64() == head.NumberU64() {
		return block.Hash() == head.Hash()
	}
	distance := head.NumberU64() - block.NumberU64()
	maxNonCanonical := distance
	ancestor, _ := bc.GetAncestor(head.Hash(), head.NumberU64(), distance, &maxNonCanonical)
	return ancestor == block.Hash()
}

// posvRecordElection records the election of gap block header from its own state when import
// did not execute it, as UpdateValidators does on execution: an empty gap block keeps its
// parent's state root, so it can be stored without state and later found with state. An
// election already recorded is kept. A failure to read the state is missing local data, not
// a bad block.
func (bc *BlockChain) posvRecordElection(header *types.Header) error {
	posvConfig := bc.chainConfig.Posv
	if posvConfig == nil || !bc.chainConfig.IsViction() || bc.posvEngine() == nil ||
		(header.Number.Uint64()+posvConfig.Gap)%posvConfig.Epoch != 0 || posv.HasElection(bc.db, header.Hash()) {
		return nil
	}
	statedb, err := bc.StateAt(header.Root)
	if err != nil {
		return fmt.Errorf("%w: gap block #%d state: %v", posv.ErrCheckpointDataUnavailable, header.Number, err)
	}
	batch := bc.db.NewBatch()
	publish, err := bc.UpdateValidators(header, statedb, batch)
	if err != nil {
		// No candidates is what the state holds, not missing data.
		if errors.Is(err, ErrNoValidators) {
			return err
		}
		return fmt.Errorf("%w: %v", posv.ErrCheckpointDataUnavailable, err)
	}
	if err := batch.Write(); err != nil {
		return err
	}
	publish()
	return nil
}

// posvRecordGapElection records the election of the gap block on checkpoint's own path, found
// as verifyValidators finds it, before the checkpoint is verified. Import never visits that gap block when it executes a block on a
// stored descendant whose root exists. Without the gap block's state, or when the gap block
// must still be executed, the verifier falls back as before.
func (bc *BlockChain) posvRecordGapElection(checkpoint *types.Header) error {
	gap := posv.NewAncestry(bc, checkpoint, nil).GetHeaderByNumber(checkpoint.Number.Uint64() - bc.chainConfig.Posv.Gap)
	if gap == nil || !bc.HasState(gap.Root) || bc.posvNeedsReplay(gap.Hash(), gap.Number.Uint64()) {
		return nil
	}
	return bc.posvRecordElection(gap)
}

// posvNeedsReplay reports whether a stored PoSV block, whose body and state exist, must
// still be executed before it is skipped as known or its state is used as a parent:
//   - it has no receipts, so it was stored without execution or lost them. Its state can
//     exist all the same: an empty or 0x92-only block keeps its parent's root;
//   - the latest checkpoint at or below it on its own path is not accepted:
//     its state is trusted only if that checkpoint was validated against its parent's state.
func (bc *BlockChain) posvNeedsReplay(hash common.Hash, number uint64) bool {
	return bc.posvExecutesStored() &&
		(!rawdb.HasReceipts(bc.db, hash, number) || !bc.posvLatestCheckpointAccepted(hash, number))
}

// posvExecutesStored reports whether a block stored without execution is always executed
// before it is used (posvNeedsReplay). insertSideChain can then store any block: it needs no
// ghost-state check, which also refuses honest branches, and takes the whole batch, even the
// known and executable blocks after a pruned one, which would end it early.
func (bc *BlockChain) posvExecutesStored() bool {
	return bc.chainConfig.Posv != nil && bc.chainConfig.IsViction()
}

// posvStoresSideBlock reports whether insertSideChain goes on with a block whose body check
// returned err, besides consensus.ErrPrunedAncestor.
func (bc *BlockChain) posvStoresSideBlock(err error) bool {
	return bc.posvExecutesStored() && (err == nil || errors.Is(err, ErrKnownBlock))
}

// posvKnownWithReceipts reports whether a PoSV block skipped as known already has its
// receipts. ValidateBody only skips a PoSV block when it has them
// (posvNeedsReplay, same chain gate), so the receipt-less case upstream reports cannot
// happen there. Other chains report false and keep upstream's error.
func (bc *BlockChain) posvKnownWithReceipts(block *types.Block) bool {
	return bc.chainConfig.Posv != nil && bc.chainConfig.IsViction() && rawdb.HasReceipts(bc.db, block.Hash(), block.NumberU64())
}

// posvReplaysHead reports whether block is the PoSV head itself, executed again by a
// replay restoring its receipts: it stays canonical, without the equal-TD coin flip
// or a reorg onto itself. Other chains report false and keep upstream's choice.
func (bc *BlockChain) posvReplaysHead(block, head *types.Block) bool {
	return bc.chainConfig.Posv != nil && bc.chainConfig.IsViction() && block.Hash() == head.Hash()
}

// posvLatestCheckpointAccepted reports whether the latest checkpoint at or below block
// hash, looked up on the block's own path, is accepted.
func (bc *BlockChain) posvLatestCheckpointAccepted(hash common.Hash, number uint64) bool {
	if bc.posvEngine() == nil {
		return true
	}
	checkpointNumber := number - number%bc.chainConfig.Posv.Epoch
	checkpointHash := hash
	if distance := number - checkpointNumber; distance > 0 {
		// Walk the block's own path: GetAncestor uses canonical lookups only once it reaches the canonical chain.
		maxNonCanonical := distance
		if checkpointHash, _ = bc.GetAncestor(hash, number, distance, &maxNonCanonical); checkpointHash == (common.Hash{}) {
			return false
		}
	}
	return bc.posvCheckpointAccepted(checkpointHash, checkpointNumber)
}

// posvCheckpointAccepted reports whether checkpoint hash may serve as validated: it has a
// validation record for the current ruleset, lies on a trust anchor's ancestry, or is genesis.
func (bc *BlockChain) posvCheckpointAccepted(hash common.Hash, number uint64) bool {
	if number == 0 || bc.posvCheckpoints.accepted.Contains(hash) {
		return true
	}
	if posv.HasCheckpointValidated(bc.db, hash) {
		// Only records are cached: they belong to the hash and never turn false, while
		// anchor coverage ends when the anchor's header is rewound away.
		bc.posvCheckpoints.accepted.Add(hash, struct{}{})
		return true
	}
	return bc.posvAnchored(hash, number)
}

// posvAnchored reports whether block hash is a trust anchor (fast-sync pivot or
// compatibility anchor) or one of its ancestors. An anchor whose header is gone covers nothing.
func (bc *BlockChain) posvAnchored(hash common.Hash, number uint64) bool {
	if anchor, ok := posv.ReadTrustAnchor(bc.db); ok {
		if header := bc.GetHeaderByHash(anchor); header != nil && bc.posvIsAncestor(anchor, header.Number.Uint64(), hash, number) {
			return true
		}
	}
	if anchor, anchorNumber, ok := posv.ReadCompatAnchor(bc.db); ok && bc.HasHeader(anchor, anchorNumber) {
		return bc.posvIsAncestor(anchor, anchorNumber, hash, number)
	}
	return false
}

// posvIsAncestor reports whether block hash is block anchor or one of its ancestors.
func (bc *BlockChain) posvIsAncestor(anchor common.Hash, anchorNumber uint64, hash common.Hash, number uint64) bool {
	if anchorNumber < number {
		return false
	}
	distance := anchorNumber - number
	if distance == 0 {
		return anchor == hash
	}
	maxNonCanonical := distance
	ancestor, _ := bc.GetAncestor(anchor, anchorNumber, distance, &maxNonCanonical)
	return ancestor == hash
}

// posvLowerAnchors runs before a rewind to target: each trust anchor above target whose block
// is canonical moves down to the canonical block at target, its ancestor, so the history the
// rewind keeps stays trusted. Trust only shrinks: no anchor is raised or created.
func (bc *BlockChain) posvLowerAnchors(target uint64) error {
	if bc.posvEngine() == nil {
		return nil
	}
	targetHash := rawdb.ReadCanonicalHash(bc.db, target)
	if targetHash == (common.Hash{}) {
		return nil
	}
	above := func(hash common.Hash, number uint64) bool {
		return number > target && rawdb.ReadCanonicalHash(bc.db, number) == hash
	}
	batch := bc.db.NewBatch()
	if anchor, ok := posv.ReadTrustAnchor(bc.db); ok {
		if number := rawdb.ReadHeaderNumber(bc.db, anchor); number != nil && above(anchor, *number) {
			if err := posv.WriteTrustAnchor(batch, targetHash); err != nil {
				return err
			}
		}
	}
	if anchor, number, ok := posv.ReadCompatAnchor(bc.db); ok && above(anchor, number) {
		if err := posv.WriteCompatAnchor(batch, targetHash, target); err != nil {
			return err
		}
	}
	return batch.Write()
}

// posvInitValidationSchema runs at startup on the repaired head. A datadir without the
// validation-schema mark was written by a binary that kept no checkpoint records; its full
// head H becomes the compatibility anchor, so the chain it accepted is not replayed.
// The anchor trusts, without re-verification, every checkpoint on H's own ancestry as the old
// binary accepted it (checked against the head state, or not at all), for as long as the
// anchor's header is stored; a rewind moves it down to the new head. It trusts no side-branch
// checkpoint and nothing above H. No per-block records are written. The mark is permanent:
// a fresh datadir only gets the mark, and a marked datadir is anchored again only by
// posvAnchorUnrecordedHead.
func (bc *BlockChain) posvInitValidationSchema() error {
	if bc.chainConfig.Posv == nil || !bc.chainConfig.IsViction() || bc.posvEngine() == nil {
		return nil
	}
	if posv.HasValidationSchema(bc.db) {
		return bc.posvAnchorUnrecordedHead()
	}
	batch := bc.db.NewBatch()
	if head := bc.CurrentBlock(); head.NumberU64() > 0 {
		log.Warn("[Blockchain] Trusting checkpoints of a datadir without validation records", "anchor", head.NumberU64(), "hash", head.Hash())
		if err := posv.WriteCompatAnchor(batch, head.Hash(), head.NumberU64()); err != nil {
			return err
		}
	}
	if err := posv.WriteValidationSchema(batch); err != nil {
		return err
	}
	return batch.Write()
}

// posvAnchorUnrecordedHead runs at startup on a marked datadir. When the head's latest
// checkpoints have no record under any ruleset and the first checkpoint below them is
// accepted, the head becomes the compatibility anchor, as on the first upgrade. Such
// checkpoints were accepted without a record by an older binary (a downgrade, then an
// upgrade again), or were covered by a compatibility anchor whose header is gone (a rewind
// on a side branch): either way they were trusted before, so trust does not widen. Without
// the anchor the miner would refuse every block until a peer block replays the base. A
// record of an older ruleset stops the walk, so a ruleset bump still replays. The new anchor
// replaces any earlier compatibility anchor: a branch that is not an ancestor of the head
// loses that coverage and is replayed if it becomes canonical again, so trust only shrinks.
func (bc *BlockChain) posvAnchorUnrecordedHead() error {
	head := bc.CurrentBlock()
	epoch := bc.chainConfig.Posv.Epoch
	number := head.NumberU64()
	checkpointNumber := number - number%epoch
	checkpointHash := head.Hash()
	if distance := number - checkpointNumber; distance > 0 {
		maxNonCanonical := distance
		checkpointHash, _ = bc.GetAncestor(head.Hash(), number, distance, &maxNonCanonical)
	}
	unrecorded := 0
	for checkpointHash != (common.Hash{}) && !bc.posvCheckpointAccepted(checkpointHash, checkpointNumber) {
		if posv.HasCheckpointRecord(bc.db, checkpointHash) {
			return nil // record of an older ruleset: replay
		}
		unrecorded++
		maxNonCanonical := epoch
		checkpointHash, _ = bc.GetAncestor(checkpointHash, checkpointNumber, epoch, &maxNonCanonical)
		checkpointNumber -= epoch
	}
	if unrecorded == 0 || checkpointHash == (common.Hash{}) {
		return nil
	}
	log.Warn("[Blockchain] Trusting checkpoints written without validation records", "anchor", number, "hash", head.Hash(), "unrecorded", unrecorded, "accepted", checkpointNumber)
	return posv.WriteCompatAnchor(bc.db, head.Hash(), number)
}

// posvCheckReorgSegment refuses to make a chain segment canonical if one of its checkpoints
// is not accepted, so no head change can skip the import-time checkpoint check.
func (bc *BlockChain) posvCheckReorgSegment(newChain types.Blocks) error {
	if bc.chainConfig.Posv == nil || !bc.chainConfig.IsViction() || bc.posvEngine() == nil {
		return nil
	}
	for _, block := range newChain {
		if bc.posvIsCheckpoint(block.NumberU64()) && !bc.posvCheckpointAccepted(block.Hash(), block.NumberU64()) {
			return fmt.Errorf("%w: #%d %x", errCheckpointNotAccepted, block.NumberU64(), block.Hash())
		}
	}
	return nil
}

// posvReplayStartError returns the error for a side-chain replay whose walk back found no
// ancestor to execute from: missing local data on PoSV chains, not a bad block.
func (bc *BlockChain) posvReplayStartError() error {
	if bc.posvEngine() == nil {
		return errors.New("missing parent")
	}
	return ErrReplayStateUnavailable
}

// Check if two blocks are same path. Assume block 1 is ahead block 2.
func (bc *BlockChain) AreTwoBlockSamePath(bh1 common.Hash, bh2 common.Hash) bool {
	h1 := bc.GetHeaderByHash(bh1)
	h2 := bc.GetHeaderByHash(bh2)
	if h1 == nil || h2 == nil {
		return false
	}
	toLevel := h2.Number.Uint64()
	hash1 := bh1

	for h1.Number.Uint64() > toLevel {
		hash1 = h1.ParentHash
		h1 = bc.GetHeaderByHash(hash1)
		if h1 == nil {
			return false
		}
	}

	return hash1 == bh2
}

// Commit native trading/lending trie nodes for the given block to their LevelDB backing stores.
func (bc *BlockChain) commitNativeExchangeState(block *types.Block) error {
	if bc.cacheConfig.TrieDirtyDisabled {
		if err := bc.commitNativeTrie(bc.tradingTrieAccess(), block); err != nil {
			return err
		}
		return bc.commitNativeTrie(bc.lendingTrieAccess(), block)
	}
	if err := bc.commitNativeTrieDeferred(bc.tradingTrieAccess(), block); err != nil {
		return err
	}
	return bc.commitNativeTrieDeferred(bc.lendingTrieAccess(), block)
}

// Flush any in-memory trading/lending trie roots not yet committed to LevelDB.
func (bc *BlockChain) stopViction() {
	bc.flushNativeTrieGCCache(bc.tradingTrieAccess())
	bc.flushNativeTrieGCCache(bc.lendingTrieAccess())
}
