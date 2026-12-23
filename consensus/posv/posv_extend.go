// Copyright 2017 The go-ethereum Authors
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

package posv

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/params"
	lru "github.com/hashicorp/golang-lru"
)

const (
	attestorHeaderItemLength = 4
)

var (
	errCannotGetCheckpointHeader = errors.New("cannot get checkpoint header")

	errEmptyValidators = errors.New("validators is empty")

	errInvalidAttestor = errors.New("invalid attestor")

	errInvalidCheckpointPenalties = errors.New("invalid penalty list on checkpoint block")

	errInvalidCheckpointValidators = errors.New("invalid validator list on checkpoint block")

	errInvalidCheckpointNewAttestors = errors.New("invalid new attestors on checkpoint block")

	errNilHeader = errors.New("header is nil")

	// ErrNoAttestorSignature is returned if a block's attestor signature is missing.
	ErrNoAttestorSignature = errors.New("no attestor signature in header")

	// ErrCheckpointDataUnavailable is returned when a checkpoint's validators can neither be
	// confirmed nor refuted from local data. It reports missing data, not an invalid block.
	ErrCheckpointDataUnavailable = errors.New("posv: checkpoint validation data unavailable")

	errNoBackend = errors.New("backend reference is not available")

	errNoChainReader = errors.New("chain reader is not available")
)

// EpochReward stores number of sign made by each validator and rewards for
// all stakeholders (validators and voters) in an epoch.
type EpochReward struct {
	Rewards            map[common.Address]map[common.Address]*big.Int `json:"rewards"`
	ValidatorRewards   map[common.Address]*ValidatorReward            `json:"signers"`
	StakeholderRewards map[common.Address]*big.Int                    `json:"-"`
}

// ValidatorReward stores the rewards of a validator.
type ValidatorReward struct {
	Sign   uint64   `json:"sign"`
	Reward *big.Int `json:"reward"`
}

// ValidatorInfo stores basic information about a validator.
type ValidatorInfo struct {
	Address  common.Address `json:"address"`
	Capacity *big.Int       `json:"capacity"`
	Owner    common.Address `json:"owner"`
}

type PosvBackend interface {
	// Get attestors from list of validators.
	PosvGetAttestors(
		header *types.Header, validators []common.Address,
		victionConfig *params.VictionConfig, statedb *state.StateDB, // nil: post-state of header's parent
	) ([]int64, error)

	// Get creator-attestor pairs from the state.
	PosvGetCreatorAttestorPairs(
		header, checkpointHeader *types.Header,
		config *params.ChainConfig, posvConfig *params.PosvConfig, victionConfig *params.VictionConfig,
	) (map[common.Address]common.Address, uint64, error)

	// Calculate rewards at the end of each epoch.
	PosvGetEpochRewards(
		header *types.Header,
		config *params.ChainConfig, posvConfig *params.PosvConfig, victionConfig *params.VictionConfig,
		chainReader consensus.ChainReader, state *state.StateDB, logger log.Logger,
	) (*EpochReward, error)

	// Add balance rewards to the state.
	PosvDistributeEpochRewards(
		header *types.Header, epochReward *EpochReward,
		state *state.StateDB,
	) error

	// Penalize validators for creating bad block or not creating block at all.
	PosvGetPenalties(
		header *types.Header, validators []common.Address,
		config *params.ChainConfig, posvConfig *params.PosvConfig, victionConfig *params.VictionConfig,
		chainReader consensus.ChainReader, statedb *state.StateDB, // nil: post-state of header's parent
	) ([]common.Address, error)

	// Get eligble validators from the state.
	PosvGetValidators(
		header *types.Header,
		config *params.ChainConfig, victionConfig *params.VictionConfig,
		chainReader consensus.ChainReader,
	) ([]common.Address, error)
}

// Check that header is sealed by a creator authorized at its height. Same check as the
// header verification, without the timestamp and attestor checks.
func (c *Posv) VerifyCreator(chain consensus.ChainHeaderReader, header *types.Header) error {
	number := header.Number.Uint64()
	if number == 0 {
		return errUnknownBlock
	}
	checkpointHeader := GetCheckpointHeader(c.config, header, nil, chain)
	if checkpointHeader == nil {
		return errCannotGetCheckpointHeader
	}
	validators := ExtractValidatorsFromCheckpointHeader(checkpointHeader)
	parent := chain.GetHeader(header.ParentHash, number-1)
	if parent == nil {
		return consensus.ErrUnknownAncestor
	}
	prevCheckpointHeader := GetCheckpointHeader(c.config, parent, nil, chain)
	if prevCheckpointHeader == nil {
		return errCannotGetCheckpointHeader
	}
	prevValidators := ExtractValidatorsFromCheckpointHeader(prevCheckpointHeader)
	creator, err := Ecrecover(header, c.signatures)
	if err != nil {
		return err
	}
	if !isAuthorizedCreator(validators, prevValidators, creator) {
		return errUnauthorizedSigner
	}
	return nil
}

