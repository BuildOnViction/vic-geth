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
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/contracts/randomize/contract"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/core/vm/runtime"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/internal/victionapi"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/trie"
)

var (
	setSecretSelector  = common.Hex2Bytes("34d38600")
	setOpeningSelector = common.Hex2Bytes("e11f5ba2")
)

// randomizeEnv is a producer and a peer that import the same blocks, and the
// chain database of validator V's own node, which follows the producer's
// chain and holds V's randomize key. S, V and W are the genesis validators; S
// seals even blocks and V or W odd ones, as no signer seals two in a row.
// Epoch 10, gap 2: commit at blocks 4-5 of an epoch, reveal at 6-9, gap block
// at 8, so head 9 is the one head of the opening phase past the gap block, as
// heads 896-899 are on mainnet.
type randomizeEnv struct {
	t      *testing.T
	cfg    *params.ChainConfig
	engine *posv.Posv
	bc     *core.BlockChain
	db     ethdb.Database
	peer   *core.BlockChain
	peerDB ethdb.Database
	vKeys  ethdb.Database

	keyS, keyV, keyW, keyX *ecdsa.PrivateKey
	s, v, w                common.Address
	sealer                 func(n uint64) *ecdsa.PrivateKey // sealer of block n
}

func newRandomizeEnv(t *testing.T) *randomizeEnv {
	t.Helper()
	e := &randomizeEnv{t: t, vKeys: rawdb.NewMemoryDatabase()}
	e.keyS, _ = crypto.GenerateKey()
	e.keyV, _ = crypto.GenerateKey()
	e.keyW, _ = crypto.GenerateKey()
	e.keyX, _ = crypto.GenerateKey()
	e.s, e.v, e.w = crypto.PubkeyToAddress(e.keyS.PublicKey), crypto.PubkeyToAddress(e.keyV.PublicKey), crypto.PubkeyToAddress(e.keyW.PublicKey)
	alloc := core.GenesisAlloc{}
	for _, key := range []*ecdsa.PrivateKey{e.keyS, e.keyV, e.keyW, e.keyX} {
		alloc[crypto.PubkeyToAddress(key.PublicKey)] = core.GenesisAccount{Balance: big.NewInt(params.Ether)}
	}
	validators := common.HexToAddress("0x88")
	alloc[validators] = core.GenesisAccount{Balance: new(big.Int), Nonce: 1, Code: comebackStoreCode, Storage: candidateSlots([]common.Address{e.s, e.v, e.w})}
	e.cfg = &params.ChainConfig{
		ChainID: big.NewInt(89), HomesteadBlock: big.NewInt(0), EIP150Block: big.NewInt(0), EIP155Block: big.NewInt(0),
		EIP158Block: big.NewInt(0), ByzantiumBlock: big.NewInt(0), ConstantinopleBlock: big.NewInt(0), PetersburgBlock: big.NewInt(0),
		IstanbulBlock: big.NewInt(0), TIP2019Block: big.NewInt(0), TIPSigningBlock: big.NewInt(0), TIPRandomizeBlock: big.NewInt(0),
		TIPGasPriceBlock: big.NewInt(0),
		Posv:             &params.PosvConfig{Period: 1, Epoch: 10, Gap: 2},
		Viction: &params.VictionConfig{
			ValidatorContract: validators, ValidatorMaxCount: 150, ValidatorBlockSignContract: common.HexToAddress("0x89"),
			ValidatorSignInterval: 2, ValidatorMinBlockPerEpochCount: 1, PenaltyEpochCount: 1, PenaltyComebackBlockCount: 4,
			RandomizerContract: common.HexToAddress("0x90"), RandomizerCommitNthBlock: 4, RandomizerRevealNthBlock: 6,
			RandomizerFinaleNthBlock: 10,
		},
	}
	gspec := &core.Genesis{Config: e.cfg, ExtraData: checkpointExtra([]common.Address{e.s, e.v, e.w}), GasLimit: params.GenesisGasLimit,
		Difficulty: big.NewInt(1), Timestamp: uint64(time.Now().Unix()) - 3600, Alloc: alloc}
	var producer, peer *Ethereum
	producer, e.engine, e.db = newComebackNode(t, gspec)
	peer, _, e.peerDB = newComebackNode(t, gspec)
	e.bc, e.peer = producer.blockchain, peer.blockchain
	return e
}

