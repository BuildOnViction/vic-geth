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
	"bytes"
	"crypto/ecdsa"
	"math/big"
	"reflect"
	"testing"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/ethash"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/event"
	"github.com/ethereum/go-ethereum/params"
)

// laggingChain never announces a new head, so a pool on it keeps its first state.
type laggingChain struct {
	*core.BlockChain
	heads event.Feed
}

func (c *laggingChain) SubscribeChainHeadEvent(ch chan<- core.ChainHeadEvent) event.Subscription {
	return c.heads.Subscribe(ch)
}

// submitEnv is a validator whose pool is not reset when the chain advances. It is the
// wallet too: beforeSign runs before each signature, where another sender could submit.
type submitEnv struct {
	accounts.Wallet
	t          *testing.T
	key        *ecdsa.PrivateKey
	addr       common.Address
	config     *params.ChainConfig
	posv       *params.PosvConfig
	viction    *params.VictionConfig
	db         ethdb.Database
	blockchain *core.BlockChain
	pool       *core.TxPool
	signed     int
	beforeSign func(tx *types.Transaction)
}

func (e *submitEnv) SignTx(_ accounts.Account, tx *types.Transaction, _ *big.Int) (*types.Transaction, error) {
	e.signed++
	if e.beforeSign != nil {
		e.beforeSign(tx)
	}
	return types.SignTx(tx, types.NewEIP155Signer(e.config.ChainID), e.key)
}

func newSubmitEnv(t *testing.T) *submitEnv {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	e := &submitEnv{
		t: t, key: key, addr: crypto.PubkeyToAddress(key.PublicKey),
		config: &params.ChainConfig{
			ChainID: big.NewInt(89), HomesteadBlock: big.NewInt(0), EIP150Block: big.NewInt(0), EIP155Block: big.NewInt(0),
			EIP158Block: big.NewInt(0), ByzantiumBlock: big.NewInt(0), TIP2019Block: big.NewInt(0), TIPSigningBlock: big.NewInt(0),
			TIPRandomizeBlock: big.NewInt(0), Ethash: new(params.EthashConfig),
		},
		posv: &params.PosvConfig{Epoch: 10, Gap: 2},
		viction: &params.VictionConfig{
			ValidatorBlockSignContract: common.HexToAddress("0x89"), ValidatorSignInterval: 1, RandomizerContract: common.HexToAddress("0x90"),
			RandomizerCommitNthBlock: 1, RandomizerRevealNthBlock: 2, RandomizerFinaleNthBlock: 10,
		},
	}
	e.config.Posv, e.config.Viction = e.posv, e.viction
	e.db = rawdb.NewMemoryDatabase()
	gspec := &core.Genesis{Config: e.config, GasLimit: params.GenesisGasLimit,
		Alloc: core.GenesisAlloc{e.addr: {Balance: big.NewInt(params.Ether)}}}
	gspec.MustCommit(e.db)
	e.blockchain, err = core.NewBlockChain(e.db, nil, e.config, ethash.NewFaker(), vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.blockchain.Stop)
	poolConfig := core.DefaultTxPoolConfig
	poolConfig.Journal = ""
	e.pool = core.NewTxPool(poolConfig, e.config, &laggingChain{BlockChain: e.blockchain})
	t.Cleanup(e.pool.Stop)
	// Let the pool promote the validator's special transactions directly, as a node does.
	e.pool.IsSigner = func(addr common.Address) bool { return addr == e.addr }
	return e
}

// tx is a zero-price transfer of the validator, as its special transactions are.
func (e *submitEnv) tx(nonce uint64) *types.Transaction {
	e.t.Helper()
	tx, err := types.SignTx(types.NewTransaction(nonce, common.HexToAddress("0x1234"), new(big.Int), 200000, new(big.Int), nil), types.NewEIP155Signer(e.config.ChainID), e.key)
	if err != nil {
		e.t.Fatal(err)
	}
	return tx
}

func (e *submitEnv) submit(nonces ...uint64) {
	e.t.Helper()
	for _, nonce := range nonces {
		if err := e.pool.AddLocal(e.tx(nonce)); err != nil {
			e.t.Fatalf("nonce %d: %v", nonce, err)
		}
	}
}

// mine imports one block with the validator's transactions at nonces.
func (e *submitEnv) mine(nonces ...uint64) *types.Block {
	e.t.Helper()
	blocks, _ := core.GenerateChain(e.config, e.blockchain.CurrentBlock(), ethash.NewFaker(), e.db, 1, func(_ int, gen *core.BlockGen) {
		for _, nonce := range nonces {
			gen.AddTx(e.tx(nonce))
		}
	})
	if _, err := e.blockchain.InsertChain(blocks); err != nil {
		e.t.Fatal(err)
	}
	return blocks[0]
}

// takeNonces makes another transaction of the validator take the nonce of the next n
// ones it signs, after the nonce was chosen.
func (e *submitEnv) takeNonces(n int) {
	last := e.signed + n
	e.beforeSign = func(tx *types.Transaction) {
		if e.signed <= last {
			e.submit(tx.Nonce())
		}
	}
}