// Check whether creator may seal a block: a validator of the checkpoint of its parent's
// epoch, which seals the blocks up to and including the next checkpoint, or of its own
// checkpoint, the list a checkpoint block carries. Both lists are after penalties, unlike
// the snapshot's signers (the elected set), so a penalized validator may not seal.
func isAuthorizedCreator(validators, prevValidators []common.Address, creator common.Address) bool {
	return common.IndexOf(prevValidators, creator) != -1 || common.IndexOf(validators, creator) != -1
}

// Return Ethereum address recovered from the signature in header's Attestor field.
func (c *Posv) Attestor(header *types.Header) (common.Address, error) {
	return Ecrecover2(header, c.attestSignatures)
}

// GetSnapshot returns the snapshot for the given block, exposing the full set validators regardless of penalty status.
func (c *Posv) GetSnapshot(chain consensus.ChainHeaderReader, header *types.Header) (*Snapshot, error) {
	return c.snapshot(chain, header.Number.Uint64(), header.Hash(), nil)
}

// Check if the give signer is assigned to create new block.
func (c *Posv) IsMyTurn(signer common.Address, parent *types.Header, validators []common.Address) (bool, int, int, int, error) {
	validatorsCount := len(validators)
	if validatorsCount == 0 {
		return false, -1, -1, 0, errEmptyValidators
	}

	parentIndex := -1
	if parent.Number.Uint64() > 0 {
		parentCreator, err := c.Author(parent)
		if err != nil {
			return false, 0, 0, 0, err
		}
		parentIndex = common.IndexOf(validators, parentCreator)
	}
	currentIndex := common.IndexOf(validators, signer)

	inturn := (parentIndex+1)%validatorsCount == currentIndex
	return inturn, currentIndex, parentIndex, validatorsCount, nil
}

// Update validators list in snapshot.
func (c *Posv) SetCheckpointSigners(chain consensus.ChainReader, header *types.Header, vs []common.Address) error {
	publish, err := c.StageCheckpointSigners(chain, header, vs, c.db)
	if err != nil {
		return err
	}
	publish()
	return nil
}

// StageCheckpointSigners writes the gap snapshot of header, with vs as SignersNext, into w.
// header need not be in the database yet. Call publish only after w is persisted,
// so memory never holds an election missing on disk.
func (c *Posv) StageCheckpointSigners(chain consensus.ChainHeaderReader, header *types.Header, vs []common.Address, w ethdb.KeyValueWriter) (publish func(), err error) {
	snap, err := c.snapshot(chain, header.Number.Uint64(), header.Hash(), []*types.Header{header})
	if err != nil {
		return nil, err
	}
	// Work on copy: snap may be cached instance shared with other readers.
	snap = snap.copy()
	validators := make(map[common.Address]struct{})
	for _, a := range vs {
		validators[a] = struct{}{}
	}
	snap.SignersNext = validators
	if err = snap.store(w); err != nil {
		return nil, err
	}
	return func() {
		c.recents.Add(snap.Hash, snap)
		log.Info("[PoSV] Stored gap snapshot to disk.", "number", snap.Number, "hash", snap.Hash, "signers", len(vs))
	}, nil
}

func electionKey(hash common.Hash) []byte {
	return append([]byte("posv-election-"), hash[:]...)
}

// WriteElection records vs, the validators elected from the post-state of gap block hash, into w.
// Unlike the gap snapshot, which older versions also wrote from whichever state was at head,
// this record is written only by core.UpdateValidators after reading the election without error.
func WriteElection(w ethdb.KeyValueWriter, hash common.Hash, vs []common.Address) error {
	blob, err := json.Marshal(vs)
	if err != nil {
		return err
	}
	return w.Put(electionKey(hash), blob)
}

// HasElection reports whether WriteElection recorded the election of gap block hash.
func HasElection(db ethdb.KeyValueReader, hash common.Hash) bool {
	ok, err := db.Has(electionKey(hash))
	return err == nil && ok
}