// build seals the next block with key and imports it into the producer and the peer.
func (e *randomizeEnv) build(key *ecdsa.PrivateKey, txs types.Transactions) *types.Block {
	t := e.t
	t.Helper()
	parent := e.bc.CurrentBlock()
	e.engine.Authorize(crypto.PubkeyToAddress(key.PublicKey), nil)
	header := &types.Header{ParentHash: parent.Hash(), Number: new(big.Int).Add(parent.Number(), common.Big1), GasLimit: parent.GasLimit()}
	if err := e.engine.Prepare(e.bc, header); err != nil {
		t.Fatalf("block #%d: prepare: %v", header.Number, err)
	}
	header.Time = parent.Time() + e.cfg.Posv.Period
	st, err := e.bc.StateAt(parent.Root())
	if err != nil {
		t.Fatal(err)
	}
	receipts, _, used, err := e.bc.Processor().Process(types.NewBlock(header, txs, nil, nil, trie.NewStackTrie(nil)), st, nil, vm.Config{})
	if err != nil {
		t.Fatalf("block #%d: process: %v", header.Number, err)
	}
	header.GasUsed, header.Root = used, st.IntermediateRoot(e.cfg.IsEIP158(header.Number))
	sealed := types.NewBlock(header, txs, nil, receipts, trie.NewStackTrie(nil)).Header()
	sig, err := crypto.Sign(posv.SealHash(sealed).Bytes(), key)
	if err != nil {
		t.Fatal(err)
	}
	copy(sealed.Extra[len(sealed.Extra)-posv.ExtraSeal:], sig)
	block := types.NewBlock(sealed, txs, nil, receipts, trie.NewStackTrie(nil))
	for _, bc := range []*core.BlockChain{e.bc, e.peer} {
		if _, err := bc.InsertChain(types.Blocks{block}); err != nil {
			t.Fatalf("block #%d: InsertChain: %v", block.NumberU64(), err)
		}
	}
	for i, r := range receipts {
		if r.Status != types.ReceiptStatusSuccessful {
			t.Fatalf("block #%d: tx %d failed", block.NumberU64(), i)
		}
	}
	return block
}

// upTo builds blocks up to n, with the candidate changes due before each
// block.
func (e *randomizeEnv) upTo(n uint64, candidates map[uint64][]common.Address) {
	for next := e.bc.CurrentBlock().NumberU64() + 1; next <= n; next++ {
		var txs types.Transactions
		if vs, ok := candidates[next]; ok {
			var data []byte
			for slot, value := range candidateSlots(vs) {
				data = append(append(data, slot[:]...), value[:]...)
			}
			txs = types.Transactions{e.signTx(e.keyX, common.HexToAddress("0x88"), 1000000, data)}
		}
		e.build(e.sealer(next), txs)
	}
}

func (e *randomizeEnv) signTx(key *ecdsa.PrivateKey, to common.Address, gas uint64, data []byte) *types.Transaction {
	st, err := e.bc.State()
	if err != nil {
		e.t.Fatal(err)
	}
	nonce := st.GetNonce(crypto.PubkeyToAddress(key.PublicKey))
	tx, err := types.SignTx(types.NewTransaction(nonce, to, new(big.Int), gas, new(big.Int), data), types.NewEIP155Signer(e.cfg.ChainID), key)
	if err != nil {
		e.t.Fatal(err)
	}
	return tx
}

// node returns V's own node at the producer's head, with V's key store.
func (e *randomizeEnv) node() *Ethereum {
	n := newSignerNode(e.t, e.bc, e.db, e.keyV)
	n.chainDb = e.vKeys
	return n
}

// poolOf returns what node's pool holds from V.
func (e *randomizeEnv) poolOf(n *Ethereum) types.Transactions {
	pending, queued := n.txPool.Content()
	return append(pending[e.v], queued[e.v]...)
}

// hook runs the randomize hook of V's own node for the head block, as the
// fetcher does after an import, and returns what it put in V's pool.
func (e *randomizeEnv) hook() types.Transactions {
	e.t.Helper()
	n := e.node()
	if err := n.PosvRandomNumber(e.bc.CurrentBlock()); err != nil {
		e.t.Fatalf("head #%d: PosvRandomNumber: %v", e.bc.CurrentBlock().NumberU64(), err)
	}
	return e.poolOf(n)
}

