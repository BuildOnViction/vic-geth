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
	"math/big"
	"testing"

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
)

// canonicalView hides BlockChain.GetAncestor, so posv.Ancestry falls back to the
// canonical header of each number: the lookups PenalizeValidatorsDefault did before.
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
	st, _ := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	code, addr, _, err := runtime.Create(bin, &runtime.Config{State: st, GasLimit: 10000000})
	if err != nil {
		t.Fatal(err)
	}
	slot := common.BigToHash(big.NewInt(2)) // BlockSigner.epochNumber, zero for Randomize
	return code, map[common.Hash]common.Hash{slot: st.GetState(addr, slot)}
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

// fields returns checkpoint #1800 on parent as the real backend computes its penalties
// and attestors from st (nil: head state), and the chain view chain.
func (e *branchEnv) fields(t *testing.T, chain consensus.ChainReader, parent *types.Block, st *state.StateDB) (penalties, attestors []byte) {
	header := &types.Header{Number: big.NewInt(1800), ParentHash: parent.Hash()}
	p, err := e.node.PosvGetPenalties(header, nil, e.config, e.posvConfig, e.victionConfig, chain, st)
	if err != nil {
		t.Fatal(err)
	}
	a, err := e.node.PosvGetAttestors(header, e.attestorVals, e.victionConfig, st)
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
		st           *state.StateDB
		wantP, wantA []byte
		accept       bool
	}{
		{e.parentA, e.stateA, e.penaltiesA, e.attestorsA, true},
		{e.parentB, e.stateB, e.penaltiesB, e.attestorsB, true},
		{e.parentB, e.stateA, e.penaltiesB, e.attestorsB, false}, // B's checkpoint, A's state
		{e.parentA, e.stateB, e.penaltiesA, e.attestorsA, false}, // A's checkpoint, B's state
	} {
		p, a := e.fields(t, e.bc, c.parent, c.st)
		t.Logf("RESULT path %s state %s: penalties %v attestors %v", names[c.parent], states[c.st], posv.DecodePenaltiesFromHeader(p), posv.DecodeAttestorsFromHeader(a))
		if got := accepts(p, a, c.wantP, c.wantA); got != c.accept {
			t.Errorf("checkpoint on %s with state %s: accepted %v, want %v", names[c.parent], states[c.st], got, c.accept)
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
	if p, a := e.fields(t, view, e.parentB, nil); !accepts(p, a, e.penaltiesA, e.attestorsA) {
		t.Errorf("canonical lookups, head state: B gives %v, want A's fields", posv.DecodePenaltiesFromHeader(p))
	}
}

// TestPosvPreTIPSigningCheckpointLinear: on the canonical branch the headers of the
// checkpoint's path are the canonical ones, so penalties and attestors are byte for byte
// those of the lookups by canonical number, with the parent state and with the head state.
func TestPosvPreTIPSigningCheckpointLinear(t *testing.T) {
	e := newBranchEnv(t)
	for _, st := range []*state.StateDB{e.stateA, nil} {
		p, a := e.fields(t, e.bc, e.parentA, st)
		wantP, wantA := e.fields(t, canonicalView{e.bc}, e.parentA, st)
		if !bytes.Equal(p, wantP) || !bytes.Equal(a, wantA) || !bytes.Equal(p, e.penaltiesA) || !bytes.Equal(a, e.attestorsA) {
			t.Errorf("state %v: own path %x/%x, canonical %x/%x, want %x/%x", st != nil, p, a, wantP, wantA, e.penaltiesA, e.attestorsA)
		}
	}
}