// ReadElection returns the validators recorded by WriteElection for gap block hash, in election order.
func ReadElection(db ethdb.KeyValueReader, hash common.Hash) ([]common.Address, error) {
	blob, err := db.Get(electionKey(hash))
	if err != nil {
		return nil, err
	}
	var vs []common.Address
	if err := json.Unmarshal(blob, &vs); err != nil {
		return nil, err
	}
	return vs, nil
}

// CheckpointRuleset identifies the checks VerifyCheckpoint runs. Bump it when they change,
// so records written under the old rules count as absent and those checkpoints are replayed.
const CheckpointRuleset = 1

func checkpointValidKey(hash common.Hash) []byte {
	return append([]byte("posv-checkpoint-valid-"), hash[:]...)
}

// WriteCheckpointValidated records that checkpoint hash passed VerifyCheckpoint under
// CheckpointRuleset against its parent's state. Write it only after the checkpoint's
// own state was committed.
func WriteCheckpointValidated(w ethdb.KeyValueWriter, hash common.Hash) error {
	return w.Put(checkpointValidKey(hash), []byte{CheckpointRuleset})
}

// HasCheckpointValidated reports whether checkpoint hash has a record written under the
// current CheckpointRuleset.
func HasCheckpointValidated(db ethdb.KeyValueReader, hash common.Hash) bool {
	blob, err := db.Get(checkpointValidKey(hash))
	return err == nil && len(blob) == 1 && blob[0] == CheckpointRuleset
}

// HasCheckpointRecord reports whether checkpoint hash has a record under any ruleset. A
// checkpoint without one was written by a binary that keeps no checkpoint records. A read
// error counts as a record, so it never makes a checkpoint look unrecorded and trusted.
func HasCheckpointRecord(db ethdb.KeyValueReader, hash common.Hash) bool {
	ok, err := db.Has(checkpointValidKey(hash))
	return err != nil || ok
}

var trustAnchorKey = []byte("posv-trust-anchor")

// WriteTrustAnchor records hash as the block whose ancestry is trusted without checkpoint
// records, such as a committed fast-sync pivot. It replaces any earlier anchor.
func WriteTrustAnchor(w ethdb.KeyValueWriter, hash common.Hash) error {
	return w.Put(trustAnchorKey, hash[:])
}

// ReadTrustAnchor returns the hash recorded by WriteTrustAnchor, if any.
func ReadTrustAnchor(db ethdb.KeyValueReader) (common.Hash, bool) {
	blob, err := db.Get(trustAnchorKey)
	if err != nil || len(blob) != common.HashLength {
		return common.Hash{}, false
	}
	return common.BytesToHash(blob), true
}

var compatAnchorKey = []byte("posv-trust-anchor-compat")

// WriteCompatAnchor records block (hash, number) as the compatibility anchor: the full head
// of a datadir written by a binary without checkpoint records, whose ancestry is trusted.
func WriteCompatAnchor(w ethdb.KeyValueWriter, hash common.Hash, number uint64) error {
	blob := make([]byte, common.HashLength+8)
	copy(blob, hash[:])
	binary.BigEndian.PutUint64(blob[common.HashLength:], number)
	return w.Put(compatAnchorKey, blob)
}

// ReadCompatAnchor returns the block recorded by WriteCompatAnchor, if any.
func ReadCompatAnchor(db ethdb.KeyValueReader) (common.Hash, uint64, bool) {
	blob, err := db.Get(compatAnchorKey)
	if err != nil || len(blob) != common.HashLength+8 {
		return common.Hash{}, 0, false
	}
	return common.BytesToHash(blob[:common.HashLength]), binary.BigEndian.Uint64(blob[common.HashLength:]), true
}

var validationSchemaKey = []byte("posv-validation-schema")

// WriteValidationSchema marks the datadir as written by a binary that records checkpoint
// validations. A datadir without the mark predates them.
func WriteValidationSchema(w ethdb.KeyValueWriter) error {
	return w.Put(validationSchemaKey, []byte{1})
}

// HasValidationSchema reports whether WriteValidationSchema ran on this datadir.
func HasValidationSchema(db ethdb.KeyValueReader) bool {
	ok, err := db.Has(validationSchemaKey)
	return err == nil && ok
}