// relay adds tx as a remote transaction to a pool of the peer and returns
// the admission error and the transactions of V a miner takes from it.
func (e *randomizeEnv) relay(tx *types.Transaction) (types.Transactions, error) {
	config := core.DefaultTxPoolConfig
	config.Journal = ""
	pool := core.NewTxPool(config, e.cfg, e.peer)
	defer pool.Stop()
	pool.IsSigner = (&posvSigners{chain: e.peer, db: e.peerDB}).isSigner
	err := pool.AddRemotesSync([]*types.Transaction{tx})[0]
	pending, perr := pool.Pending()
	if perr != nil {
		e.t.Fatal(perr)
	}
	return pending[e.v], err
}

// key returns V's stored randomize key, or nil.
func (e *randomizeEnv) key() []byte {
	k, _ := e.vKeys.Get(victionapi.RandomizeKeyName)
	return k
}

// isSigner reports the new gate for V at the producer's head.
func (e *randomizeEnv) isSigner() bool {
	return (&posvSigners{chain: e.bc, db: e.db}).isSigner(e.v)
}

// oldGates reports, for V at the producer's head, the gates before the shared
// signer check: the hooks' engine snapshot and the pool's checkpoint list.
func (e *randomizeEnv) oldGates() (hook, pool bool) {
	head := e.bc.CurrentBlock().Header()
	snap, err := e.engine.GetSnapshot(e.bc, head)
	if err != nil {
		e.t.Fatal(err)
	}
	_, hook = snap.Signers[e.v]
	cp := posv.GetCheckpointHeader(e.cfg.Posv, head, nil, e.bc)
	return hook, common.IndexOf(posv.ExtractValidatorsFromCheckpointHeader(cp), e.v) != -1
}

func (e *randomizeEnv) deleteRecord(gap uint64) {
	for _, db := range []ethdb.Database{e.db, e.peerDB} {
		if err := db.Delete(append([]byte("posv-election-"), e.bc.GetHeaderByNumber(gap).Hash().Bytes()...)); err != nil {
			e.t.Fatal(err)
		}
	}
}

// wantOne checks that txs is one randomize transaction with selector and
// returns it.
func (e *randomizeEnv) wantOne(txs types.Transactions, selector []byte) *types.Transaction {
	e.t.Helper()
	head := e.bc.CurrentBlock().NumberU64()
	if len(txs) != 1 || !bytes.HasPrefix(txs[0].Data(), selector) {
		e.t.Fatalf("head #%d: hook sent %d txs, want one with selector %x", head, len(txs), selector)
	}
	return txs[0]
}

func (e *randomizeEnv) wantNone(txs types.Transactions) {
	e.t.Helper()
	if len(txs) != 0 {
		e.t.Fatalf("head #%d: hook sent %d txs, want none", e.bc.CurrentBlock().NumberU64(), len(txs))
	}
}

// include relays tx to the peer, checks that it is admitted and taken by the
// miner, and seals it into the next block.
func (e *randomizeEnv) include(tx *types.Transaction) {
	e.t.Helper()
	pending, err := e.relay(tx)
	if err != nil || len(pending) != 1 || pending[0].Hash() != tx.Hash() {
		e.t.Fatalf("head #%d: peer admission err = %v, pending %d txs, want the randomize tx", e.bc.CurrentBlock().NumberU64(), err, len(pending))
	}
	block := e.build(e.sealer(e.bc.CurrentBlock().NumberU64()+1), pending)
	if block.Transactions().Len() != 1 {
		e.t.Fatalf("block #%d: randomize tx not included", block.NumberU64())
	}
}

