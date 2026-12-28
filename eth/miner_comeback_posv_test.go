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
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/event"
	"github.com/ethereum/go-ethereum/internal/victionapi"
	"github.com/ethereum/go-ethereum/miner"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/trie"
	lru "github.com/hashicorp/golang-lru"
)

// comebackStoreCode stores each 64-byte (slot, value) pair of its calldata, so
// candidate changes to 0x88 are transactions both nodes execute.
var comebackStoreCode = []byte{
	0x60, 0x00, // PUSH1 0: offset
	0x5b,             // loop: JUMPDEST
	0x80, 0x36, 0x11, // DUP1 CALLDATASIZE GT
	0x15, 0x60, 0x18, 0x57, // ISZERO PUSH1 end JUMPI
	0x80, 0x60, 0x20, 0x01, 0x35, // value = CALLDATALOAD(offset+32)
	0x81, 0x35, 0x55, // SSTORE(CALLDATALOAD(offset), value)
	0x60, 0x40, 0x01, // offset += 64
	0x60, 0x02, 0x56, // JUMP loop
	0x5b, 0x00, // end: JUMPDEST STOP
}

// candidateSlots lays out vs as candidates with descending caps in the 0x88
// storage, as setCandidates does.
func candidateSlots(vs []common.Address) map[common.Hash]common.Hash {
	slot := state.StorageLocationFromSlot(3)
	slots := map[common.Hash]common.Hash{slot.Hash(): common.BigToHash(big.NewInt(int64(len(vs))))}
	for i, a := range vs {
		slots[state.StorageLocationOfDynamicArrayElement(slot, uint64(i), 160).Hash()] = a.Hash()
		info := state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(1), a.Hash().Bytes())
		slots[info.Hash()] = a.Hash() // owner
		slots[state.StorageLocationOfStructElement(info, common.Big1).Hash()] = common.BigToHash(big.NewInt(int64(100 - i)))
	}
	return slots
}

