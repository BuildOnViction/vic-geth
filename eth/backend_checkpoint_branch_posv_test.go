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
	"bytes"
	"crypto/ecdsa"
	"errors"
	"math/big"
	"strconv"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/consensus/posv"
	blocksigner "github.com/ethereum/go-ethereum/contracts/blocksigner/contract"
	randomize "github.com/ethereum/go-ethereum/contracts/randomize/contract"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/runtime"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/internal/victionapi"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/trie"
)

// canonicalView hides BlockChain.GetAncestor, so posv.Ancestry falls back to the
// canonical header of each number, as lookups by canonical number would.
type canonicalView struct{ consensus.ChainReader }

// branchEnv is a chain with two branches A and B from #1699 that give checkpoint #1800
// other pre-TIPSigning penalties and attestors. Epoch 900 so the real Randomize contract
// takes secrets at #1700-#1749 and openings from #1750; checkpoint #900 lists v1-v3.
// TIP2019 at #1720 with sign interval 2. v3 signs odd #1001, which counts before TIP2019.
// A: v1 signs #1710, v2 only odd #1751 (ignored), randoms v1 5, v2 7: penalties [v2].
// B: v2 signs #1712, v1 only odd #1753 (ignored), randoms v1 11, v2 2: penalties [v1].
// A is two blocks longer, so it is canonical and B a side branch with its states.
type branchEnv struct {
	node                   *Ethereum
	bc                     *core.BlockChain
	config                 *params.ChainConfig
	posvConfig             *params.PosvConfig
	victionConfig          *params.VictionConfig
	v1, v2, v3             common.Address
	parentA, parentB       *types.Block // #1799 of each branch
	stateA, stateB         *state.StateDB
	penaltiesA, penaltiesB []byte
	attestorsA, attestorsB []byte
	attestorVals           []common.Address
}

func deployedCode(t *testing.T, bin []byte) ([]byte, map[common.Hash]common.Hash) {
	statedb, _ := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	code, addr, _, err := runtime.Create(bin, &runtime.Config{State: statedb, GasLimit: 10000000})
	if err != nil {
		t.Fatal(err)
	}
	slot := common.BigToHash(big.NewInt(2)) // BlockSigner.epochNumber, zero for Randomize
	return code, map[common.Hash]common.Hash{slot: statedb.GetState(addr, slot)}
}

