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
	"math/big"
	"reflect"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
)

// TestCheckpointFieldsFromGivenState runs the real PenalizeValidatorsDefault (before
// TIPSigning) and GetAttestorsFromState with an explicit state, as block import passes the
// checkpoint's parent state (#156). With the head at the parent the result equals the
// head-state result; an older state gives that state's answer, so the argument is used.
func TestCheckpointFieldsFromGivenState(t *testing.T) {
	var (
		blockSigner = common.HexToAddress("0x89")
		randomizer  = common.HexToAddress("0x90")
		v1          = common.HexToAddress("0xa1")
		v2          = common.HexToAddress("0xa2")
		// Stores calldata word 1 at the storage slot in calldata word 0.
		storeCode  = []byte{0x60, 0x20, 0x35, 0x60, 0x00, 0x35, 0x55, 0x00}
		bankKey, _ = crypto.GenerateKey()
		bank       = crypto.PubkeyToAddress(bankKey.PublicKey)
		opening    = common.HexToHash("0x0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20")
	)
	config := &params.ChainConfig{ChainID: big.NewInt(1), HomesteadBlock: big.NewInt(0), EIP150Block: big.NewInt(0),
		EIP155Block: big.NewInt(0), EIP158Block: big.NewInt(0), ByzantiumBlock: big.NewInt(0), ConstantinopleBlock: big.NewInt(0),
		PetersburgBlock: big.NewInt(0), IstanbulBlock: big.NewInt(0), Ethash: new(params.EthashConfig)}
	posvConfig := &params.PosvConfig{Epoch: 10, Gap: 5}
	victionConfig := &params.VictionConfig{ValidatorSignInterval: 1, ValidatorBlockSignContract: blockSigner, RandomizerContract: randomizer}
	gspec := &core.Genesis{Config: config, Alloc: core.GenesisAlloc{
		bank:        {Balance: big.NewInt(params.Ether)},
		blockSigner: {Balance: new(big.Int), Code: storeCode},
		randomizer:  {Balance: new(big.Int), Code: storeCode},
	}}
	db := rawdb.NewMemoryDatabase()
	genesis := gspec.MustCommit(db)

	secret := func(n string) common.Hash {
		enc, err := EncryptAesCfb(opening[:], n)
		if err != nil {
			t.Fatal(err)
		}
		return common.BytesToHash([]byte(enc))
	}
	// #19 records v1 as signer of #18 and the randomize secrets of v1 (5) and v2 (7).
	blocks, _ := core.GenerateChain(config, genesis, ethash.NewFullFaker(), db, 19, func(i int, gen *core.BlockGen) {
		number := i + 1
		if number == 10 {
			extra := append(make([]byte, posv.ExtraVanity), append(v1.Bytes(), v2.Bytes()...)...)
			gen.SetExtra(append(extra, make([]byte, posv.ExtraSeal)...))
		}
		if number != 19 {
			return
		}
		signers := state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(0), gen.PrevBlock(-1).Hash().Bytes())
		writes := [][2]common.Hash{
			{signers.Hash(), common.BigToHash(big.NewInt(1))},
			{state.StorageLocationOfDynamicArrayElement(signers, 0, 160).Hash(), v1.Hash()},
		}
		send := func(to common.Address, w [][2]common.Hash) {
			for _, kv := range w {
				tx := types.NewTransaction(gen.TxNonce(bank), to, new(big.Int), 100000, big.NewInt(1), append(kv[0].Bytes(), kv[1].Bytes()...))
				signed, err := types.SignTx(tx, types.HomesteadSigner{}, bankKey)
				if err != nil {
					t.Fatal(err)
				}
				gen.AddTx(signed)
			}
		}
		send(blockSigner, writes)
		for v, n := range map[common.Address]string{v1: "5", v2: "7"} {
			secrets := state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(0), v.Hash().Bytes())
			send(randomizer, [][2]common.Hash{
				{secrets.Hash(), common.BigToHash(big.NewInt(1))},
				{state.StorageLocationOfDynamicArrayElement(secrets, 0, 256).Hash(), secret(n)},
				{state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(1), v.Hash().Bytes()).Hash(), opening},
			})
		}
	})
	bc, err := core.NewBlockChain(db, nil, config, ethash.NewFullFaker(), vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer bc.Stop()
	if n, err := bc.InsertChain(blocks); err != nil {
		t.Fatalf("insert #%d: %v", n+1, err)
	}
	parent, older := blocks[18], blocks[17]
	if bc.CurrentBlock().Hash() != parent.Hash() {
		t.Fatal("head is not the checkpoint's parent")
	}
	parentState, err := bc.StateAt(parent.Root())
	if err != nil {
		t.Fatal(err)
	}
	olderState, err := bc.StateAt(older.Root())
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := &types.Header{Number: big.NewInt(20), ParentHash: parent.Hash()}
	penalties := func(st *state.StateDB) []common.Address {
		got, err := PenalizeValidatorsDefault(checkpoint, config, posvConfig, victionConfig, bc, bc, st)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	head, fromParent, fromOlder := penalties(nil), penalties(parentState), penalties(olderState)
	t.Logf("RESULT penalties: head %v, parent state %v, #18 state %v", head, fromParent, fromOlder)
	if !reflect.DeepEqual(head, []common.Address{v2}) || !reflect.DeepEqual(fromParent, head) {
		t.Errorf("penalties: head %v, parent state %v, want [%v]", head, fromParent, v2)
	}
	if !reflect.DeepEqual(fromOlder, []common.Address{v1, v2}) {
		t.Errorf("penalties from #18 state %v, want both validators: the state argument is ignored", fromOlder)
	}

	headState, err := bc.State()
	if err != nil {
		t.Fatal(err)
	}
	validators := []common.Address{v1, v2}
	attestorsHead, errHead := GetAttestorsFromState(validators, victionConfig, headState)
	attestorsParent, errParent := GetAttestorsFromState(validators, victionConfig, parentState)
	random, errRandom := GetSubmittedRandomOfValidator(v2, victionConfig, parentState)
	olderRandom, _ := GetSubmittedRandomOfValidator(v2, victionConfig, olderState)
	t.Logf("RESULT attestors: head %v (%v), parent state %v (%v); v2 random parent %d, #18 %d", attestorsHead, errHead, attestorsParent, errParent, random, olderRandom)
	if errHead != nil || errParent != nil || !reflect.DeepEqual(attestorsHead, attestorsParent) {
		t.Errorf("attestors differ: head %v (%v), parent %v (%v)", attestorsHead, errHead, attestorsParent, errParent)
	}
	if errRandom != nil || random != 7 || olderRandom != 0 {
		t.Errorf("v2 random from parent state %d (%v), from #18 state %d, want 7 and 0", random, errRandom, olderRandom)
	}
}