// newComebackNode returns a node of its own database, chain and PoSV engine,
// which runs the node's own penalty computation.
func newComebackNode(t *testing.T, gspec *core.Genesis) (*Ethereum, *posv.Posv, ethdb.Database) {
	t.Helper()
	db := rawdb.NewMemoryDatabase()
	gspec.MustCommit(db)
	engine := posv.New(gspec.Config.Posv, db)
	node := &Ethereum{engine: engine, chainDb: db}
	node.blockSignersCache, _ = lru.NewARC(recentBlockSigners)
	engine.SetBackend(posvComebackBackend{node})
	bc, err := core.NewBlockChain(db, nil, gspec.Config, engine, vm.Config{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bc.Stop)
	node.blockchain = bc
	return node, engine, db
}

// TestPosvComebackMinedAndImported runs the comeback BlockSign through the real
// miner worker and a full InsertChain on a second node. Epoch 10, gap 5, one
// penalty epoch, a comeback window of 4 blocks; only B and D seal. As in
// TestPosvPenalizedValidatorComesBack, A and C are penalized at #20, C resigns
// before #15 and B before #35, so #35 elects A, C and D.
//
// Blocks #1-#35 are built through the engine and the state processor with
// timestamps in the past, since the worker waits for each block's timestamp;
// both nodes import them with InsertChain. From #36 the producer's miner seals
// every block as the in-turn validator, and both nodes import it with
// InsertChain. At heads #36 and #38 the sign hooks of A, B and C run on nodes
// of their own over the producer's chain, and what they send reaches the
// producer's pool as remote transactions: A and C, elected at #35, send a
// zero-price BlockSign, B, no longer elected, sends none. The worker takes the
// BlockSigns into the next block, and A and C come back at checkpoint #40,
// which the worker prepares with the real penalty code and the importer
// verifies.
//
// Without the producer's election records the signers are the checkpoint
// validators: only B's hook signs, the pool rejects zero-price BlockSigns of A
// and C, and both nodes keep A and C penalized at #40.
//
// The test runs in a child process. Miner.Stop leaves the worker's goroutines
// running, and Miner.Close races on worker.current (worker.close, the race
// TestCloseMiner hits under -race), so the child stops the miner and exits
// with its goroutines. The child is the same test binary, so -race applies.
func TestPosvComebackMinedAndImported(t *testing.T) {
	const childEnv = "VIC_POSV_COMEBACK_CHILD"
	if os.Getenv(childEnv) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestPosvComebackMinedAndImported$", "-test.v", "-test.count=1")
		cmd.Env = append(os.Environ(), childEnv+"=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("child process: %v\n%s", err, out)
		}
		// Guard against a child that ran nothing, e.g. after a rename.
		if strings.Count(string(out), "--- PASS: TestPosvComebackMinedAndImported/") != 2 {
			t.Fatalf("child process did not pass both cases:\n%s", out)
		}
		t.Logf("child process:\n%s", out)
		return
	}
	for _, tt := range []struct {
		name     string
		noRecord bool // delete the producer's election records of #25 and #35
	}{
		{name: "election recorded"},
		{name: "no election record", noRecord: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			keys := make([]*ecdsa.PrivateKey, 5)
			all := make([]common.Address, 5)
			keyOf := map[common.Address]*ecdsa.PrivateKey{}
			alloc := core.GenesisAlloc{}
			for i := range keys {
				keys[i], _ = crypto.GenerateKey()
				all[i] = crypto.PubkeyToAddress(keys[i].PublicKey)
				keyOf[all[i]] = keys[i]
				alloc[all[i]] = core.GenesisAccount{Balance: big.NewInt(params.Ether)}
			}
			a, b, c, d := all[0], all[1], all[2], all[3]
			keyA, keyB, keyC, keyD, keyX := keys[0], keys[1], keys[2], keys[3], keys[4]

			contract := common.HexToAddress("0x88")
			alloc[contract] = core.GenesisAccount{Balance: new(big.Int), Nonce: 1, Code: comebackStoreCode, Storage: candidateSlots(all[:4])}
			cfg := &params.ChainConfig{
				ChainID: big.NewInt(89), HomesteadBlock: big.NewInt(0), EIP150Block: big.NewInt(0), EIP155Block: big.NewInt(0),
				EIP158Block: big.NewInt(0), ByzantiumBlock: big.NewInt(0), ConstantinopleBlock: big.NewInt(0), PetersburgBlock: big.NewInt(0),
				IstanbulBlock: big.NewInt(0), TIP2019Block: big.NewInt(0), TIPSigningBlock: big.NewInt(0), TIPRandomizeBlock: big.NewInt(0),
				TIPGasPriceBlock: big.NewInt(0),
				Posv:             &params.PosvConfig{Period: 1, Epoch: 10, Gap: 5},
				Viction: &params.VictionConfig{
					ValidatorContract: contract, ValidatorMaxCount: 150, ValidatorBlockSignContract: common.HexToAddress("0x89"),
					ValidatorSignInterval: 2, ValidatorMinBlockPerEpochCount: 1, PenaltyEpochCount: 1, PenaltyComebackBlockCount: 4,
				},
			}
			gspec := &core.Genesis{Config: cfg, ExtraData: checkpointExtra(all[:4]), GasLimit: params.GenesisGasLimit,
				Difficulty: big.NewInt(1), Timestamp: uint64(time.Now().Unix()) - 3600, Alloc: alloc}
			producer, engine, producerDB := newComebackNode(t, gspec)
			importer, _, _ := newComebackNode(t, gspec)
			bc := producer.blockchain

			// importBlock inserts block into both nodes with the full import path.
			importBlock := func(block *types.Block) {
				t.Helper()
				for name, node := range map[string]*Ethereum{"producer": producer, "importer": importer} {
					if _, err := node.blockchain.InsertChain(types.Blocks{block}); err != nil {
						t.Fatalf("block #%d: %s InsertChain: %v", block.NumberU64(), name, err)
					}
					if head := node.blockchain.CurrentBlock(); head.Hash() != block.Hash() {
						t.Fatalf("block #%d: %s head is #%d", block.NumberU64(), name, head.NumberU64())
					}
				}
			}
			// build seals the next block with key through the engine's Prepare and the chain's state processor, one
			// period after its parent.
			build := func(key *ecdsa.PrivateKey, txs types.Transactions) {
				t.Helper()
				parent := bc.CurrentBlock()
				engine.Authorize(crypto.PubkeyToAddress(key.PublicKey), nil)
				header := &types.Header{ParentHash: parent.Hash(), Number: new(big.Int).Add(parent.Number(), common.Big1), GasLimit: parent.GasLimit()}
				if err := engine.Prepare(bc, header); err != nil {
					t.Fatalf("block #%d: prepare: %v", header.Number, err)
				}
				header.Time = parent.Time() + cfg.Posv.Period
				st, err := bc.StateAt(parent.Root())
				if err != nil {
					t.Fatal(err)
				}
				receipts, _, used, err := bc.Processor().Process(types.NewBlock(header, txs, nil, nil, trie.NewStackTrie(nil)), st, nil, vm.Config{})
				if err != nil {
					t.Fatalf("block #%d: process: %v", header.Number, err)
				}
				header.GasUsed, header.Root = used, st.IntermediateRoot(cfg.IsEIP158(header.Number))
				block := types.NewBlock(header, txs, nil, receipts, trie.NewStackTrie(nil))
				sealed := block.Header()
				sig, err := crypto.Sign(posv.SealHash(sealed).Bytes(), key)
				if err != nil {
					t.Fatal(err)
				}
				copy(sealed.Extra[len(sealed.Extra)-posv.ExtraSeal:], sig)
				importBlock(block.WithSeal(sealed))
			}
			// sendTx signs a transaction of key at its nonce in the producer's head state.
			sendTx := func(key *ecdsa.PrivateKey, to common.Address, gas uint64, data []byte) *types.Transaction {
				t.Helper()
				st, err := bc.State()
				if err != nil {
					t.Fatal(err)
				}
				nonce := st.GetNonce(crypto.PubkeyToAddress(key.PublicKey))
				tx, err := types.SignTx(types.NewTransaction(nonce, to, new(big.Int), gas, new(big.Int), data), types.NewEIP155Signer(cfg.ChainID), key)
				if err != nil {
					t.Fatal(err)
				}
				return tx
			}
			// Candidate changes, zero priced as the prefix is processed before its seal names the fee recipient.
			candidates := map[uint64][]common.Address{11: {a, b, d}, 31: {a, c, d}}
			for n := uint64(1); n <= 35; n++ {
				var txs types.Transactions
				if vs, ok := candidates[n]; ok {
					var data []byte
					for slot, value := range candidateSlots(vs) {
						data = append(append(data, slot[:]...), value[:]...)
					}
					txs = types.Transactions{sendTx(keyX, contract, 1000000, data)}
				}
				sealer := keyD
				if n%2 == 0 {
					sealer = keyB
				}
				build(sealer, txs)
			}
			for _, node := range []*Ethereum{producer, importer} {
				checkCheckpoint(t, node.blockchain.GetHeaderByNumber(20), []common.Address{b, d}, []common.Address{a, c})
				checkCheckpoint(t, node.blockchain.GetHeaderByNumber(30), []common.Address{b, d}, nil)
			}
			gap35 := bc.CurrentBlock().Header()
			if vs, err := posv.ReadElection(producerDB, gap35.Hash()); err != nil || !common.AreSimilarSlices(vs, []common.Address{a, c, d}) {
				t.Fatalf("election record of #35 = %x (err %v), want %x", vs, err, []common.Address{a, c, d})
			}
			if tt.noRecord {
				for _, h := range []*types.Header{bc.GetHeaderByNumber(25), gap35} {
					if err := producerDB.Delete(append([]byte("posv-election-"), h.Hash().Bytes()...)); err != nil {
						t.Fatal(err)
					}
				}
			}

			// The producer: a pool with the node's signer check and a price floor, and a real miner.
			config := core.DefaultTxPoolConfig
			config.Journal = ""
			pool := core.NewTxPool(config, cfg, bc)
			t.Cleanup(pool.Stop)
			pool.IsSigner = (&posvSigners{chain: bc, db: producerDB}).isSigner
			pool.SetGasPrice(big.NewInt(params.GWei))
			producer.txPool = pool
			mux := new(event.TypeMux)
			mined := mux.Subscribe(core.NewMinedBlockEvent{})
			defer mined.Unsubscribe()
			m := miner.New(producer, &miner.Config{GasCeil: params.VictionGasLimit, Recommit: time.Hour}, cfg, mux, engine, nil)
			stop := func() {
				m.Stop()
				for m.Mining() {
					time.Sleep(time.Millisecond)
				}
			}
			// Stopped, not closed: the child process ends the worker's goroutines.
			t.Cleanup(stop)
			signFn := func(account accounts.Account, _ string, data []byte) ([]byte, error) {
				return crypto.Sign(crypto.Keccak256(data), keyOf[account.Address])
			}
			// mine lets the miner seal the next block as its in-turn validator, then stops it before the import, so
			// the next block is built only after the test has added its transactions.
			mine := func() *types.Block {
				t.Helper()
				parent := bc.CurrentBlock().Header()
				validators := posv.ExtractValidatorsFromCheckpointHeader(posv.GetCheckpointHeader(cfg.Posv, parent, nil, bc))
				author, err := engine.Author(parent)
				if err != nil {
					t.Fatal(err)
				}
				next := validators[(common.IndexOf(validators, author)+1)%len(validators)]
				engine.Authorize(next, signFn)
				m.Start(next)
				var block *types.Block
				select {
				case ev := <-mined.Chan():
					block = ev.Data.(core.NewMinedBlockEvent).Block
				case <-time.After(10 * time.Second):
					t.Fatalf("no block mined on #%d", parent.Number)
				}
				stop()
				if author, err := engine.Author(block.Header()); err != nil || author != next {
					t.Fatalf("block #%d sealed by %x (err %v), want %x", block.NumberU64(), author, err, next)
				}
				importBlock(block)
				return block
			}

			mine() // #36
			for n := uint64(36); n <= 39; n++ {
				var signs types.Transactions
				head := bc.CurrentBlock()
				for i, key := range []*ecdsa.PrivateKey{keyA, keyB, keyC} {
					// Each actor's hooks sign every second block; B signs only without the records.
					wantTxs := 0
					if n%cfg.Viction.ValidatorSignInterval == 0 && (i == 1) == tt.noRecord {
						wantTxs = 1
					}
					sent := signHooks(t, newSignerNode(t, bc, producerDB, key), head)
					if len(sent) != wantTxs {
						t.Fatalf("head #%d: sign hooks of %c sent %d txs, want %d", n, "ABC"[i], len(sent), wantTxs)
					}
					for _, tx := range sent {
						if err := pool.AddRemotesSync([]*types.Transaction{tx})[0]; err != nil {
							t.Fatalf("head #%d: BlockSign of %c from its hook: %v", n, "ABC"[i], err)
						}
						signs = append(signs, tx)
					}
					// A zero-price BlockSign from a node that signs regardless, as legacy nodes of A and C did.
					if tt.noRecord && i != 1 {
						tx := sendTx(key, cfg.Viction.ValidatorBlockSignContract, 200000, victionapi.CreateBlockSignData(head.Number(), head.Hash()))
						if err := pool.AddRemotesSync([]*types.Transaction{tx})[0]; err != core.ErrUnderpriced {
							t.Fatalf("head #%d: zero-price BlockSign of %c: err = %v, want %v", n, "ABC"[i], err, core.ErrUnderpriced)
						}
					}
				}
				block := mine()
				if got, want := len(block.Transactions()), len(signs); got != want {
					t.Fatalf("block #%d has %d txs, want %d BlockSigns", block.NumberU64(), got, want)
				}
				for _, tx := range signs {
					if block.Transaction(tx.Hash()) == nil {
						t.Fatalf("block #%d lacks BlockSign %x", block.NumberU64(), tx.Hash())
					}
				}
				for name, node := range map[string]*Ethereum{"producer": producer, "importer": importer} {
					for i, r := range node.blockchain.GetReceiptsByHash(block.Hash()) {
						if r.Status != types.ReceiptStatusSuccessful {
							t.Fatalf("block #%d: %s receipt %d failed", block.NumberU64(), name, i)
						}
					}
				}
			}
			cp := bc.CurrentBlock().Header()
			if cp.Number.Uint64() != 40 {
				t.Fatalf("head is #%d, want checkpoint #40", cp.Number)
			}
			validators, penalties := []common.Address{a, c, d}, []common.Address(nil)
			if tt.noRecord {
				validators, penalties = []common.Address{d}, []common.Address{a, c}
			}
			for _, node := range []*Ethereum{producer, importer} {
				checkCheckpoint(t, node.blockchain.GetHeaderByNumber(40), validators, penalties)
			}
		})
	}
}