func newBranchEnv(t *testing.T) *branchEnv {
	keys := make([]*ecdsa.PrivateKey, 3)
	alloc := core.GenesisAlloc{}
	for i := range keys {
		keys[i], _ = crypto.ToECDSA(common.LeftPadBytes([]byte{byte(i + 1)}, 32))
		alloc[crypto.PubkeyToAddress(keys[i].PublicKey)] = core.GenesisAccount{Balance: big.NewInt(params.Ether)}
	}
	e := &branchEnv{
		v1: crypto.PubkeyToAddress(keys[0].PublicKey), v2: crypto.PubkeyToAddress(keys[1].PublicKey), v3: crypto.PubkeyToAddress(keys[2].PublicKey),
		posvConfig: &params.PosvConfig{Epoch: 900, Gap: 5},
		victionConfig: &params.VictionConfig{ValidatorSignInterval: 2,
			ValidatorBlockSignContract: common.HexToAddress("0x89"), RandomizerContract: common.HexToAddress("0x90")},
	}
	e.attestorVals = []common.Address{e.v1, e.v2, e.v3}
	e.config = &params.ChainConfig{ChainID: big.NewInt(1), HomesteadBlock: big.NewInt(0), EIP150Block: big.NewInt(0),
		EIP155Block: big.NewInt(0), EIP158Block: big.NewInt(0), ByzantiumBlock: big.NewInt(0), ConstantinopleBlock: big.NewInt(0),
		PetersburgBlock: big.NewInt(0), IstanbulBlock: big.NewInt(0), TIP2019Block: big.NewInt(1720), Ethash: new(params.EthashConfig)}
	signerArg := common.LeftPadBytes(big.NewInt(int64(e.posvConfig.Epoch)).Bytes(), 32)
	code, storage := deployedCode(t, append(common.FromHex(blocksigner.BlockSignerBin), signerArg...))
	alloc[e.victionConfig.ValidatorBlockSignContract] = core.GenesisAccount{Balance: new(big.Int), Code: code, Storage: storage}
	code, _ = deployedCode(t, common.FromHex(randomize.RandomizeBin))
	alloc[e.victionConfig.RandomizerContract] = core.GenesisAccount{Balance: new(big.Int), Code: code}

	db := rawdb.NewMemoryDatabase()
	genesis := (&core.Genesis{Config: e.config, Alloc: alloc}).MustCommit(db)
	send := func(gen *core.BlockGen, key *ecdsa.PrivateKey, to common.Address, data []byte) {
		tx := types.NewTransaction(gen.TxNonce(crypto.PubkeyToAddress(key.PublicKey)), to, new(big.Int), 500000, new(big.Int), data)
		signed, err := types.SignTx(tx, types.HomesteadSigner{}, key)
		if err != nil {
			t.Fatal(err)
		}
		gen.AddTx(signed)
	}
	sign := func(gen *core.BlockGen, key *ecdsa.PrivateKey) {
		prev := gen.PrevBlock(-1)
		send(gen, key, e.victionConfig.ValidatorBlockSignContract, victionapi.CreateBlockSignData(prev.Number(), prev.Hash()))
	}
	trunk, _ := core.GenerateChain(e.config, genesis, ethash.NewFullFaker(), db, 1699, func(i int, gen *core.BlockGen) {
		switch i + 1 {
		case 900:
			gen.SetExtra(checkpointExtra(e.attestorVals))
		case 1002:
			sign(gen, keys[2])
		}
	})
	branch := func(n int, coinbase byte, signs map[uint64]*ecdsa.PrivateKey, randoms []string) types.Blocks {
		opening := bytes.Repeat([]byte{coinbase}, 32)
		blocks, receipts := core.GenerateChain(e.config, trunk[len(trunk)-1], ethash.NewFullFaker(), db, n, func(i int, gen *core.BlockGen) {
			gen.SetCoinbase(common.BytesToAddress([]byte{coinbase}))
			number := uint64(i) + 1700
			for v, r := range randoms {
				switch number {
				case 1700:
					secret, err := victionapi.EncryptAesCfb(opening, r)
					if err != nil {
						t.Fatal(err)
					}
					send(gen, keys[v], e.victionConfig.RandomizerContract, victionapi.CreateSetRandomizeSecretData([]byte(secret)))
				case 1760:
					send(gen, keys[v], e.victionConfig.RandomizerContract, victionapi.CreateSetRandomizeOpeningData(opening))
				}
			}
			if key, ok := signs[number-1]; ok {
				sign(gen, key)
			}
		})
		for _, rs := range receipts {
			for _, r := range rs {
				if r.Status != types.ReceiptStatusSuccessful {
					t.Fatalf("branch %x: a contract call failed", coinbase)
				}
			}
		}
		return blocks
	}
	blocksA := branch(102, 0xa, map[uint64]*ecdsa.PrivateKey{1710: keys[0], 1751: keys[1]}, []string{"5", "7"})
	blocksB := branch(100, 0xb, map[uint64]*ecdsa.PrivateKey{1712: keys[1], 1753: keys[0]}, []string{"11", "2"})

	bc, err := core.NewBlockChain(db, nil, e.config, ethash.NewFullFaker(), vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bc.Stop)
	for _, blocks := range []types.Blocks{trunk, blocksB, blocksA} {
		if n, err := bc.InsertChain(blocks); err != nil {
			t.Fatalf("insert #%d: %v", blocks[n].NumberU64(), err)
		}
	}
	if bc.CurrentBlock().Hash() != blocksA[len(blocksA)-1].Hash() {
		t.Fatal("branch A is not canonical")
	}
	e.bc, e.node = bc, &Ethereum{blockchain: bc}
	e.parentA, e.parentB = blocksA[99], blocksB[99]
	if e.stateA, err = bc.StateAt(e.parentA.Root()); err != nil {
		t.Fatal(err)
	}
	if e.stateB, err = bc.StateAt(e.parentB.Root()); err != nil {
		t.Fatal(err)
	}
	e.penaltiesA = posv.EncodePenaltiesForHeader([]common.Address{e.v2})
	e.penaltiesB = posv.EncodePenaltiesForHeader([]common.Address{e.v1})
	attestors := func(randoms ...int64) []byte {
		a, err := victionapi.GetAttestorsFromRandomize(randoms, int64(len(randoms)))
		if err != nil {
			t.Fatal(err)
		}
		return posv.EncodeAttestorsForHeader(a)
	}
	e.attestorsA, e.attestorsB = attestors(5, 7, 0), attestors(11, 2, 0)
	if bytes.Equal(e.attestorsA, e.attestorsB) {
		t.Fatal("branches give the same attestors")
	}
	return e
}

