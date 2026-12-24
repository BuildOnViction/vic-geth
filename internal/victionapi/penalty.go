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

package victionapi

import (
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	lru "github.com/hashicorp/golang-lru"
)

// Return addresses of penaltized validators following default rule based on current block number.
func PenalizeValidatorsDefault(
	header *types.Header,
	config *params.ChainConfig, posvConfig *params.PosvConfig, victionConfig *params.VictionConfig,
	chainReader consensus.ChainReader, blockchain *core.BlockChain, statedb *state.StateDB, // nil: head state
) ([]common.Address, error) {
	if blockchain == nil {
		return nil, fmt.Errorf("penalize/default: blockchain not initialized (block %v)", header.Number)
	}
	// Viction reads signers from the contract in statedb, the post-state of the checkpoint's
	// parent (the head state when nil). This avoids relying on where the BlockSign tx ended up
	// being included.
	if statedb == nil {
		var err error
		if statedb, err = blockchain.State(); err != nil {
			return nil, fmt.Errorf("penalize/default: failed to get head statedb: %w", err)
		}
	}
	number := header.Number.Uint64()
	prevCheckpointBlockNumber := number - posvConfig.Epoch

	// First epoch doesn't have penalty
	if prevCheckpointBlockNumber <= 0 {
		return []common.Address{}, nil
	}

	// Read headers on the checkpoint's own path, which may be a side chain, as statedb is.
	ancestry := posv.NewAncestry(chainReader, header, nil)
	prevCheckpointHeader := ancestry.GetHeaderByNumber(prevCheckpointBlockNumber)
	validators := posv.ExtractValidatorsFromCheckpointHeader(prevCheckpointHeader)
	if len(validators) == 0 {
		return []common.Address{}, nil
	}

	for i := prevCheckpointBlockNumber; i < number; i++ {
		// Only check blocks that can be signed (sign interval) and/or pre-TIP blocks.
		if i%victionConfig.ValidatorSignInterval != 0 && config != nil && config.IsTIP2019(big.NewInt(int64(i))) {
			continue
		}

		h := ancestry.GetHeaderByNumber(i)
		if h == nil {
			continue
		}
		blk := blockchain.GetBlock(h.Hash(), i)
		if blk == nil {
			continue
		}

		signers := statedb.GetSigners(victionConfig.ValidatorBlockSignContract, blk)
		for _, signerAddr := range signers {
			for j, addr := range validators {
				if signerAddr == addr {
					validators = append(validators[:j], validators[j+1:]...)
				}
			}
		}
	}

	return validators, nil
}

// Return addresses of penaltized validators following TIPSigning rule based on current block number.
func PenalizeValidatorsTIPSigning(
	header *types.Header, validators []common.Address,
	config *params.ChainConfig, posvConfig *params.PosvConfig, victionConfig *params.VictionConfig,
	chainReader consensus.ChainReader, blockchain *core.BlockChain, blksigCache *lru.ARCCache,
) ([]common.Address, error) {
	number := header.Number.Uint64()
	prevCheckpointBlockNumber := number - posvConfig.Epoch
	penalties := []common.Address{}

	// First epoch doesn't have penalty
	if prevCheckpointBlockNumber <= 0 {
		return penalties, nil
	}

	// Count number of blocks mined by each validator
	sigCache, _ := lru.NewARC(int(posvConfig.Epoch))
	epochBlockHashes := make([]common.Hash, posvConfig.Epoch)
	blockMiningCounts := map[common.Address]uint64{}
	epochBlockHashes[0] = header.ParentHash
	parentHash := header.ParentHash
	for i := uint64(1); i < posvConfig.Epoch; i++ {
		parentHeader := chainReader.GetHeaderByHash(parentHash)
		if parentHeader == nil {
			return nil, fmt.Errorf("required header unavailable (%s)", parentHash.Hex())
		}
		miner, _ := posv.Ecrecover(parentHeader, sigCache)
		if count, ok := blockMiningCounts[miner]; ok {
			blockMiningCounts[miner] = count + 1
		} else {
			blockMiningCounts[miner] = 1
		}
		parentHash = parentHeader.ParentHash
		epochBlockHashes[i] = parentHash
	}

	// Penalize validators didn't create block or lower than required. The walk above ended
	// at the previous checkpoint of the header's own path, which may be a side chain.
	prevCheckpointHeader := chainReader.GetHeader(parentHash, prevCheckpointBlockNumber)
	preValidators := posv.ExtractValidatorsFromCheckpointHeader(prevCheckpointHeader)
	for _, validator := range preValidators {
		if _, exist := blockMiningCounts[validator]; !exist {
			penalties = append(penalties, validator)
		}
	}
	for miner, count := range blockMiningCounts {
		if count < victionConfig.ValidatorMinBlockPerEpochCount {
			penalties = append(penalties, miner)
		}
	}

	// Get list of previously penalized validators for BlockSign check
	comebackCheckpointBlockNumber := uint64(0)
	comebackLength := (victionConfig.PenaltyEpochCount + 1) * posvConfig.Epoch
	if number > comebackLength {
		comebackCheckpointBlockNumber = number - comebackLength
	}
	comebacks := []common.Address{}
	if comebackCheckpointBlockNumber > 0 {
		comebackHeader := posv.NewAncestry(chainReader, header, nil).GetHeaderByNumber(comebackCheckpointBlockNumber)
		if comebackHeader == nil {
			return nil, fmt.Errorf("required checkpoint header unavailable (%d)", comebackCheckpointBlockNumber)
		}
		prevPenalties := posv.DecodePenaltiesFromHeader(comebackHeader.Penalties)
		for _, p := range prevPenalties {
			for _, addr := range validators {
				if p == addr {
					comebacks = append(comebacks, p)
				}
			}
		}
	}

	// If penalized validators has BlockSign recently, remove them from penalties
	mapBlockHash := map[common.Hash]bool{}
	for i := int(victionConfig.PenaltyComebackBlockCount) - 1; i >= 0; i-- {
		if len(comebacks) > 0 {
			signBlockNumber := number - uint64(i) - 1
			blockHash := epochBlockHashes[i]
			signHeader := chainReader.GetHeader(blockHash, signBlockNumber)
			if signBlockNumber%victionConfig.ValidatorSignInterval == 0 {
				mapBlockHash[blockHash] = true
			}
			txs, err := GetBlockSignData(signHeader, config, victionConfig, chainReader, blockchain, blksigCache)
			if err != nil {
				return nil, err
			}
			signer := types.MakeSigner(config, big.NewInt(int64(signBlockNumber)))
			// Check for BlockSign of specific signer
			for _, tx := range txs {
				signedBlockHash := common.BytesToHash(tx.Data()[len(tx.Data())-32:])
				from, err := types.Sender(signer, &tx)
				if err != nil {
					return nil, err
				}
				if mapBlockHash[signedBlockHash] {
					for j, addr := range comebacks {
						if from == addr {
							comebacks = append(comebacks[:j], comebacks[j+1:]...)
							break
						}
					}
				}
			}
		} else {
			break
		}
	}

	penalties = append(penalties, comebacks...)
	if config.IsTIPRandomize(big.NewInt(int64(number))) {
		return penalties, nil
	}
	return comebacks, nil
}