// Return difficulty of newly created block based on the validator creates the block.
func (c *Posv) calcDifficulty(validator common.Address, parent *types.Header, validators []common.Address) *big.Int {
	_, currentIndex, parentIndex, validatorCount, err := c.IsMyTurn(validator, parent, validators)
	if err == nil {
		distance := common.CircularDistance(currentIndex, parentIndex, validatorCount)
		return big.NewInt(int64(validatorCount - distance + 1))
	}
	return big.NewInt(int64(validatorCount + currentIndex - parentIndex))
}

// Check if the signer is the assigned attestor of its own block. Blocks of the
// first epoch need no attestor.
func (c *Posv) isOwnAttestor(chain consensus.ChainHeaderReader, header *types.Header, signer common.Address) bool {
	number := header.Number.Uint64()
	if number <= c.config.Epoch || c.backend == nil {
		return false
	}
	checkpointHeader := GetCheckpointHeader(c.config, header, nil, chain)
	if checkpointHeader == nil {
		return false
	}
	config := chain.Config()
	pairs, _, err := c.backend.PosvGetCreatorAttestorPairs(header, checkpointHeader, config, c.config, config.Viction)
	if err != nil {
		log.Warn("[PoSV] Cannot get creator-attestor pairs to self-attest", "number", number, "err", err)
		return false
	}
	return pairs[signer] == signer
}

// Decode bytes with format of Block.Attestors into list of attestor numbers.
func DecodeAttestorsFromHeader(attestorsBuff []byte) []int64 {
	attestorCount := len(attestorsBuff) / attestorHeaderItemLength
	attestors := make([]int64, attestorCount)
	for i := 0; i < attestorCount; i++ {
		attestorBuff := bytes.Trim(attestorsBuff[i*attestorHeaderItemLength:(i+1)*attestorHeaderItemLength], "\x00")
		attestorNumber, err := strconv.ParseInt(string(attestorBuff), 10, 64)
		if err != nil {
			return []int64{}
		}
		attestors[i] = attestorNumber
	}

	return attestors
}

// Decode bytes with format of Block.Penalties into list of addresses.
func DecodePenaltiesFromHeader(penaltiesBuff []byte) []common.Address {
	addressLengthInt := int(common.AddressLength)
	penaltyCount := len(penaltiesBuff) / addressLengthInt
	penalties := make([]common.Address, penaltyCount)
	for i := 0; i < penaltyCount; i++ {
		penaltyBuff := penaltiesBuff[i*addressLengthInt : (i+1)*addressLengthInt]
		penalties[i] = common.BytesToAddress(penaltyBuff)
	}
	return penalties
}

// Encode list of attestor numbers into bytes following format of Block.Attestors.
func EncodeAttestorsForHeader(attestors []int64) []byte {
	var attestorsBuff []byte
	for _, attestor := range attestors {
		attestorBuff := common.LeftPadBytes([]byte(fmt.Sprintf("%d", attestor)), attestorHeaderItemLength)
		attestorsBuff = append(attestorsBuff, attestorBuff...)
	}
	return attestorsBuff
}

// Encode list of penalized addresses into bytes following format of Block.Penalties.
func EncodePenaltiesForHeader(penalties []common.Address) []byte {
	var penaltiesBuff []byte
	for _, attestor := range penalties {
		penaltiesBuff = append(penaltiesBuff, attestor.Bytes()...)
	}
	return penaltiesBuff
}

// Process block header NewAttestors field of a checkpoint block to return the list of new attestors.
func ExtractAttestorsFromCheckpointHeader(header *types.Header) []int64 {
	if header == nil {
		return []int64{}
	}

	attestors := DecodeAttestorsFromHeader(header.NewAttestors)
	return attestors
}

// Process block header Extra field of a checkpoint block to return the list of new validators.
func ExtractValidatorsFromCheckpointHeader(header *types.Header) []common.Address {
	// An Extra too short for vanity and seal holds no validator list.
	if header == nil || len(header.Extra) < ExtraVanity+ExtraSeal {
		return []common.Address{}
	}

	validators := make([]common.Address, (len(header.Extra)-ExtraVanity-ExtraSeal)/int(common.AddressLength))
	for i := 0; i < len(validators); i++ {
		copy(validators[i][:], header.Extra[ExtraVanity+i*int(common.AddressLength):])
	}

	return validators
}