// fields returns the penalties and attestors of checkpoint #1800 on parent, as the real
// backend computes them from statedb (nil: parent's post-state) through chain.
func (e *branchEnv) fields(t *testing.T, chain consensus.ChainReader, parent *types.Block, statedb *state.StateDB) (penalties, attestors []byte) {
	header := &types.Header{Number: big.NewInt(1800), ParentHash: parent.Hash()}
	p, err := e.node.PosvGetPenalties(header, nil, e.config, e.posvConfig, e.victionConfig, chain, statedb)
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.node.PosvGetAttestors(header, e.attestorVals, e.victionConfig, statedb)
	if err != nil {
		t.Fatal(err)
	}
	return posv.EncodePenaltiesForHeader(p), posv.EncodeAttestorsForHeader(a)
}

// TestPosvPreTIPSigningCheckpointOwnBranch: each branch's checkpoint is recomputed from
// its parent state and its own headers, so the honest checkpoint of the side branch is
// accepted and fields copied from the other branch are not. Before, the headers came by
// canonical number: the side branch's own signers were looked up under A's block hashes.
func TestPosvPreTIPSigningCheckpointOwnBranch(t *testing.T) {
	e := newBranchEnv(t)
	accepts := func(gotP, gotA, wantP, wantA []byte) bool {
		return bytes.Equal(gotP, wantP) && bytes.Equal(gotA, wantA)
	}
	names := map[*types.Block]string{e.parentA: "A", e.parentB: "B"}
	states := map[*state.StateDB]string{e.stateA: "A", e.stateB: "B"}
	for _, c := range []struct {
		parent       *types.Block
		statedb      *state.StateDB
		wantP, wantA []byte
		accept       bool
	}{
		{e.parentA, e.stateA, e.penaltiesA, e.attestorsA, true},
		{e.parentB, e.stateB, e.penaltiesB, e.attestorsB, true},
		{e.parentB, e.stateA, e.penaltiesB, e.attestorsB, false}, // B's checkpoint, A's state
		{e.parentA, e.stateB, e.penaltiesA, e.attestorsA, false}, // A's checkpoint, B's state
	} {
		p, a := e.fields(t, e.bc, c.parent, c.statedb)
		if got := accepts(p, a, c.wantP, c.wantA); got != c.accept {
			t.Errorf("checkpoint on %s with state %s: accepted %v, want %v", names[c.parent], states[c.statedb], got, c.accept)
		}
	}
	// B forged with A's fields, or with the penalties B's state gives under A's headers.
	both := posv.EncodePenaltiesForHeader([]common.Address{e.v1, e.v2})
	if p, a := e.fields(t, e.bc, e.parentB, e.stateB); accepts(p, a, e.penaltiesA, e.attestorsA) || accepts(p, a, both, e.attestorsB) {
		t.Error("forged checkpoint on B accepted")
	}

	// The lookups by canonical number read A's headers for B: B's signers count for no
	// block, so B's honest checkpoint is rejected with its own state, and with the head
	// state (A's) a checkpoint on B carrying A's fields is accepted.
	view := canonicalView{e.bc}
	if p, a := e.fields(t, view, e.parentB, e.stateB); accepts(p, a, e.penaltiesB, e.attestorsB) {
		t.Error("canonical lookups: B accepted with B's state, want rejected")
	}
	if p, a := e.fields(t, view, e.parentB, e.stateA); !accepts(p, a, e.penaltiesA, e.attestorsA) {
		t.Errorf("canonical lookups, A's state: B gives %v, want A's fields", posv.DecodePenaltiesFromHeader(p))
	}
}