// TestRandomizeRevealPastGapNotReelected commits V's secret at head #14 and
// keeps V's node offline for heads #16-#18, where it would have revealed:
// they read the gap election of #8, as the commit did. V resigns before gap
// block #18, so from head #19, the one opening head past #18, V is no signer:
// its hook sends no opening, a peer rejects one at zero price, and the key
// stays. The old hook gate (engine snapshot) and pool rule (checkpoint #10)
// still held V at #19. V sends nothing in epoch 3.
//
// V is elected again at #28. At head #29 it reveals the stale key, which the
// peer admits and S includes, and V commits a fresh secret at #34. If V's node
// misses #29 too, the stale key blocks the commit at #34 as "already
// committed" and is revealed at #36, and the fresh commit comes at #44.
func TestRandomizeRevealPastGapNotReelected(t *testing.T) {
	for _, missPastGap := range []bool{false, true} {
		name := "revealed past re-election gap"
		if missPastGap {
			name = "missed past re-election gap"
		}
		t.Run(name, func(t *testing.T) {
			e := newRandomizeEnv(t)
			e.sealer = func(n uint64) *ecdsa.PrivateKey {
				if n%2 == 0 {
					return e.keyS
				}
				if n <= 17 {
					return e.keyV
				}
				return e.keyW
			}
			candidates := map[uint64][]common.Address{16: {e.s, e.w}, 26: {e.s, e.v, e.w}}

			e.upTo(14, candidates)
			commit := e.wantOne(e.hook(), setSecretSelector)
			stale := e.key()
			if len(stale) != 32 {
				t.Fatalf("head #14: stored key %x, want 32 bytes", stale)
			}
			e.include(commit) // #15
			e.wantNone(e.hook())

			e.upTo(18, candidates) // V's node offline at #16-#18
			if !e.isSigner() {
				t.Fatal("head #18: V is no signer, want the election of #8 the commit read")
			}
			if vs, err := posv.ReadElection(e.db, e.bc.CurrentBlock().Hash()); err != nil || !common.AreSimilarSlices(vs, []common.Address{e.s, e.w}) {
				t.Fatalf("election record of #18 = %x (err %v), want S and W", vs, err)
			}

			e.upTo(19, candidates)
			if e.isSigner() {
				t.Fatal("head #19: V is a signer, want not past gap block #18")
			}
			if hook, pool := e.oldGates(); !hook || !pool {
				t.Errorf("head #19: old hook gate %v, old pool rule %v, want both true", hook, pool)
			}
			e.wantNone(e.hook())
			opening := e.signTx(e.keyV, e.cfg.Viction.RandomizerContract, 200000, victionapi.CreateSetRandomizeOpeningData(stale))
			if pending, err := e.relay(opening); err != core.ErrUnderpriced || len(pending) != 0 {
				t.Errorf("head #19: peer admission of V's opening err = %v, pending %d, want %v and none", err, len(pending), core.ErrUnderpriced)
			}
			if !bytes.Equal(e.key(), stale) {
				t.Fatalf("head #19: key %x, want the committed key kept", e.key())
			}

			e.upTo(20, candidates)
			checkCheckpoint(t, e.bc.CurrentBlock().Header(), []common.Address{e.s, e.w}, nil)
			for n := uint64(21); n <= 28; n++ {
				e.upTo(n, candidates)
				e.wantNone(e.hook())
			}
			if !bytes.Equal(e.key(), stale) {
				t.Fatalf("head #28: key %x, want the epoch 2 key kept", e.key())
			}

			revealAt, commitAt := uint64(29), uint64(34)
			if missPastGap {
				e.upTo(34, candidates)
				e.wantNone(e.hook()) // already committed: the stale key blocks the commit
				revealAt, commitAt = 36, 44
			}
			e.upTo(revealAt, candidates)
			if !e.isSigner() {
				t.Fatalf("head #%d: V is no signer, want elected at #28", revealAt)
			}
			reveal := e.wantOne(e.hook(), setOpeningSelector)
			if !bytes.Equal(reveal.Data()[4:], stale) {
				t.Fatalf("head #%d: opening %x, want the stale key %x", revealAt, reveal.Data()[4:], stale)
			}
			if e.key() != nil {
				t.Fatalf("head #%d: key kept after the opening", revealAt)
			}
			e.include(reveal)

			e.upTo(commitAt, candidates)
			e.wantOne(e.hook(), setSecretSelector)
			if k := e.key(); len(k) != 32 || bytes.Equal(k, stale) {
				t.Fatalf("head #%d: key %x, want a fresh one", commitAt, k)
			}
		})
	}
}

