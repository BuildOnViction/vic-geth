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
	"crypto/ecdsa"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/eth/downloader"
	"github.com/ethereum/go-ethereum/event"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/params"
)

// posvHandlerTestEnv is a PoSV chain at block 1 with a running handler. Block 2
// is a gap block.
type posvHandlerTestEnv struct {
	keys       []*ecdsa.PrivateKey
	candidates []common.Address // validator contract at the gap block
	engine     *posv.Posv
	chain      *core.BlockChain
	block1     *types.Block
	mux        *event.TypeMux
}

func newPosvHandlerTestEnv(t *testing.T) *posvHandlerTestEnv {
	t.Helper()
	keys := make([]*ecdsa.PrivateKey, 4)
	addrs := make([]common.Address, 4)
	for i := range keys {
		keys[i], _ = crypto.GenerateKey()
		addrs[i] = crypto.PubkeyToAddress(keys[i].PublicKey)
	}
	validators := addrs[:3]                                      // genesis signers
	candidates := []common.Address{addrs[0], addrs[1], addrs[3]} // validator contract at the gap block
	validatorContract := common.HexToAddress("0x88")

	config := &params.ChainConfig{
		ChainID: big.NewInt(89), HomesteadBlock: big.NewInt(0), EIP150Block: big.NewInt(0), EIP155Block: big.NewInt(0),
		EIP158Block: big.NewInt(0), ByzantiumBlock: big.NewInt(0), TIP2019Block: big.NewInt(0), TIPSigningBlock: big.NewInt(0),
		TIPRandomizeBlock: big.NewInt(0), TIPGasPriceBlock: big.NewInt(0), ConstantinopleBlock: big.NewInt(0),
		PetersburgBlock: big.NewInt(0), IstanbulBlock: big.NewInt(0),
		Posv: &params.PosvConfig{Period: 2, Epoch: 10, Gap: 8}, // block 2 is a gap block
		Viction: &params.VictionConfig{
			ValidatorContract:          validatorContract,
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
		Timestamp: now - 10, Alloc: core.GenesisAlloc{
			testBank:          {Balance: big.NewInt(1000000)},
			validatorContract: {Balance: big.NewInt(1), Storage: validatorContractStorage(candidates)},
		}}
	db := rawdb.NewMemoryDatabase()
	genesis := gspec.MustCommit(db)

	engine := posv.New(config.Posv, db)
	engine.SetBackend(posvHandlerTestBackend{})
	chain, err := core.NewBlockChain(db, nil, config, engine, vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(chain.Stop)

	// Block 1 by V0 is imported.
	block1 := makePosvTestBlock(t, chain, genesis, keys[0], false)
	if _, err := chain.InsertChain(types.Blocks{block1}); err != nil {
		t.Fatal(err)
	}

	mux := new(event.TypeMux)
	txPool := &testTxPool{pool: make(map[common.Hash]*types.Transaction)}
	handler, err := NewProtocolManager(config, nil, downloader.FullSync, 1, mux, txPool, engine, chain, db, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler.Start(1000)
	t.Cleanup(handler.Stop)

	return &posvHandlerTestEnv{keys: keys, candidates: candidates, engine: engine, chain: chain, block1: block1, mux: mux}
}

// Check that a mined PoSV block that its creator attested itself is imported
// into the creator's own chain like a propagated block, so the import steps run:
// here, electing the next validators at a gap block.
func TestMinedSelfAttestedPosvBlockIsImported(t *testing.T) {
	env := newPosvHandlerTestEnv(t)

	// Block 2, the gap block, is mined by V1, which attested it itself.
	block2 := makePosvTestBlock(t, env.chain, env.block1, env.keys[1], true)

	// The head event comes after the whole import, including the gap block's validator election.
	heads := make(chan core.ChainHeadEvent, 1)
	sub := env.chain.SubscribeChainHeadEvent(heads)
	defer sub.Unsubscribe()
	if err := env.mux.Post(core.NewMinedBlockEvent{Block: block2}); err != nil {
		t.Fatal(err)
	}
	select {
	case head := <-heads:
		if head.Block.Hash() != block2.Hash() {
			t.Fatalf("new head %x, want the self-attested block %x", head.Block.Hash(), block2.Hash())
		}
		// The block propagation metrics measure from the time the node got the block.
		if head.Block.ReceivedAt.IsZero() {
			t.Fatal("self-attested block imported with no receive time")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("self-attested mined block not imported into the creator's chain")
	}
	snap, err := env.engine.GetSnapshot(env.chain, block2.Header())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.SignersNext) != len(env.candidates) {
		t.Fatalf("next signers = %v, want %v", snap.SignersNext, env.candidates)
	}
	for _, c := range env.candidates {
		if _, ok := snap.SignersNext[c]; !ok {
			t.Fatalf("next signers = %v, want %v", snap.SignersNext, env.candidates)
		}
	}
}

// Check that a self-attested mined block that fails verification is reported
// with a warning, since no peer is there to drop and the node stops creating
// blocks on that parent.
func TestRejectedSelfAttestedPosvBlockIsReported(t *testing.T) {
	env := newPosvHandlerTestEnv(t)

	warned := make(chan struct{}, 1)
	root := log.Root().GetHandler()
	log.Root().SetHandler(log.FuncHandler(func(r *log.Record) error {
		if r.Lvl == log.LvlWarn && strings.Contains(r.Msg, "Own self-attested block failed verification") {
			select {
			case warned <- struct{}{}:
			default:
			}
		}
		return root.Log(r)
	}))
	defer log.Root().SetHandler(root)

	// V3 is not a validator: every node rejects its block.
	block2 := makePosvTestBlock(t, env.chain, env.block1, env.keys[3], true)
	if err := env.mux.Post(core.NewMinedBlockEvent{Block: block2}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-warned:
	case <-time.After(5 * time.Second):
		t.Fatal("rejected self-attested block not reported")
	}
	if head := env.chain.CurrentBlock(); head.Hash() != env.block1.Hash() {
		t.Fatalf("head = %d %x, want block 1", head.NumberU64(), head.Hash())
	}
}

// Storage of a validator contract listing the candidates, each with an owner and a capacity.
func validatorContractStorage(candidates []common.Address) map[common.Hash]common.Hash {
	storage := make(map[common.Hash]common.Hash)
	candidatesSlot := state.StorageLocationFromSlot(3)
	storage[candidatesSlot.Hash()] = common.BigToHash(big.NewInt(int64(len(candidates))))
	for i, c := range candidates {
		storage[state.StorageLocationOfDynamicArrayElement(candidatesSlot, uint64(i), 160).Hash()] = common.BytesToHash(c.Bytes())
		validatorSlot := state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(1), c.Hash().Bytes())
		storage[validatorSlot.Hash()] = common.BytesToHash(c.Bytes()) // owner
		storage[state.StorageLocationOfStructElement(validatorSlot, common.Big1).Hash()] = common.BigToHash(big.NewInt(int64(100 + i)))
	}
	return storage
}

// Build an empty block on parent, sealed by key. With selfAttest, the creator
// also attests it, as Seal does when it is its own assigned attestor.
func makePosvTestBlock(t *testing.T, chain *core.BlockChain, parent *types.Block, key *ecdsa.PrivateKey, selfAttest bool) *types.Block {
	t.Helper()
	creator := crypto.PubkeyToAddress(key.PublicKey)
	header := &types.Header{ParentHash: parent.Hash(), Number: new(big.Int).Add(parent.Number(), common.Big1), GasLimit: parent.GasLimit(),
		Time: parent.Time() + chain.Config().Posv.Period, UncleHash: types.EmptyUncleHash, TxHash: types.EmptyRootHash,
		ReceiptHash: types.EmptyRootHash, Extra: make([]byte, posv.ExtraVanity+posv.ExtraSeal)}
	header.Difficulty = posvDifficulty(chain, creator, parent.Header())
	statedb, err := state.New(parent.Root(), chain.StateCache(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := chain.Processor().Process(types.NewBlockWithHeader(header), statedb, nil, vm.Config{}); err != nil {
		t.Fatal(err)
	}
	header.Root = statedb.IntermediateRoot(chain.Config().IsEIP158(header.Number))
	sig, err := crypto.Sign(posv.SealHash(header).Bytes(), key)
	if err != nil {
		t.Fatal(err)
	}
	copy(header.Extra[posv.ExtraVanity:], sig)
	if selfAttest {
		header.Attestor = sig
	}
	return types.NewBlockWithHeader(header)
}

// Difficulty PoSV requires of a block created by creator on parent.
func posvDifficulty(chain *core.BlockChain, creator common.Address, parent *types.Header) *big.Int {
	engine := posv.New(chain.Config().Posv, rawdb.NewMemoryDatabase())
	engine.Authorize(creator, nil)
	return engine.CalcDifficulty(chain, parent.Time+chain.Config().Posv.Period, parent)
}

// posvHandlerTestBackend reports no penalties, attestors, rewards or contract validators.
type posvHandlerTestBackend struct{}

func (posvHandlerTestBackend) PosvGetAttestors(*types.Header, []common.Address, *params.VictionConfig, *state.StateDB) ([]int64, error) {
	return nil, nil
}
func (posvHandlerTestBackend) PosvGetCreatorAttestorPairs(*types.Header, *types.Header, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig) (map[common.Address]common.Address, uint64, error) {
	return nil, 0, nil
}
func (posvHandlerTestBackend) PosvGetEpochRewards(*types.Header, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig, consensus.ChainReader, *state.StateDB, log.Logger) (*posv.EpochReward, error) {
	return nil, nil
}
func (posvHandlerTestBackend) PosvDistributeEpochRewards(*types.Header, *posv.EpochReward, *state.StateDB) error {
	return nil
}
func (posvHandlerTestBackend) PosvGetPenalties(*types.Header, []common.Address, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig, consensus.ChainReader, *state.StateDB) ([]common.Address, error) {
	return nil, nil
}
func (posvHandlerTestBackend) PosvGetValidators(*types.Header, *params.ChainConfig, *params.VictionConfig, consensus.ChainReader) ([]common.Address, error) {
	return nil, nil
}