// TestPosvPreTIPSigningCheckpointLinear: on the canonical branch the headers of the
// checkpoint's path are the canonical ones, so penalties and attestors are byte for byte
// those of the lookups by canonical number, with the parent state given or read by the backend.
func TestPosvPreTIPSigningCheckpointLinear(t *testing.T) {
	e := newBranchEnv(t)
	for _, statedb := range []*state.StateDB{e.stateA, nil} {
		p, a := e.fields(t, e.bc, e.parentA, statedb)
		wantP, wantA := e.fields(t, canonicalView{e.bc}, e.parentA, statedb)
		if !bytes.Equal(p, wantP) || !bytes.Equal(a, wantA) || !bytes.Equal(p, e.penaltiesA) || !bytes.Equal(a, e.attestorsA) {
			t.Errorf("state %v: own path %x/%x, canonical %x/%x, want %x/%x", statedb != nil, p, a, wantP, wantA, e.penaltiesA, e.attestorsA)
		}
	}
}

// TestPosvPreTIPSigningCheckpointParentState: without a given state the backend reads the
// post-state of the checkpoint's own parent, so side branch B gets B's fields while A is
// the head. A checkpoint whose parent is unknown gets an error, not the head state's fields.
func TestPosvPreTIPSigningCheckpointParentState(t *testing.T) {
	e := newBranchEnv(t)
	for _, c := range []struct {
		name         string
		parent       *types.Block
		wantP, wantA []byte
	}{
		{"A", e.parentA, e.penaltiesA, e.attestorsA},
		{"B", e.parentB, e.penaltiesB, e.attestorsB},
	} {
		if p, a := e.fields(t, e.bc, c.parent, nil); !bytes.Equal(p, c.wantP) || !bytes.Equal(a, c.wantA) {
			t.Errorf("checkpoint on %s: penalties %v attestors %x, want %v %x", c.name,
				posv.DecodePenaltiesFromHeader(p), a, posv.DecodePenaltiesFromHeader(c.wantP), c.wantA)
		}
	}
	orphan := &types.Header{Number: big.NewInt(1800), ParentHash: common.Hash{1}}
	if _, err := e.node.PosvGetPenalties(orphan, nil, e.config, e.posvConfig, e.victionConfig, e.bc, nil); err == nil {
		t.Error("penalties of a checkpoint with an unknown parent: no error")
	}
	if _, err := e.node.PosvGetAttestors(orphan, e.attestorVals, e.victionConfig, nil); err == nil {
		t.Error("attestors of a checkpoint with an unknown parent: no error")
	}
}

// attestorStateBackend runs the node's own penalties and attestors, and skips rewards.
type attestorStateBackend struct{ posvComebackBackend }

func (b attestorStateBackend) PosvGetAttestors(h *types.Header, vs []common.Address, vc *params.VictionConfig, statedb *state.StateDB) ([]int64, error) {
	return b.Ethereum.PosvGetAttestors(h, vs, vc, statedb)
}

// forkCheckpointEnv is two nodes whose branches split after #7: X on node A and Y on node
// B write different randomize secrets at #9, so checkpoints #10x and #10y carry different
// attestors. Node A also stores Y's #8 and #9, with their state, as a lighter side branch.
type forkCheckpointEnv struct {
	gspec        *core.Genesis
	keys         []*ecdsa.PrivateKey
	nodeA, nodeB *Ethereum
	trunk        types.Blocks // #1..#7
	x10, y10     *types.Block
	y8, y9       *types.Block
}

