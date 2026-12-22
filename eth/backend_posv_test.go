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
	"sort"
	"testing"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/internal/victionapi"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/trie"
	lru "github.com/hashicorp/golang-lru"
)

var (
	signerG = common.HexToAddress("0x01") // genesis validator
	signerA = common.HexToAddress("0x0a")
	signerB = common.HexToAddress("0x0b")
	signerC = common.HexToAddress("0x0c")
	signerD = common.HexToAddress("0x0d")
	signerX = common.HexToAddress("0x0e") // never a validator
)

// signerTestChain is a header-only chain for the txpool signer check.
type signerTestChain struct {
	config  *params.ChainConfig
	head    *types.Header
	headers map[common.Hash]*types.Header
}

func (c *signerTestChain) Config() *params.ChainConfig { return c.config }
func (c *signerTestChain) CurrentBlock() *types.Block  { return types.NewBlockWithHeader(c.head) }
func (c *signerTestChain) GetHeader(hash common.Hash, number uint64) *types.Header {
	if h := c.headers[hash]; h != nil && h.Number.Uint64() == number {
		return h
	}
	return nil
}

// signerTestEpoch is one epoch: the validators its checkpoint lists, and the election recorded at its gap block.
type signerTestEpoch struct {
	checkpoint []common.Address
	elected    []common.Address // nil: no election record
}

func checkpointExtra(vs []common.Address) []byte {
	extra := make([]byte, posv.ExtraVanity)
	for _, v := range vs {
		extra = append(extra, v.Bytes()...)
	}
	return append(extra, make([]byte, posv.ExtraSeal)...)
}

// newSignerTestChain returns a chain of genesis only, with signerG as its validator. Epoch 10, gap 2.
func newSignerTestChain() (*signerTestChain, ethdb.Database, *types.Header) {
	genesis := &types.Header{Number: big.NewInt(0), Difficulty: big.NewInt(1), Extra: checkpointExtra([]common.Address{signerG})}
	c := &signerTestChain{
		config:  &params.ChainConfig{ChainID: big.NewInt(1337), Posv: &params.PosvConfig{Period: 2, Epoch: 10, Gap: 2}},
		head:    genesis,
		headers: map[common.Hash]*types.Header{genesis.Hash(): genesis},
	}
	return c, rawdb.NewMemoryDatabase(), genesis
}

// extend adds the given epochs on top of checkpoint parent and returns the last checkpoint. fork tells
// apart blocks of different branches at the same height.
func (c *signerTestChain) extend(t *testing.T, db ethdb.KeyValueWriter, parent *types.Header, epochs []signerTestEpoch, fork byte) *types.Header {
	t.Helper()
	epoch, gap := c.config.Posv.Epoch, c.config.Posv.Gap
	start := parent.Number.Uint64()
	for n := start + 1; n <= start+uint64(len(epochs))*epoch; n++ {
		e := epochs[(n-start-1)/epoch]
		h := c.next(parent, fork)
		if n%epoch == 0 {
			h.Extra = checkpointExtra(e.checkpoint)
			h.Extra[0] = fork
			c.headers[h.Hash()] = h
		}
		if (n+gap)%epoch == 0 && e.elected != nil {
			if err := posv.WriteElection(db, h.Hash(), e.elected); err != nil {
				t.Fatal(err)
			}
		}
		parent = h
	}
	return parent
}

// next adds a non-checkpoint child of parent.
func (c *signerTestChain) next(parent *types.Header, fork byte) *types.Header {
	h := &types.Header{ParentHash: parent.Hash(), Number: new(big.Int).Add(parent.Number, common.Big1), Difficulty: big.NewInt(1),
		Extra: make([]byte, posv.ExtraVanity+posv.ExtraSeal)}
	h.Extra[0] = fork
	c.headers[h.Hash()] = h
	return h
}

func checkSigners(t *testing.T, signers *posvSigners, want map[common.Address]bool) {
	t.Helper()
	for addr, ok := range want {
		if got := signers.isSigner(addr); got != ok {
			t.Errorf("isSigner(%x) = %v, want %v", addr, got, ok)
		}
	}
}

// A validator elected at the gap block is a signer though its checkpoint left it out for a penalty; a candidate
// not elected is not. This holds at the checkpoint and past it.
func TestPosvSignersUsesElectionRecord(t *testing.T) {
	c, db, genesis := newSignerTestChain()
	cp := c.extend(t, db, genesis, []signerTestEpoch{{checkpoint: []common.Address{signerB, signerD}, elected: []common.Address{signerA, signerB, signerD}}}, 0)
	for _, head := range []*types.Header{cp, c.next(cp, 0)} {
		c.head = head
		checkSigners(t, &posvSigners{chain: c, db: db}, map[common.Address]bool{signerA: true, signerB: true, signerD: true, signerC: false, signerG: false})
	}
}