// Return header of neareast checkpoint block before the given header. If the header is also a checkpoint block, return the header itself.
func GetCheckpointHeader(
	posvConfig *params.PosvConfig,
	header *types.Header, parents []*types.Header,
	chainHReader consensus.ChainHeaderReader,
) *types.Header {
	blockNumber := header.Number.Uint64()
	if blockNumber%posvConfig.Epoch == 0 {
		return header
	}
	return NewAncestry(chainHReader, header, parents).GetHeaderByNumber(blockNumber - (blockNumber % posvConfig.Epoch))
}

// Ancestry finds the headers on the path of a header, which may be a side chain: a block
// is checked against its own ancestors, never against the canonical block of the same
// number. Below the headers it holds, it walks the path with the chain's GetAncestor.
type Ancestry struct {
	chain   consensus.ChainHeaderReader
	header  *types.Header
	parents []*types.Header // headers verified before header in the same batch, if they lead to it
}

// Create the ancestry of header. parents are the contiguous headers verified before header
// in the same batch, oldest first and not stored yet, as the verifier passes them after
// checking the header's parent hash. They are used when they end at header or at its parent
// number, so no header has to be hashed.
func NewAncestry(chain consensus.ChainHeaderReader, header *types.Header, parents []*types.Header) *Ancestry {
	a := &Ancestry{chain: chain, header: header}
	if n := len(parents); n > 0 {
		if last := parents[n-1]; last == header || last.Number.Uint64()+1 == header.Number.Uint64() {
			a.parents = parents
		}
	}
	return a
}

// Return the header with the given number on the path, or nil if it is above the header
// or an ancestor is missing. core.BlockChain, core.HeaderChain and light.LightChain offer
// GetAncestor. A chain without it only knows one chain, so its header of that number is
// returned.
func (a *Ancestry) GetHeaderByNumber(number uint64) *types.Header {
	top := a.header.Number.Uint64()
	if number > top {
		return nil
	}
	if number == top {
		return a.header
	}
	lowest := a.header
	if len(a.parents) > 0 {
		if first := a.parents[0].Number.Uint64(); number >= first {
			return a.parents[number-first]
		}
		lowest = a.parents[0]
	}
	chain, ok := a.chain.(interface {
		GetAncestor(hash common.Hash, number, ancestor uint64, maxNonCanonical *uint64) (common.Hash, uint64)
	})
	if !ok {
		return a.chain.GetHeaderByNumber(number)
	}
	from := lowest.Number.Uint64() - 1 // number of the parent of the lowest header held
	distance := from - number
	maxNonCanonical := distance // no limit: every step may be off the canonical chain
	hash, _ := chain.GetAncestor(lowest.ParentHash, from, distance, &maxNonCanonical)
	if hash == (common.Hash{}) {
		return nil
	}
	return a.chain.GetHeader(hash, number)
}

// Get penalty list from headers for previous epochs, on the path of the block at number.
func GetPenaltiesFromHeaders(
	posvConfig *params.PosvConfig,
	number, epochCount uint64,
	ancestry *Ancestry,
) [][]common.Address {
	results := make([][]common.Address, 0)
	for i := uint64(1); i <= epochCount; i++ {
		if number <= (i * posvConfig.Epoch) {
			continue
		}
		prevCheckpointBlockNumber := number - (i * posvConfig.Epoch)
		prevCheckpointHeader := ancestry.GetHeaderByNumber(prevCheckpointBlockNumber)
		penalties := DecodePenaltiesFromHeader(prevCheckpointHeader.Penalties)
		results = append(results, penalties)
	}
	return results
}

// Ecrecover2 extracts the Ethereum account address from a Attestor header.
func Ecrecover2(header *types.Header, sigcache *lru.ARCCache) (common.Address, error) {
	if header == nil {
		return common.Address{}, errNilHeader
	}

	// If the signature's already cached, return that
	hash := header.Hash()

	// hitrate while straight-forward sync is from 0.5 to 0.65
	if address, known := sigcache.Get(hash); known {
		return address.(common.Address), nil
	}

	// Retrieve the signature from the header extra-data
	if len(header.Attestor) != ExtraSeal {
		return common.Address{}, errMissingSignature
	}
	signature := header.Attestor

	// Recover the public key and the Ethereum address
	pubkey, err := crypto.Ecrecover(SealHash(header).Bytes(), signature)
	if err != nil {
		return common.Address{}, err
	}

	var signer common.Address
	copy(signer[:], crypto.Keccak256(pubkey[1:])[12:])

	sigcache.Add(hash, signer)
	return signer, nil
}