func newForkCheckpointEnv(t *testing.T) *forkCheckpointEnv {
	keys := make([]*ecdsa.PrivateKey, 4) // validators, and the sender of the 0x90 writes
	addrs := make([]common.Address, 4)
	for i := range keys {
		keys[i], _ = crypto.GenerateKey()
		addrs[i] = crypto.PubkeyToAddress(keys[i].PublicKey)
	}
	validators := addrs[:3]
	randomizer := common.HexToAddress("0x90")
	alloc := core.GenesisAlloc{
		common.HexToAddress("0x88"): {Balance: new(big.Int), Nonce: 1, Code: comebackStoreCode, Storage: candidateSlots(validators)},
		randomizer:                  {Balance: new(big.Int), Nonce: 1, Code: comebackStoreCode},
	}
	for _, a := range addrs {
		alloc[a] = core.GenesisAccount{Balance: big.NewInt(params.Ether)}
	}
	cfg := &params.ChainConfig{
		ChainID: big.NewInt(89), HomesteadBlock: big.NewInt(0), EIP150Block: big.NewInt(0), EIP155Block: big.NewInt(0),
		EIP158Block: big.NewInt(0), ByzantiumBlock: big.NewInt(0), ConstantinopleBlock: big.NewInt(0), PetersburgBlock: big.NewInt(0),
		IstanbulBlock: big.NewInt(0), TIP2019Block: big.NewInt(0), TIPSigningBlock: big.NewInt(0), TIPRandomizeBlock: big.NewInt(0),
		TIPGasPriceBlock: big.NewInt(0),
		Posv:             &params.PosvConfig{Period: 1, Epoch: 10, Gap: 2},
		Viction: &params.VictionConfig{
			ValidatorContract: common.HexToAddress("0x88"), ValidatorMaxCount: 150, ValidatorBlockSignContract: common.HexToAddress("0x89"),
			ValidatorSignInterval: 2, ValidatorMinBlockPerEpochCount: 1, PenaltyEpochCount: 1, PenaltyComebackBlockCount: 4,
			RandomizerContract: randomizer, RandomizerCommitNthBlock: 4, RandomizerRevealNthBlock: 6, RandomizerFinaleNthBlock: 10,
		},
	}
	e := &forkCheckpointEnv{keys: keys, gspec: &core.Genesis{Config: cfg, ExtraData: checkpointExtra(validators),
		GasLimit: params.GenesisGasLimit, Difficulty: big.NewInt(1), Timestamp: uint64(time.Now().Unix()) - 3600, Alloc: alloc}}
	var engineA, engineB *posv.Posv
	e.nodeA, engineA = e.newNode(t)
	e.nodeB, engineB = e.newNode(t)

	// build seals a block on parent with validator key, prepared on bc.
	build := func(bc *core.BlockChain, engine *posv.Posv, parent *types.Block, key int, txs types.Transactions) *types.Block {
		t.Helper()
		engine.Authorize(addrs[key], nil)
		header := &types.Header{ParentHash: parent.Hash(), Number: new(big.Int).Add(parent.Number(), common.Big1), GasLimit: parent.GasLimit()}
		if err := engine.Prepare(bc, header); err != nil {
			t.Fatalf("#%d prepare: %v", header.Number, err)
		}
		header.Time = parent.Time() + cfg.Posv.Period
		st, err := bc.StateAt(parent.Root())
		if err != nil {
			t.Fatal(err)
		}
		receipts, _, used, err := bc.Processor().Process(types.NewBlock(header, txs, nil, nil, trie.NewStackTrie(nil)), st, nil, vm.Config{})
		if err != nil {
			t.Fatalf("#%d process: %v", header.Number, err)
		}
		header.GasUsed, header.Root = used, st.IntermediateRoot(true)
		return e.seal(t, types.NewBlock(header, txs, nil, receipts, trie.NewStackTrie(nil)), key)
	}
	// randomizeTx writes one secret and its opening per validator into 0x90, so that
	// validator i submits randoms[i].
	randomizeTx := func(bc *core.BlockChain, parent *types.Block, randoms []int64) *types.Transaction {
		t.Helper()
		var data []byte
		for i, v := range validators {
			var opening [32]byte
			copy(opening[:], crypto.Keccak256([]byte{byte(i), byte(randoms[i])}))
			enc, err := victionapi.EncryptAesCfb(opening[:], strconv.FormatInt(randoms[i], 10))
			if err != nil {
				t.Fatal(err)
			}
			var secret common.Hash
			copy(secret[32-len(enc):], enc)
			secrets := state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(0), v.Hash().Bytes())
			openingSlot := state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(1), v.Hash().Bytes())
			for _, kv := range [][2]common.Hash{
				{secrets.Hash(), common.BigToHash(common.Big1)},
				{state.StorageLocationOfDynamicArrayElement(secrets, 0, 256).Hash(), secret},
				{openingSlot.Hash(), common.BytesToHash(opening[:])},
			} {
				data = append(append(data, kv[0][:]...), kv[1][:]...)
			}
		}
		st, err := bc.StateAt(parent.Root())
		if err != nil {
			t.Fatal(err)
		}
		tx, err := types.SignTx(types.NewTransaction(st.GetNonce(addrs[3]), randomizer, new(big.Int), 2000000, new(big.Int), data), types.NewEIP155Signer(cfg.ChainID), keys[3])
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}
	insert := func(n *Ethereum, blocks ...*types.Block) {
		t.Helper()
		if _, err := n.blockchain.InsertChain(blocks); err != nil {
			t.Fatalf("insert #%d: %v", blocks[0].NumberU64(), err)
		}
	}

	parent := e.nodeA.blockchain.Genesis()
	for n := uint64(1); n <= 7; n++ {
		b := build(e.nodeA.blockchain, engineA, parent, int(n%3), nil)
		insert(e.nodeA, b)
		insert(e.nodeB, b)
		e.trunk = append(e.trunk, b)
		parent = b
	}
	// Randoms whose attestor orders differ between the branches.
	randX, randY := []int64{11, 22, 33}, []int64{11, 22, 34}
	order := func(r []int64) string {
		a, err := victionapi.GetAttestorsFromRandomize(r, int64(len(r)))
		if err != nil {
			t.Fatal(err)
		}
		return common.Bytes2Hex(posv.EncodeAttestorsForHeader(a))
	}
	for order(randY) == order(randX) {
		randY[2]++
	}
	x8 := build(e.nodeA.blockchain, engineA, parent, 2, nil)
	insert(e.nodeA, x8)
	x9 := build(e.nodeA.blockchain, engineA, x8, 0, types.Transactions{randomizeTx(e.nodeA.blockchain, x8, randX)})
	insert(e.nodeA, x9)
	e.x10 = build(e.nodeA.blockchain, engineA, x9, 1, nil)
	e.y8 = build(e.nodeB.blockchain, engineB, parent, 0, nil)
	insert(e.nodeB, e.y8)
	e.y9 = build(e.nodeB.blockchain, engineB, e.y8, 2, types.Transactions{randomizeTx(e.nodeB.blockchain, e.y8, randY)})
	insert(e.nodeB, e.y9)
	e.y10 = build(e.nodeB.blockchain, engineB, e.y9, 1, nil)
	if bytes.Equal(e.x10.Header().NewAttestors, e.y10.Header().NewAttestors) {
		t.Fatalf("both branches give attestors %x: the test needs them to differ", e.x10.Header().NewAttestors)
	}
	return e
}