// TestPosvSignersSwitchAfterGapBlock checks the legacy switch: the signers are
// the newest gap election at or below the head's parent. A, listed at
// checkpoint #10 and elected at #8 only, and C, elected at #18 only, swap at
// head #19, the block after gap block #18, not at checkpoint #20.
func TestPosvSignersSwitchAfterGapBlock(t *testing.T) {
	c, db, genesis := newSignerTestChain()
	cp := c.extend(t, db, genesis, []signerTestEpoch{
		{checkpoint: []common.Address{signerA, signerB}, elected: []common.Address{signerA, signerB}},
		{checkpoint: []common.Address{signerB, signerC}, elected: []common.Address{signerB, signerC}},
	}, 0)
	gap := c.headers[c.headers[cp.ParentHash].ParentHash]
	heads := []*types.Header{c.headers[gap.ParentHash], gap, c.headers[cp.ParentHash], cp, c.next(cp, 0)}
	signers := &posvSigners{chain: c, db: db}
	for _, head := range heads {
		c.head = head
		before := head.Number.Uint64() <= gap.Number.Uint64()
		checkSigners(t, signers, map[common.Address]bool{signerA: before, signerB: true, signerC: !before, signerX: false})
	}
}

// Without an election record only the checkpoint validators are signers.
func TestPosvSignersWithoutElectionRecord(t *testing.T) {
	c, db, genesis := newSignerTestChain()
	cp := c.extend(t, db, genesis, []signerTestEpoch{{checkpoint: []common.Address{signerB, signerD}}}, 0)
	c.head = c.next(cp, 0)
	checkSigners(t, &posvSigners{chain: c, db: db}, map[common.Address]bool{signerA: false, signerB: true, signerD: true})
}

// C, penalized at the first checkpoint and not elected again, is not a signer in the second epoch, though
// the penalty it carries would rebuild that checkpoint from a stale set that still holds C.
func TestPosvSignersCarriedPenaltyNotElected(t *testing.T) {
	c, db, genesis := newSignerTestChain()
	cp := c.extend(t, db, genesis, []signerTestEpoch{
		{checkpoint: []common.Address{signerA, signerB}, elected: []common.Address{signerA, signerB, signerC}},
		{checkpoint: []common.Address{signerB}, elected: []common.Address{signerA, signerB}},
	}, 0)
	c.head = c.next(cp, 0)
	checkSigners(t, &posvSigners{chain: c, db: db}, map[common.Address]bool{signerA: true, signerB: true, signerC: false})
}

// Missing headers never panic: without the gap block only checkpoint validators are signers, and without the
// checkpoint's ancestry nobody is.
func TestPosvSignersMissingAncestry(t *testing.T) {
	c, db, genesis := newSignerTestChain()
	cp := c.extend(t, db, genesis, []signerTestEpoch{{checkpoint: []common.Address{signerB}, elected: []common.Address{signerA, signerB}}}, 0)
	head := c.next(c.next(cp, 0), 0)

	gap := c.headers[cp.ParentHash]
	gap = c.headers[gap.ParentHash]
	delete(c.headers, gap.Hash())
	c.head = head
	checkSigners(t, &posvSigners{chain: c, db: db}, map[common.Address]bool{signerA: false, signerB: true})

	delete(c.headers, head.ParentHash)
	checkSigners(t, &posvSigners{chain: c, db: db}, map[common.Address]bool{signerA: false, signerB: false})
}

// TestPosvSignersRecoversMissingElection checks that one checker falls back to
// the checkpoint validators while the gap header or the election record is
// missing, and uses the election at a later head of the same epoch once it is
// back.
func TestPosvSignersRecoversMissingElection(t *testing.T) {
	c, db, genesis := newSignerTestChain()
	cp := c.extend(t, db, genesis, []signerTestEpoch{{checkpoint: []common.Address{signerB}, elected: []common.Address{signerA, signerB}}}, 0)
	gap := c.headers[c.headers[cp.ParentHash].ParentHash]
	signers := &posvSigners{chain: c, db: db}

	delete(c.headers, gap.Hash())
	c.head = c.next(cp, 0)
	checkSigners(t, signers, map[common.Address]bool{signerA: false, signerB: true})

	c.headers[gap.Hash()] = gap
	c.head = c.next(c.head, 0)
	checkSigners(t, signers, map[common.Address]bool{signerA: true, signerB: true})

	// Same with the record: missing at the first head of the epoch, written later.
	elected, err := posv.ReadElection(db, gap.Hash())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(append([]byte("posv-election-"), gap.Hash().Bytes()...)); err != nil {
		t.Fatal(err)
	}
	signers = &posvSigners{chain: c, db: db}
	c.head = c.next(cp, 1)
	checkSigners(t, signers, map[common.Address]bool{signerA: false, signerB: true})
	if err := posv.WriteElection(db, gap.Hash(), elected); err != nil {
		t.Fatal(err)
	}
	c.head = c.next(c.head, 1)
	checkSigners(t, signers, map[common.Address]bool{signerA: true, signerB: true})
}