// TestRandomizeRevealElectionRecordMissing commits or skips V's secret in
// epoch 3 while V, penalized at checkpoint #20 for not sealing, is elected at
// gap block #18 but missing from the checkpoint, so only the election record
// of #18 makes it a signer at heads #21-#28. In each case the record of #28,
// written by this binary, makes V a signer at head #29.
//
//   - record lost after commit: V commits at #24 and the peer includes it;
//     without the record V sends no opening at #26-#28 and reveals at #29.
//   - committed by the old gate: no record (upgrade); the old engine snapshot
//     gate still holds V and commits, which the peer rejects as underpriced,
//     so the secret never reaches the chain; the key stays until #29.
//   - record written after commit phase: no record at #24, so no commit and
//     no key; with the record at #26 there is nothing to reveal.
func TestRandomizeRevealElectionRecordMissing(t *testing.T) {
	for _, mode := range []string{"record lost after commit", "committed by the old gate", "record written after commit phase"} {
		t.Run(mode, func(t *testing.T) {
			e := newRandomizeEnv(t)
			e.sealer = func(n uint64) *ecdsa.PrivateKey {
				if n%2 == 0 {
					return e.keyS
				}
				if n <= 9 {
					return e.keyV
				}
				return e.keyW
			}
			e.upTo(20, nil)
			checkCheckpoint(t, e.bc.CurrentBlock().Header(), []common.Address{e.s, e.w}, []common.Address{e.v})
			gap18 := e.bc.GetHeaderByNumber(18).Hash()
			elected, err := posv.ReadElection(e.db, gap18)
			if err != nil || !common.AreSimilarSlices(elected, []common.Address{e.s, e.v, e.w}) {
				t.Fatalf("election record of #18 = %x (err %v), want S, V and W", elected, err)
			}
			if mode != "record lost after commit" {
				e.deleteRecord(18)
			}

			e.upTo(24, nil)
			var stale []byte
			switch mode {
			case "record lost after commit":
				e.include(e.wantOne(e.hook(), setSecretSelector)) // #25
				stale = e.key()
				e.deleteRecord(18)
			case "committed by the old gate":
				e.wantNone(e.hook())
				if hook, pool := e.oldGates(); !hook || pool {
					t.Fatalf("head #24: old hook gate %v, old pool rule %v, want true and false", hook, pool)
				}
				n := e.node()
				if err := victionapi.SubmitRandomNumberTransaction(e.bc.CurrentBlock(), e.cfg, e.cfg.Posv, e.cfg.Viction, e.bc, n.ChainDb(), e.v, n.accountManager.Wallets()[0], n.txPool); err != nil {
					t.Fatal(err)
				}
				commit := e.wantOne(e.poolOf(n), setSecretSelector)
				if _, err := e.relay(commit); err != core.ErrUnderpriced {
					t.Fatalf("head #24: peer admission of the old gate's commit err = %v, want %v", err, core.ErrUnderpriced)
				}
				stale = e.key()
			case "record written after commit phase":
				e.wantNone(e.hook())
				if err := posv.WriteElection(e.db, gap18, elected); err != nil {
					t.Fatal(err)
				}
			}

			for n := uint64(26); n <= 28; n++ {
				e.upTo(n, nil)
				e.wantNone(e.hook())
				if mode == "record written after commit phase" && !e.isSigner() {
					t.Fatalf("head #%d: V is no signer, want the record written back", n)
				}
			}
			if !bytes.Equal(e.key(), stale) {
				t.Fatalf("head #28: key %x, want %x", e.key(), stale)
			}

			e.upTo(29, nil)
			if stale == nil {
				e.wantNone(e.hook())
				return
			}
			reveal := e.wantOne(e.hook(), setOpeningSelector)
			if !bytes.Equal(reveal.Data()[4:], stale) || e.key() != nil {
				t.Fatalf("head #29: opening %x, key left %x, want the stale key revealed and removed", reveal.Data()[4:], e.key())
			}
			e.include(reveal)
			e.upTo(34, nil)
			e.wantOne(e.hook(), setSecretSelector)
		})
	}
}