// newNode returns a node of its own database and chain whose engine runs the node's own
// penalties and attestors.
func (e *forkCheckpointEnv) newNode(t *testing.T) (*Ethereum, *posv.Posv) {
	node, engine, _ := newComebackNode(t, e.gspec)
	engine.SetBackend(attestorStateBackend{posvComebackBackend{node}})
	return node, engine
}

// seal signs block's header with validator key.
func (e *forkCheckpointEnv) seal(t *testing.T, block *types.Block, key int) *types.Block {
	t.Helper()
	header := block.Header()
	sig, err := crypto.Sign(posv.SealHash(header).Bytes(), e.keys[key])
	if err != nil {
		t.Fatal(err)
	}
	copy(header.Extra[len(header.Extra)-posv.ExtraSeal:], sig)
	return block.WithSeal(header)
}

// TestPosvCheckpointHeaderOnSideBranch: the header path (fetcher, header-only import) checks
// a checkpoint against its own parent's state. Node A, with X as head, accepts the honest
// #10y of side branch Y and rejects #10y carrying X's attestors. Before, A recomputed the
// attestors from its head state and got both answers the other way round.
func TestPosvCheckpointHeaderOnSideBranch(t *testing.T) {
	e := newForkCheckpointEnv(t)
	bcA, engineA := e.nodeA.blockchain, e.nodeA.engine
	// Canonical tip: the parent is the head, so its state is the one read before too.
	if err := engineA.VerifyHeader(bcA, e.x10.Header(), false); err != nil {
		t.Fatalf("#10x rejected on its own branch: %v", err)
	}
	for _, blocks := range []types.Blocks{{e.x10}, {e.y8, e.y9}} {
		if _, err := bcA.InsertChain(blocks); err != nil {
			t.Fatalf("insert #%d: %v", blocks[0].NumberU64(), err)
		}
	}
	if bcA.CurrentBlock().Hash() != e.x10.Hash() || !bcA.HasState(e.y9.Root()) {
		t.Fatal("node A does not hold X as head and Y's #9 with its state")
	}
	if err := e.nodeB.engine.VerifyHeader(e.nodeB.blockchain, e.y10.Header(), false); err != nil {
		t.Fatalf("#10y rejected on its own branch: %v", err)
	}
	if err := engineA.VerifyHeader(bcA, e.y10.Header(), false); err != nil {
		t.Errorf("#10y rejected by the node on the other branch: %v", err)
	}
	forged := e.y10.Header()
	forged.NewAttestors = e.x10.Header().NewAttestors
	forgedBlock := e.seal(t, types.NewBlockWithHeader(forged), 1)
	for name, n := range map[string]*Ethereum{"A": e.nodeA, "B": e.nodeB} {
		err := n.engine.VerifyHeader(n.blockchain, forgedBlock.Header(), false)
		if err == nil || errors.Is(err, posv.ErrCheckpointDataUnavailable) {
			t.Errorf("node %s: #10y with X's attestors: err %v, want an invalid checkpoint", name, err)
		}
	}
}