// In the first epoch the genesis validators are the signers.
func TestPosvSignersGenesisEpoch(t *testing.T) {
	c, db, genesis := newSignerTestChain()
	c.head = c.next(c.next(genesis, 0), 0)
	checkSigners(t, &posvSigners{chain: c, db: db}, map[common.Address]bool{signerG: true, signerA: false})
}

// One checker follows the head into the next epoch and across a reorg to a branch with another election.
func TestPosvSignersFollowsHead(t *testing.T) {
	c, db, genesis := newSignerTestChain()
	cp1 := c.extend(t, db, genesis, []signerTestEpoch{{checkpoint: []common.Address{signerB}, elected: []common.Address{signerA, signerB}}}, 0)
	signers := &posvSigners{chain: c, db: db}

	c.head = c.next(cp1, 0)
	checkSigners(t, signers, map[common.Address]bool{signerA: true, signerC: false})
	c.head = c.next(c.head, 0) // same epoch, resolved from the previous head
	checkSigners(t, signers, map[common.Address]bool{signerA: true, signerC: false})

	cp2 := c.extend(t, db, cp1, []signerTestEpoch{{checkpoint: []common.Address{signerB}, elected: []common.Address{signerB}}}, 1)
	c.head = c.next(cp2, 1)
	checkSigners(t, signers, map[common.Address]bool{signerA: false, signerC: false})

	// The canonical index stays on the first branch, as it may while the head moves in a reorg.
	for h := c.head; h != nil; h = c.headers[h.ParentHash] {
		rawdb.WriteCanonicalHash(db, h.Hash(), h.Number.Uint64())
	}
	fork := c.extend(t, db, cp1, []signerTestEpoch{{checkpoint: []common.Address{signerB}, elected: []common.Address{signerB, signerC}}}, 2)
	c.head = c.next(fork, 2)
	checkSigners(t, signers, map[common.Address]bool{signerA: false, signerC: true})

	c.head = c.next(c.next(cp2, 1), 1) // back on the first branch
	checkSigners(t, signers, map[common.Address]bool{signerA: false, signerC: false})
}

func TestPosvSignersWithoutPosvConfig(t *testing.T) {
	c, db, genesis := newSignerTestChain()
	c.head = c.next(genesis, 0)
	c.config = &params.ChainConfig{ChainID: big.NewInt(1337)}
	checkSigners(t, &posvSigners{chain: c, db: db}, map[common.Address]bool{signerG: false})
}

// setCandidates stores candidates with descending caps in the 0x88 contract layout.
func setCandidates(st *state.StateDB, contract common.Address, candidates []common.Address) {
	slot := state.StorageLocationFromSlot(3)
	st.SetState(contract, slot.Hash(), common.BigToHash(big.NewInt(int64(len(candidates)))))
	for i, a := range candidates {
		st.SetState(contract, state.StorageLocationOfDynamicArrayElement(slot, uint64(i), 160).Hash(), a.Hash())
		info := state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(1), a.Hash().Bytes())
		st.SetState(contract, info.Hash(), a.Hash()) // owner
		st.SetState(contract, state.StorageLocationOfStructElement(info, common.Big1).Hash(), common.BigToHash(big.NewInt(int64(100-i))))
	}
}

// Checkpoints before the head's are never read, so the check answers without them and without a panic.
func TestPosvSignersWithoutPreviousCheckpoints(t *testing.T) {
	c, db, genesis := newSignerTestChain()
	c.config.Viction = &params.VictionConfig{PenaltyEpochCount: 4}
	cp := c.extend(t, db, genesis, []signerTestEpoch{
		{checkpoint: []common.Address{signerA, signerB, signerC}, elected: []common.Address{signerA, signerB, signerC}},
		{checkpoint: []common.Address{signerB}, elected: []common.Address{signerA, signerB}},
	}, 0)
	for hash, h := range c.headers {
		if h.Number.Uint64() <= cp.Number.Uint64()-c.config.Posv.Epoch {
			delete(c.headers, hash)
		}
	}
	c.head = c.next(cp, 0)
	checkSigners(t, &posvSigners{chain: c, db: db}, map[common.Address]bool{signerA: true, signerB: true, signerC: false})
}

// posvComebackBackend runs the node's own penalty computation. It skips attestors and rewards, which read
// randomizer and reward state this test chain does not deploy.
type posvComebackBackend struct{ *Ethereum }