// TestRandomizeMainnetPhasesAndGap checks, for the mainnet config, which gap
// election the signer check reads in the commit and opening phases: heads
// 800-895 of an epoch read the gap block of the previous epoch, as the commit
// did, and only heads 896-899 read the gap block 895 of this epoch.
func TestRandomizeMainnetPhasesAndGap(t *testing.T) {
	cfg := params.VictionChainConfig
	posvConfig, victionConfig := cfg.Posv, cfg.Viction
	if posvConfig.Epoch != 900 || posvConfig.Gap != 5 {
		t.Fatalf("mainnet epoch %d gap %d, want 900 and 5", posvConfig.Epoch, posvConfig.Gap)
	}
	const start = 100 * 900
	for b := uint64(1); b < posvConfig.Epoch; b++ {
		commit, opening := victionConfig.IsRandomizerCommitPhase(b), victionConfig.IsRandomizerOpeningPhase(b)
		if commit != (b >= 800 && b < 850) || opening != (b >= 850) {
			t.Fatalf("block %d of epoch: commit %v opening %v", b, commit, opening)
		}
		gap, _ := posvNewestGap(posvConfig, start+b)
		want := uint64(start - 5)
		if b >= 896 {
			want = start + 895
		}
		if (commit || opening) && gap != want {
			t.Errorf("head %d of epoch reads gap %d, want %d", b, gap, want)
		}
	}
}

// TestRandomizeContractStaleOpening runs the Randomize contract on mainnet
// heights. setSecret is accepted at blocks 800-849 of a 900-block epoch and
// setOpening at 850 and later of any epoch. The contract keeps the last
// secret, so an opening revealed an epoch late, at block 896 of the next
// epoch, still decrypts the secret it was committed with. A later secret with
// that opening decrypts to garbage, which counts as zero without an error.
func TestRandomizeContractStaleOpening(t *testing.T) {
	statedb, err := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	if err != nil {
		t.Fatal(err)
	}
	v := common.HexToAddress("0x0b")
	cfg := &runtime.Config{State: statedb, Origin: v, GasLimit: 10000000}
	_, addr, _, err := runtime.Create(common.FromHex(contract.RandomizeBin), cfg)
	if err != nil {
		t.Fatal(err)
	}
	victionConfig := &params.VictionConfig{RandomizerContract: addr}
	call := func(number uint64, data []byte) error {
		cfg.BlockNumber = new(big.Int).SetUint64(number)
		_, _, err := runtime.Call(addr, data, cfg)
		return err
	}
	random := func() int64 {
		t.Helper()
		r, err := victionapi.GetSubmittedRandomOfValidator(v, victionConfig, statedb)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := victionapi.GetAttestorsFromState([]common.Address{v}, victionConfig, statedb); err != nil {
			t.Fatal(err)
		}
		return r
	}
	secretData := func(key []byte, n string) []byte {
		secret, err := victionapi.EncryptAesCfb(key, n)
		if err != nil {
			t.Fatal(err)
		}
		return victionapi.CreateSetRandomizeSecretData([]byte(secret))
	}
	keyE, keyF := victionapi.GenerateRandomKey(), victionapi.GenerateRandomKey()
	secretE := secretData(keyE, "123")
	for _, b := range []uint64{799, 850} {
		if err := call(2*900+b, secretE); err != vm.ErrExecutionReverted {
			t.Errorf("setSecret at block %d of epoch: err = %v, want revert", b, err)
		}
	}
	if err := call(2*900+800, secretE); err != nil {
		t.Fatal(err)
	}
	if r := random(); r == 123 {
		t.Errorf("random without opening = %d, want not the secret", r)
	}
	if err := call(2*900+849, victionapi.CreateSetRandomizeOpeningData(keyE)); err != vm.ErrExecutionReverted {
		t.Errorf("setOpening at block 849 of epoch: err = %v, want revert", err)
	}
	// Epoch 2's opening is missed and epoch 3 commits nothing; the stale opening lands at 896 of epoch 3.
	if err := call(3*900+896, victionapi.CreateSetRandomizeOpeningData(keyE)); err != nil {
		t.Fatal(err)
	}
	if r := random(); r != 123 {
		t.Errorf("random with the stale opening = %d, want 123", r)
	}
	if err := call(4*900+800, secretData(keyF, "456")); err != nil {
		t.Fatal(err)
	}
	if r := random(); r == 456 {
		t.Errorf("random of a new secret with the stale opening = %d, want not the secret", r)
	}
}