func (e *submitEnv) signBlock(block *types.Block) error {
	return SubmitBlockSignTransaction(block, e.config, e.viction, e.blockchain, e.addr, e, e.pool)
}

func (e *submitEnv) randomize(block *types.Block, keys ethdb.KeyValueStore) error {
	return SubmitRandomNumberTransaction(block, e.config, e.posv, e.viction, e.blockchain, keys, e.addr, e, e.pool)
}

// sentTo returns the nonces of the transactions to contract in the pool.
func (e *submitEnv) sentTo(contract common.Address) []uint64 {
	var nonces []uint64
	pending, queued := e.pool.ContentFrom(e.addr)
	for _, tx := range append(pending, queued...) {
		if *tx.To() == contract {
			nonces = append(nonces, tx.Nonce())
		}
	}
	return nonces
}

func TestNextNonce(t *testing.T) {
	tests := []struct {
		name          string
		before, mined []uint64 // submitted to the pool before the import, and imported
		after         []uint64 // submitted to the pool after the import
		want          uint64
	}{
		{name: "unused account", want: 0},
		{name: "pending transactions not mined", before: []uint64{0, 1}, want: 2},
		{name: "mined transaction still pending", before: []uint64{0}, mined: []uint64{0}, want: 1},
		{name: "one of two pending transactions mined", before: []uint64{0, 1}, mined: []uint64{0}, want: 2},
		{name: "mined transactions unknown to the pool", mined: []uint64{0, 1}, want: 2},
		{name: "next nonce already queued past the mined ones", mined: []uint64{0, 1}, after: []uint64{2}, want: 3},
		{name: "queued transaction behind a gap", before: []uint64{0, 2}, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newSubmitEnv(t)
			e.submit(tt.before...)
			if len(tt.mined) > 0 {
				e.mine(tt.mined...)
			}
			e.submit(tt.after...)

			if got := NextNonce(e.addr, e.blockchain, e.pool); got != tt.want {
				t.Fatalf("NextNonce = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestSubmitBlockSignNonceTaken(t *testing.T) {
	tests := []struct {
		name  string
		taken int
		want  []uint64
		err   error
	}{
		{name: "free nonce", taken: 0, want: []uint64{0}},
		{name: "taken once is retried at the next nonce", taken: 1, want: []uint64{1}},
		{name: "taken every time is reported", taken: 3, err: core.ErrReplaceUnderpriced},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newSubmitEnv(t)
			block := e.mine()
			e.takeNonces(tt.taken)

			if err := e.signBlock(block); err != tt.err {
				t.Errorf("err = %v, want %v", err, tt.err)
			}
			if got := e.sentTo(e.viction.ValidatorBlockSignContract); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("block sign nonces in the pool = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSubmitRandomNumberRefusedCommitIsRetried(t *testing.T) {
	e := newSubmitEnv(t)
	keys := rawdb.NewMemoryDatabase()
	block := e.mine()
	e.takeNonces(3)

	if err := e.randomize(block, keys); err != core.ErrReplaceUnderpriced {
		t.Errorf("refused commit: err = %v, want %v", err, core.ErrReplaceUnderpriced)
	}
	if stored, _ := keys.Has(RandomizeKeyName); stored {
		t.Error("refused commit stored its key")
	}
	if err := e.randomize(block, keys); err != nil {
		t.Fatal(err)
	}
	if got := e.sentTo(e.viction.RandomizerContract); !reflect.DeepEqual(got, []uint64{3}) {
		t.Errorf("commit nonces in the pool = %v, want [3]", got)
	}
	if stored, _ := keys.Has(RandomizeKeyName); !stored {
		t.Error("accepted commit did not store its key")
	}
}

func TestSubmitRandomNumberRefusedRevealIsRetried(t *testing.T) {
	e := newSubmitEnv(t)
	keys := rawdb.NewMemoryDatabase()
	key := bytes.Repeat([]byte{'k'}, 32)
	if err := keys.Put(RandomizeKeyName, key); err != nil {
		t.Fatal(err)
	}
	e.mine()
	block := e.mine()
	e.takeNonces(3)

	if err := e.randomize(block, keys); err != core.ErrReplaceUnderpriced {
		t.Errorf("refused reveal: err = %v, want %v", err, core.ErrReplaceUnderpriced)
	}
	if stored, _ := keys.Get(RandomizeKeyName); !bytes.Equal(stored, key) {
		t.Errorf("refused reveal left key %q, want %q", stored, key)
	}
	if err := e.randomize(block, keys); err != nil {
		t.Fatal(err)
	}
	if got := e.sentTo(e.viction.RandomizerContract); !reflect.DeepEqual(got, []uint64{3}) {
		t.Errorf("reveal nonces in the pool = %v, want [3]", got)
	}
	if stored, _ := keys.Has(RandomizeKeyName); stored {
		t.Error("accepted reveal kept its key")
	}
}