// TestPosvCheckpointHeaderWithoutParentState: a checkpoint whose parent has no state here is
// unavailable data, not an invalid block, whether the parent comes in the same header batch,
// which then writes nothing, or is stored header-only. The block import of the same chain,
// as full sync does it, still passes the checkpoint, after which the header path accepts it too.
func TestPosvCheckpointHeaderWithoutParentState(t *testing.T) {
	e := newForkCheckpointEnv(t)
	node, _ := e.newNode(t)
	bc, engine := node.blockchain, node.engine
	blocks := append(append(types.Blocks{}, e.trunk...), e.y8, e.y9, e.y10)
	headers := make([]*types.Header, len(blocks))
	for i, b := range blocks {
		headers[i] = b.Header()
	}
	n, err := bc.InsertHeaderChain(headers, 1)
	if n != 9 || !errors.Is(err, posv.ErrCheckpointDataUnavailable) {
		t.Fatalf("header batch: n=%d err=%v, want n=9 and data unavailable", n, err)
	}
	if head := bc.CurrentHeader().Number.Uint64(); head != 0 {
		t.Fatalf("failed header batch wrote up to #%d", head)
	}
	if _, err := bc.InsertHeaderChain(headers[:9], 1); err != nil {
		t.Fatalf("headers #1..#9y: %v", err)
	}
	if err := engine.VerifyHeader(bc, e.y10.Header(), false); !errors.Is(err, posv.ErrCheckpointDataUnavailable) {
		t.Errorf("parent stored header-only: err %v, want data unavailable", err)
	}
	if n, err := bc.InsertChain(blocks); err != nil {
		t.Fatalf("block import #%d: %v", blocks[n].NumberU64(), err)
	}
	if bc.CurrentBlock().Hash() != e.y10.Hash() {
		t.Fatalf("head #%d, want #10y", bc.CurrentBlock().NumberU64())
	}
	if err := engine.VerifyHeader(bc, e.y10.Header(), false); err != nil {
		t.Errorf("after import: %v", err)
	}
}