func (posvComebackBackend) PosvGetAttestors(*types.Header, []common.Address, *params.VictionConfig, *state.StateDB) ([]int64, error) {
	return nil, nil
}

func (posvComebackBackend) PosvGetEpochRewards(*types.Header, *params.ChainConfig, *params.PosvConfig, *params.VictionConfig, consensus.ChainReader, *state.StateDB, log.Logger) (*posv.EpochReward, error) {
	return nil, nil
}

// newSignerNode returns a node of key on bc, with a keystore wallet and a pool
// whose signer check reads db, as setupPosvBackend wires it.
func newSignerNode(t *testing.T, bc *core.BlockChain, db ethdb.KeyValueReader, key *ecdsa.PrivateKey) *Ethereum {
	t.Helper()
	ks := keystore.NewKeyStore(t.TempDir(), keystore.LightScryptN, keystore.LightScryptP)
	account, err := ks.ImportECDSA(key, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := ks.Unlock(account, ""); err != nil {
		t.Fatal(err)
	}
	manager := accounts.NewManager(&accounts.Config{}, ks)
	t.Cleanup(func() { manager.Close() })
	config := core.DefaultTxPoolConfig
	config.Journal = ""
	pool := core.NewTxPool(config, bc.Config(), bc)
	t.Cleanup(pool.Stop)
	pool.IsSigner = (&posvSigners{chain: bc, db: db}).isSigner
	return &Ethereum{blockchain: bc, chainDb: rawdb.NewMemoryDatabase(), accountManager: manager, etherbase: account.Address, txPool: pool}
}

// signHooks runs the sign hooks of node for block and returns the
// transactions they put in its pool.
func signHooks(t *testing.T, node *Ethereum, block *types.Block) types.Transactions {
	t.Helper()
	if err := node.PosvSignBlock(block); err != nil {
		t.Fatalf("block #%d: PosvSignBlock: %v", block.NumberU64(), err)
	}
	if err := node.PosvRandomNumber(block); err != nil {
		t.Fatalf("block #%d: PosvRandomNumber: %v", block.NumberU64(), err)
	}
	pending, queued := node.txPool.Content()
	return append(pending[node.etherbase], queued[node.etherbase]...)
}

func checkCheckpoint(t *testing.T, cp *types.Header, validators, penalties []common.Address) {
	t.Helper()
	if got := posv.ExtractValidatorsFromCheckpointHeader(cp); !common.AreSimilarSlices(got, validators) {
		t.Errorf("checkpoint #%d validators = %x, want %x", cp.Number, got, validators)
	}
	if got := posv.DecodePenaltiesFromHeader(cp.Penalties); !common.AreSimilarSlices(got, penalties) {
		t.Errorf("checkpoint #%d penalties = %x, want %x", cp.Number, got, penalties)
	}
}

// TestPosvPenalizedValidatorComesBack runs the signer check end to end on a
// real chain, pool and engine. Epoch 10, gap 5, one penalty epoch, a comeback
// window of 4 blocks; only B and D seal. A and C, validators of the first
// epoch, are penalized at checkpoint #20 for not sealing. C resigns before gap
// block #15, so of the two only A is elected at #15 and #25, which
// UpdateValidators records from each gap block's post-state. Checkpoint #30
// still leaves A out for its penalty at #20. Before #35 C registers again and
// B resigns, so #35 elects A, C and D.
//
// As in legacy, the signers at a head are the newest gap election at or below
// its parent, which the test also computes from the gap blocks' post-state as
// legacy UpdateM1 did: up to head #35 the election of #25 (A, B, D), from head
// #36 the election of #35 (A, C, D). B, a validator of checkpoint #30, stops
// being a signer at #36; C becomes one there. At heads #36-#39 A and C send a
// zero-price remote BlockSign that the next block takes from Pending(true), so
// both come back at checkpoint #40. Each node's own sign hooks send the
// BlockSign and Randomize transactions only while the pool's check holds.
//
// Without the election records the validators of the head's checkpoint are
// the signers, the gap snapshots are never read, and A and C stay penalized.
// Importing the next checkpoint records the missing election of its gap block
// from the gap block's own state, and the signers follow it from there.
func TestPosvPenalizedValidatorComesBack(t *testing.T) {
	tests := []struct {
		name     string
		noRecord bool // delete the election records of #25 and #35
		stale    bool // also store a gap snapshot at #25 listing C and not A
	}{
		{name: "election recorded by UpdateValidators"},
		{name: "no election record", noRecord: true},
		{name: "stale gap snapshot, no record", noRecord: true, stale: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			keys := make([]*ecdsa.PrivateKey, 5)
			all := make([]common.Address, 5)
			alloc := core.GenesisAlloc{}
			for i := range keys {
				keys[i], _ = crypto.GenerateKey()
				all[i] = crypto.PubkeyToAddress(keys[i].PublicKey)
				alloc[all[i]] = core.GenesisAccount{Balance: big.NewInt(params.Ether)}
			}
			a, b, c, d, x := all[0], all[1], all[2], all[3], all[4]
			keyA, keyB, keyC, keyD, keyX := keys[0], keys[1], keys[2], keys[3], keys[4]
			actors := []common.Address{a, b, c, d, x}

			contract := common.HexToAddress("0x88")
			alloc[contract] = core.GenesisAccount{Balance: new(big.Int), Nonce: 1}
			cfg := &params.ChainConfig{
				ChainID: big.NewInt(89), HomesteadBlock: big.NewInt(0), EIP150Block: big.NewInt(0), EIP155Block: big.NewInt(0),
				EIP158Block: big.NewInt(0), ByzantiumBlock: big.NewInt(0), ConstantinopleBlock: big.NewInt(0), PetersburgBlock: big.NewInt(0),
				IstanbulBlock: big.NewInt(0), TIP2019Block: big.NewInt(0), TIPSigningBlock: big.NewInt(0), TIPRandomizeBlock: big.NewInt(0),
				TIPGasPriceBlock: big.NewInt(0),
				Posv:             &params.PosvConfig{Period: 2, Epoch: 10, Gap: 5},
				Viction: &params.VictionConfig{
					ValidatorContract: contract, ValidatorMaxCount: 150, ValidatorBlockSignContract: common.HexToAddress("0x89"),
					ValidatorSignInterval: 2, ValidatorMinBlockPerEpochCount: 1, PenaltyEpochCount: 1, PenaltyComebackBlockCount: 4,
					RandomizerContract: common.HexToAddress("0x90"), RandomizerCommitNthBlock: 4, RandomizerRevealNthBlock: 8,
					RandomizerFinaleNthBlock: 9,
				},
			}
			db := rawdb.NewMemoryDatabase()
			(&core.Genesis{Config: cfg, ExtraData: checkpointExtra(all[:4]), GasLimit: params.GenesisGasLimit, Difficulty: big.NewInt(1),
				Alloc: alloc}).MustCommit(db)
			engine := posv.New(cfg.Posv, db)
			node := &Ethereum{}
			node.blockSignersCache, _ = lru.NewARC(recentBlockSigners)
			engine.SetBackend(posvComebackBackend{node})
			bc, err := core.NewBlockChain(db, nil, cfg, engine, vm.Config{}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer bc.Stop()
			node.blockchain = bc

			// Candidate changes before the given blocks, as propose and resign transactions to 0x88 would make.
			candidates := map[uint64][]common.Address{1: all[:4], 11: {a, b, d}, 31: {a, c, d}}
			// build seals the next block with B or D, through the engine's Prepare and the chain's state processor.
			build := func(txs types.Transactions) *types.Block {
				t.Helper()
				parent := bc.CurrentBlock()
				n := parent.NumberU64() + 1
				sealer := keyD
				if n%2 == 0 && n <= 40 { // B is no validator from #40
					sealer = keyB
				}
				engine.Authorize(crypto.PubkeyToAddress(sealer.PublicKey), nil)
				header := &types.Header{ParentHash: parent.Hash(), Number: new(big.Int).SetUint64(n), GasLimit: parent.GasLimit()}
				if err := engine.Prepare(bc, header); err != nil {
					t.Fatalf("block #%d: prepare: %v", n, err)
				}
				st, err := bc.StateAt(parent.Root())
				if err != nil {
					t.Fatal(err)
				}
				if vs, ok := candidates[n]; ok {
					setCandidates(st, contract, vs)
				}
				receipts, logs, used, err := bc.Processor().Process(types.NewBlock(header, txs, nil, nil, trie.NewStackTrie(nil)), st, nil, vm.Config{})
				if err != nil {
					t.Fatalf("block #%d: process: %v", n, err)
				}
				header.GasUsed, header.Root = used, st.IntermediateRoot(cfg.IsEIP158(header.Number))
				block := types.NewBlock(header, txs, nil, receipts, trie.NewStackTrie(nil))
				sealed := block.Header()
				sig, err := crypto.Sign(posv.SealHash(sealed).Bytes(), sealer)
				if err != nil {
					t.Fatal(err)
				}
				copy(sealed.Extra[len(sealed.Extra)-posv.ExtraSeal:], sig)
				block = block.WithSeal(sealed)
				if err := bc.Validator().ValidateState(block, st, receipts, used); err != nil {
					t.Fatalf("block #%d: %v", n, err)
				}
				if status, err := bc.WriteBlockWithState(block, receipts, logs, st, true); err != nil || status != core.CanonStatTy {
					t.Fatalf("block #%d: write status %v, err %v", n, status, err)
				}
				return block
			}

			signers := &posvSigners{chain: bc, db: db}
			newPool := func(config core.TxPoolConfig) *core.TxPool {
				config.Journal = ""
				pool := core.NewTxPool(config, cfg, bc)
				pool.IsSigner = signers.isSigner
				pool.SetGasPrice(big.NewInt(params.GWei))
				return pool
			}
			nonce := func(addr common.Address) uint64 {
				st, err := bc.State()
				if err != nil {
					t.Fatal(err)
				}
				return st.GetNonce(addr)
			}
			// blockSign signs a BlockSign of the head block from key at its next state nonce, plus offset.
			blockSign := func(key *ecdsa.PrivateKey, offset uint64, price int64, gas uint64) *types.Transaction {
				head := bc.CurrentBlock()
				data := victionapi.CreateBlockSignData(head.Number(), head.Hash())
				n := nonce(crypto.PubkeyToAddress(key.PublicKey)) + offset
				tx, err := types.SignTx(types.NewTransaction(n, cfg.Viction.ValidatorBlockSignContract, new(big.Int), gas, big.NewInt(price), data), types.LatestSigner(cfg), key)
				if err != nil {
					t.Fatal(err)
				}
				return tx
			}
			inPending := func(pool *core.TxPool, tx *types.Transaction) bool {
				pending, err := pool.Pending(true)
				if err != nil {
					t.Fatal(err)
				}
				from, err := types.Sender(types.LatestSigner(cfg), tx)
				if err != nil {
					t.Fatal(err)
				}
				for _, p := range pending[from] {
					if p.Hash() == tx.Hash() {
						return true
					}
				}
				return false
			}
			// legacySigners is legacy's IsSigner at the head: UpdateM1's masternodes from the post-state of the
			// newest gap block at or below the head's parent, by stake, capped, without penalties.
			legacySigners := func() map[common.Address]bool {
				g := bc.CurrentBlock().NumberU64() - 1
				for (g+cfg.Posv.Gap)%cfg.Posv.Epoch != 0 {
					g--
				}
				st, err := bc.StateAt(bc.GetHeaderByNumber(g).Root)
				if err != nil {
					t.Fatal(err)
				}
				type masternode struct {
					addr  common.Address
					stake *big.Int
				}
				var ms []masternode
				for _, cand := range st.VicGetCandidates(contract) {
					if !cand.IsZero() {
						_, stake := st.VicGetValidatorInfo(contract, cand)
						ms = append(ms, masternode{cand, stake})
					}
				}
				sort.SliceStable(ms, func(i, j int) bool { return ms[i].stake.Cmp(ms[j].stake) > 0 })
				if max := int(cfg.Viction.ValidatorMaxCount); len(ms) > max {
					ms = ms[:max]
				}
				set := make(map[common.Address]bool)
				for _, m := range ms {
					set[m.addr] = true
				}
				return set
			}
			// want is the signer set at the head: legacy's, or without records the head's checkpoint validators
			// until the next checkpoint records the missing election again.
			want := func() map[common.Address]bool {
				n := bc.CurrentBlock().NumberU64()
				set := map[common.Address]bool{a: true, b: n <= 35, c: n >= 36, d: true}
				if tt.noRecord && n <= 39 {
					set = map[common.Address]bool{b: n < 40, d: true}
				}
				return set
			}
			// check compares the signers at the head with want and legacy, and the pool's admission of a
			// zero-price remote BlockSign from each actor with them.
			check := func() {
				t.Helper()
				n := bc.CurrentBlock().NumberU64()
				w := want()
				var legacy map[common.Address]bool
				if !tt.noRecord {
					legacy = legacySigners()
				}
				pool := newPool(core.DefaultTxPoolConfig)
				defer pool.Stop()
				for i, addr := range actors {
					if got := signers.isSigner(addr); got != w[addr] {
						t.Errorf("head #%d: isSigner(%c) = %v, want %v", n, 'A'+i, got, w[addr])
					}
					if legacy != nil && legacy[addr] != w[addr] {
						t.Errorf("head #%d: legacy signer %c = %v, want %v", n, 'A'+i, legacy[addr], w[addr])
					}
					wantErr := core.ErrUnderpriced
					if w[addr] {
						wantErr = nil
					}
					if err := pool.AddRemotesSync([]*types.Transaction{blockSign(keys[i], 0, 0, 200000)})[0]; err != wantErr {
						t.Errorf("head #%d: zero-price BlockSign of %c: err = %v, want %v", n, 'A'+i, err, wantErr)
					}
				}
			}
			// hooks runs each actor's sign hooks for the head on a node of its own: only a signer sends a BlockSign,
			// and a Randomize in the commit phase.
			hooks := func() {
				t.Helper()
				head := bc.CurrentBlock()
				n := head.NumberU64()
				for i, key := range keys {
					wantTxs := 0
					if want()[actors[i]] {
						wantTxs = 1
						if cfg.Viction.IsRandomizerCommitPhase(n % cfg.Posv.Epoch) {
							wantTxs = 2
						}
					}
					if got := signHooks(t, newSignerNode(t, bc, db, key), head); len(got) != wantTxs {
						t.Errorf("head #%d: sign hooks of %c sent %d txs, want %d", n, 'A'+i, len(got), wantTxs)
					}
				}
			}
			// probe checks each other pool path that asks IsSigner, for the sender of key at the head.
			probe := func(name string, key *ecdsa.PrivateKey) {
				t.Helper()
				n, from := bc.CurrentBlock().NumberU64(), crypto.PubkeyToAddress(key.PublicKey)
				eligible := want()[from]
				expect := func(what string, err, ok, notOk error) {
					t.Helper()
					if want := map[bool]error{true: ok, false: notOk}[eligible]; err != want {
						t.Errorf("head #%d, %s (signer %v): %s: err = %v, want %v", n, name, eligible, what, err, want)
					}
				}
				// Intrinsic gas: a priced BlockSign with too little gas.
				pool := newPool(core.DefaultTxPoolConfig)
				expect("intrinsic gas", pool.AddRemotesSync([]*types.Transaction{blockSign(key, 0, 2*params.GWei, params.TxGas)})[0], nil, core.ErrIntrinsicGas)
				pool.Stop()

				// Direct promotion skips the full-pool check that drops the cheaper normal path.
				config := core.DefaultTxPoolConfig
				config.GlobalSlots, config.GlobalQueue = 1, 1
				pool = newPool(config)
				for i := uint64(0); i < 2; i++ {
					tx, err := types.SignTx(types.NewTransaction(nonce(d)+i, x, new(big.Int), params.TxGas, big.NewInt(10*params.GWei), nil), types.LatestSigner(cfg), keyD)
					if err != nil {
						t.Fatal(err)
					}
					if err := pool.AddRemotesSync([]*types.Transaction{tx})[0]; err != nil {
						t.Fatal(err)
					}
				}
				expect("full pool", pool.AddRemotesSync([]*types.Transaction{blockSign(key, 0, 2*params.GWei, 200000)})[0], nil, core.ErrUnderpriced)
				pool.Stop()

				// A zero-price BlockSign: admitted and pending at once, kept by Pending(true) and a higher floor.
				pool = newPool(core.DefaultTxPoolConfig)
				defer pool.Stop()
				tx := blockSign(key, 0, 0, 200000)
				expect("zero price", pool.AddRemote(tx), nil, core.ErrUnderpriced)
				if !eligible {
					return
				}
				if pending, _ := pool.Content(); len(pending[from]) != 1 || pending[from][0].Hash() != tx.Hash() {
					t.Errorf("head #%d, %s: pending right after AddRemote = %v, want the BlockSign", n, name, pending[from])
				}
				if !inPending(pool, tx) {
					t.Errorf("head #%d, %s: Pending(true) dropped the BlockSign", n, name)
				}
				pool.SetGasPrice(big.NewInt(3 * params.GWei))
				if pool.Get(tx.Hash()) == nil || !inPending(pool, tx) {
					t.Errorf("head #%d, %s: a higher floor dropped the BlockSign", n, name)
				}
			}

			for bc.CurrentBlock().NumberU64() < 34 {
				build(nil)
			}
			checkCheckpoint(t, bc.GetHeaderByNumber(20), []common.Address{b, d}, []common.Address{a, c})
			checkCheckpoint(t, bc.GetHeaderByNumber(30), []common.Address{b, d}, nil)
			gap25 := bc.GetHeaderByNumber(25)
			if vs, err := posv.ReadElection(db, gap25.Hash()); err != nil || !common.AreSimilarSlices(vs, []common.Address{a, b, d}) {
				t.Fatalf("election record of #25 = %x (err %v), want %x", vs, err, []common.Address{a, b, d})
			}
			electionKey := func(h *types.Header) []byte { return append([]byte("posv-election-"), h.Hash().Bytes()...) }
			if tt.noRecord {
				if err := db.Delete(electionKey(gap25)); err != nil {
					t.Fatal(err)
				}
			}
			if tt.stale {
				// Older writers stored under this key, and not always the election of this block.
				if err := posv.New(cfg.Posv, db).SetCheckpointSigners(bc, gap25, []common.Address{b, c, d}); err != nil {
					t.Fatal(err)
				}
			}
			check() // #34
			hooks()

			build(nil)
			gap35 := bc.CurrentBlock().Header()
			if vs, err := posv.ReadElection(db, gap35.Hash()); err != nil || !common.AreSimilarSlices(vs, []common.Address{a, c, d}) {
				t.Fatalf("election record of #35 = %x (err %v), want %x", vs, err, []common.Address{a, c, d})
			}
			// The gap snapshot holds the same election, but is never read.
			if snap, err := engine.GetSnapshot(bc, gap35); err != nil || len(snap.SignersNext) != 3 {
				t.Fatalf("gap snapshot of #35 = %v (err %v), want the election", snap, err)
			}
			if tt.noRecord {
				if err := db.Delete(electionKey(gap35)); err != nil {
					t.Fatal(err)
				}
			}
			check() // #35

			// B's BlockSign of #35, remote in one pool and local in another, while B is a signer.
			remote, local := newPool(core.DefaultTxPoolConfig), newPool(core.DefaultTxPoolConfig)
			defer remote.Stop()
			defer local.Stop()
			signB := blockSign(keyB, 0, 0, 200000)
			if err := remote.AddRemotesSync([]*types.Transaction{signB})[0]; err != nil {
				t.Fatalf("remote BlockSign of B at #35: %v", err)
			}
			if err := local.AddLocal(signB); err != nil {
				t.Fatalf("local BlockSign of B at #35: %v", err)
			}

			build(nil)
			check() // #36
			hooks()
			probe("A", keyA)
			probe("B", keyB)
			probe("X", keyX)

			// Past the gap block B's remote BlockSign is no longer exempt: Pending(true) skips it and a higher floor
			// drops it. The local one stays.
			keep := want()[b]
			if got := inPending(remote, signB); got != keep {
				t.Errorf("remote BlockSign of B in Pending(true) at #36 = %v, want %v", got, keep)
			}
			if !inPending(local, signB) {
				t.Errorf("local BlockSign of B missing from Pending(true) at #36")
			}
			remote.SetGasPrice(big.NewInt(2 * params.GWei))
			local.SetGasPrice(big.NewInt(2 * params.GWei))
			if got := remote.Get(signB.Hash()) != nil; got != keep {
				t.Errorf("remote BlockSign of B kept by a higher floor at #36 = %v, want %v", got, keep)
			}
			if local.Get(signB.Hash()) == nil {
				t.Errorf("local BlockSign of B dropped by a higher floor at #36")
			}

			// Heads #36-#39: A and C send a zero-price BlockSign; the next block takes Pending(true).
			for n := uint64(36); n <= 39; n++ {
				if n > 36 {
					check()
				}
				pool := newPool(core.DefaultTxPoolConfig)
				signs := []*types.Transaction{blockSign(keyA, 0, 0, 200000), blockSign(keyC, 0, 0, 200000)}
				wantErr, wantLen := error(nil), len(signs)
				if tt.noRecord {
					wantErr, wantLen = core.ErrUnderpriced, 0
				}
				admitted := map[common.Hash]bool{}
				for i, tx := range signs {
					err := pool.AddRemotesSync([]*types.Transaction{tx})[0]
					if err != wantErr {
						t.Fatalf("head #%d: BlockSign %d: err = %v, want %v", n, i, err, wantErr)
					}
					admitted[tx.Hash()] = err == nil
				}
				pending, err := pool.Pending(true)
				pool.Stop()
				if err != nil {
					t.Fatal(err)
				}
				var txs types.Transactions
				for _, list := range pending {
					txs = append(txs, list...)
				}
				if len(txs) != wantLen {
					t.Fatalf("head #%d: Pending(true) = %v, want the admitted BlockSigns", n, pending)
				}
				block := build(txs)
				receipts := bc.GetReceiptsByHash(block.Hash())
				for i, tx := range block.Transactions() {
					if !admitted[tx.Hash()] || receipts[i].Status != types.ReceiptStatusSuccessful {
						t.Fatalf("block #%d: tx %d is not a successful admitted BlockSign", block.NumberU64(), i)
					}
				}
			}
			cp := bc.CurrentBlock().Header()
			if tt.noRecord {
				checkCheckpoint(t, cp, []common.Address{d}, []common.Address{a, c})
			} else {
				checkCheckpoint(t, cp, []common.Address{a, c, d}, nil)
			}
			check() // #40
			hooks()
			build(nil)
			check() // #41

			// Importing the checkpoint recorded the missing election from the gap block's own state.
			if vs, err := posv.ReadElection(db, gap35.Hash()); err != nil || !common.AreSimilarSlices(vs, []common.Address{a, c, d}) {
				t.Fatalf("election of #35 after checkpoint #40 = %x (err %v), want A, C, D", vs, err)
			}
			build(nil)
			check() // #42
		})
	}
}
