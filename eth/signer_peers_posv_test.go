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
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/eth/fetcher"
	"github.com/ethereum/go-ethereum/internal/victionapi"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/trie"
)

// TestPosvSignerPeersMismatchAtGap sends zero-price BlockSigns between two
// nodes of their own database, chain and pool. The sender runs the sign hooks
// of A, B and C over its chain, each with a pool of its own. The receiver
// produces every block from its pool's Pending(true) and takes remote
// transactions through a real tx fetcher, as the eth handler does. The chain
// is that of TestPosvComebackMinedAndImported: epoch 10, gap 5, sign interval
// 2, a comeback window of 4 blocks. Gap block #25 elects A, B and D, #35
// elects A, C and D. A and C are penalized at #20, and each comes back at
// checkpoint #40 only with a BlockSign of #36 or #38 mined in #37-#39.
//
// One block behind: the receiver is still at #35 when the sender, at #36,
// sends its BlockSigns of #36. A, a signer on both sides of gap block #35, is
// admitted; C, a signer only from head #36, is rejected as underpriced and the
// fetcher remembers its hash, so an announcement of it is never fetched once
// the receiver is at #36. C's later BlockSigns are admitted but queued behind
// the missing nonce: C stays penalized at #40 while A comes back. Delivered
// again in full after the catch-up, C's first BlockSign is admitted, the later
// ones are pending at once and C comes back.
//
// No election record: the receiver lost its record of #35 and falls back to
// checkpoint #30 (B and D) for the whole window, so it rejects every BlockSign
// of A and C, which stay penalized, as under the previous checkpoint rule. The
// sender has the record and signs at the next nonces; once the record is back
// the receiver queues them behind the rejected ones.
//
// At #40 no rejected BlockSign is fetched on an announcement. Delivered again
// in full, every one is admitted, the queued ones promote, and #41 takes them.
//
// The previous rules are checked alongside: the receiver's checkpoint-only
// signer check rejects A and C in the whole window, while the previous sender
// check, the snapshot signers at the block, signed for A, so A's BlockSigns
// left a nonce gap there too.
func TestPosvSignerPeersMismatchAtGap(t *testing.T) {
	const (
		pending  = "pending"
		queued   = "queued"
		rejected = "rejected"
	)
	for _, tt := range []struct {
		name      string
		lag       bool              // the receiver imports #36 after the sender's BlockSigns of #36
		redeliver bool              // a peer sends C's rejected BlockSign again in full after the catch-up
		noRecord  bool              // the receiver deletes its election record of #35
		want      map[uint64]string // receiver's status of the BlockSigns of A and C at heads #36, #38, #40, as "A C"
		cp40      [2][]byte         // validators and penalties of checkpoint #40, as actor letters
	}{
		{
			name: "one block behind", lag: true,
			want: map[uint64]string{36: "pending rejected", 38: "pending queued", 40: "pending queued"},
			cp40: [2][]byte{[]byte("AD"), []byte("C")},
		},
		{
			name: "one block behind, delivered again", lag: true, redeliver: true,
			want: map[uint64]string{36: "pending pending", 38: "pending pending", 40: "pending pending"},
			cp40: [2][]byte{[]byte("ACD"), nil},
		},
		{
			name: "no election record", noRecord: true,
			want: map[uint64]string{36: "rejected rejected", 38: "rejected rejected", 40: "queued queued"},
			cp40: [2][]byte{[]byte("D"), []byte("AC")},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			keys := make([]*ecdsa.PrivateKey, 5)
			all := make([]common.Address, 5)
			alloc := core.GenesisAlloc{}
			for i := range keys {
				keys[i], _ = crypto.GenerateKey()
				all[i] = crypto.PubkeyToAddress(keys[i].PublicKey)
				alloc[all[i]] = core.GenesisAccount{Balance: big.NewInt(params.Ether)}
			}
			a, b, c, d := all[0], all[1], all[2], all[3]
			keyA, keyB, keyC, keyD, keyX := keys[0], keys[1], keys[2], keys[3], keys[4]
			letters := map[byte]common.Address{'A': a, 'B': b, 'C': c, 'D': d}
			addrs := func(ls []byte) []common.Address {
				var out []common.Address
				for _, l := range ls {
					out = append(out, letters[l])
				}
				return out
			}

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
			receiver, engine, receiverDB := newComebackNode(t, gspec)
			sender, senderEngine, senderDB := newComebackNode(t, gspec)
			bc := receiver.blockchain
			signer := types.LatestSigner(cfg)

			// newPool returns a pool on the receiver's chain with a price floor and the given signer check.
			newPool := func(isSigner func(common.Address) bool) *core.TxPool {
				config := core.DefaultTxPoolConfig
				config.Journal = ""
				pool := core.NewTxPool(config, cfg, bc)
				t.Cleanup(pool.Stop)
				pool.IsSigner = isSigner
				pool.SetGasPrice(big.NewInt(params.GWei))
				return pool
			}
			pool := newPool((&posvSigners{chain: bc, db: receiverDB}).isSigner)
			// previousSigner is the checkpoint-only check the pool used before: the validators of the head's checkpoint.
			previousSigner := func(addr common.Address) bool {
				cp := posv.GetCheckpointHeader(cfg.Posv, bc.CurrentHeader(), nil, bc)
				return cp != nil && common.IndexOf(posv.ExtractValidatorsFromCheckpointHeader(cp), addr) != -1
			}
			fetches := make(chan []common.Hash, 16)
			txFetcher := fetcher.NewTxFetcher(pool.Has, pool.AddRemotesSync, func(_ string, hashes []common.Hash) error {
				fetches <- hashes
				return nil
			})
			txFetcher.Start()
			defer txFetcher.Stop()
			// announce announces hashes and a hash never seen before from a new peer, and returns which of
			// hashes the fetcher requests with that hash.
			peers := 0
			announce := func(hashes ...common.Hash) []common.Hash {
				t.Helper()
				peers++
				peer := fmt.Sprintf("peer-%d", peers)
				control := crypto.Keccak256Hash([]byte(peer))
				if err := txFetcher.Notify(peer, append(append([]common.Hash{}, hashes...), control)); err != nil {
					t.Fatal(err)
				}
				select {
				case got := <-fetches:
					var requested []common.Hash
					found := false
					for _, h := range got {
						if h == control {
							found = true
						} else {
							requested = append(requested, h)
						}
					}
					if !found {
						t.Fatalf("fetch %x lacks the control hash", got)
					}
					return requested
				case <-time.After(5 * time.Second):
					t.Fatal("no fetch of the announced control hash")
				}
				return nil
			}

			actors := map[byte]*Ethereum{
				'A': newSignerNode(t, sender.blockchain, senderDB, keyA),
				'B': newSignerNode(t, sender.blockchain, senderDB, keyB),
				'C': newSignerNode(t, sender.blockchain, senderDB, keyC),
			}
			// settle waits until the pools dropped the transactions of block, which their reset on the new head does.
			settle := func(block *types.Block) {
				t.Helper()
				deadline := time.Now().Add(5 * time.Second)
				pools := []*core.TxPool{pool, actors['A'].txPool, actors['B'].txPool, actors['C'].txPool}
				for _, p := range pools {
					for _, tx := range block.Transactions() {
						for p.Get(tx.Hash()) != nil {
							if time.Now().After(deadline) {
								t.Fatalf("block #%d: tx %x still pooled", block.NumberU64(), tx.Hash())
							}
							time.Sleep(time.Millisecond)
						}
					}
				}
			}
			importTo := func(block *types.Block, nodes ...*Ethereum) {
				t.Helper()
				for _, node := range nodes {
					if _, err := node.blockchain.InsertChain(types.Blocks{block}); err != nil {
						t.Fatalf("block #%d: InsertChain: %v", block.NumberU64(), err)
					}
					if head := node.blockchain.CurrentBlock(); head.Hash() != block.Hash() {
						t.Fatalf("block #%d: head is #%d", block.NumberU64(), head.NumberU64())
					}
				}
				settle(block)
			}
			// build seals the next block on the receiver's head, B on even and D on odd heights, one period after
			// its parent, without importing it.
			build := func(txs types.Transactions) *types.Block {
				t.Helper()
				parent := bc.CurrentBlock()
				key := keyD
				if parent.NumberU64()%2 == 1 {
					key = keyB
				}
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
				for i, r := range receipts {
					if r.Status != types.ReceiptStatusSuccessful {
						t.Fatalf("block #%d: receipt %d failed", header.Number, i)
					}
				}
				header.GasUsed, header.Root = used, st.IntermediateRoot(cfg.IsEIP158(header.Number))
				block := types.NewBlock(header, txs, nil, receipts, trie.NewStackTrie(nil))
				sealed := block.Header()
				sig, err := crypto.Sign(posv.SealHash(sealed).Bytes(), key)
				if err != nil {
					t.Fatal(err)
				}
				copy(sealed.Extra[len(sealed.Extra)-posv.ExtraSeal:], sig)
				return block.WithSeal(sealed)
			}
			// produce builds the next block from the receiver pool's Pending(true), as its miner would.
			produce := func() *types.Block {
				t.Helper()
				pendingTxs, err := pool.Pending(true)
				if err != nil {
					t.Fatal(err)
				}
				var txs types.Transactions
				for _, l := range []byte("ABCD") {
					txs = append(txs, pendingTxs[letters[l]]...)
				}
				return build(txs)
			}
			stateNonce := func(addr common.Address) uint64 {
				st, err := bc.State()
				if err != nil {
					t.Fatal(err)
				}
				return st.GetNonce(addr)
			}
			// zeroSign is a zero-price BlockSign of block from key at its nonce in the receiver's head state.
			zeroSign := func(key *ecdsa.PrivateKey, block *types.Block) *types.Transaction {
				data := victionapi.CreateBlockSignData(block.Number(), block.Hash())
				tx, err := types.SignTx(types.NewTransaction(stateNonce(crypto.PubkeyToAddress(key.PublicKey)), cfg.Viction.ValidatorBlockSignContract,
					new(big.Int), 200000, new(big.Int), data), signer, key)
				if err != nil {
					t.Fatal(err)
				}
				return tx
			}
			status := func(tx *types.Transaction) string {
				from, err := types.Sender(signer, tx)
				if err != nil {
					t.Fatal(err)
				}
				pendingTxs, queuedTxs := pool.Content()
				for _, p := range pendingTxs[from] {
					if p.Hash() == tx.Hash() {
						return pending
					}
				}
				for _, q := range queuedTxs[from] {
					if q.Hash() == tx.Hash() {
						return queued
					}
				}
				return rejected
			}
			// sign runs the sign hooks of A, B and C at the sender's head and returns the BlockSign each one sent.
			seen := map[common.Hash]bool{}
			sign := func(want string) map[byte]*types.Transaction {
				t.Helper()
				head := sender.blockchain.CurrentBlock()
				sent := map[byte]*types.Transaction{}
				got := ""
				for _, l := range []byte("ABC") {
					for _, tx := range signHooks(t, actors[l], head) {
						if !seen[tx.Hash()] {
							seen[tx.Hash()] = true
							sent[l] = tx
							got += string(l)
						}
					}
				}
				if got != want {
					t.Fatalf("head #%d: sign hooks sent for %q, want %q", head.NumberU64(), got, want)
				}
				return sent
			}
			// deliver broadcasts txs to the receiver through its fetcher, and to a pool of its own with the
			// previous checkpoint rule, which never holds A or C before #40.
			deliver := func(peer string, txs ...*types.Transaction) {
				t.Helper()
				if err := txFetcher.Enqueue(peer, txs, false); err != nil {
					t.Fatal(err)
				}
				head := bc.CurrentBlock().NumberU64()
				previous := newPool(previousSigner)
				for _, tx := range txs {
					from, _ := types.Sender(signer, tx)
					if head < 40 && (from == a || from == c) && previousSigner(from) {
						t.Errorf("head #%d: previous rule holds %x", head, from)
					}
					want := error(core.ErrUnderpriced)
					if previousSigner(from) {
						want = nil
					}
					if err := previous.AddRemotesSync([]*types.Transaction{tx})[0]; err != want {
						t.Errorf("head #%d: previous rule, BlockSign of %x: err = %v, want %v", head, from, err, want)
					}
				}
			}
			checkStatus := func(head uint64, sent map[byte]*types.Transaction) {
				t.Helper()
				if got := status(sent['A']) + " " + status(sent['C']); got != tt.want[head] {
					t.Errorf("head #%d: BlockSigns of A and C are %q, want %q", head, got, tt.want[head])
				}
			}

			// Blocks #1-#34, with the candidate changes of TestPosvComebackMinedAndImported.
			candidates := map[uint64][]common.Address{11: {a, b, d}, 31: {a, c, d}}
			for n := uint64(1); n <= 34; n++ {
				var txs types.Transactions
				if vs, ok := candidates[n]; ok {
					var data []byte
					for slot, value := range candidateSlots(vs) {
						data = append(append(data, slot[:]...), value[:]...)
					}
					tx, err := types.SignTx(types.NewTransaction(stateNonce(all[4]), contract, new(big.Int), 1000000, new(big.Int), data), signer, keyX)
					if err != nil {
						t.Fatal(err)
					}
					txs = types.Transactions{tx}
				}
				importTo(build(txs), receiver, sender)
			}
			checkCheckpoint(t, bc.GetHeaderByNumber(20), []common.Address{b, d}, []common.Address{a, c})
			checkCheckpoint(t, bc.GetHeaderByNumber(30), []common.Address{b, d}, nil)

			// Head #34: A and B, elected at #25, sign; both are admitted and mined in #35.
			sent := sign("AB")
			deliver("sender", sent['A'], sent['B'])
			if got := status(sent['A']) + " " + status(sent['B']); got != "pending pending" {
				t.Fatalf("head #34: BlockSigns of A and B are %q", got)
			}
			importTo(produce(), receiver, sender)
			if n := len(bc.CurrentBlock().Transactions()); n != 2 {
				t.Fatalf("block #35 has %d txs, want the BlockSigns of A and B", n)
			}
			gap35 := bc.CurrentBlock().Header()
			if tt.noRecord {
				if err := receiverDB.Delete(append([]byte("posv-election-"), gap35.Hash().Bytes()...)); err != nil {
					t.Fatal(err)
				}
			}

			// Head #36. The sender's gate is the newest gap election at or below the parent: C signs, B no longer.
			block36 := produce()
			var rejectedTxs []*types.Transaction
			if tt.lag {
				importTo(block36, sender)
				sent = sign("AC")
				// B, elected at #25 only, is still a signer one block before; past #35 it is not, though the
				// previous rule kept it until #40.
				signB := zeroSign(keyB, block36)
				for _, rule := range []struct {
					name     string
					isSigner func(common.Address) bool
					want     error
				}{
					{"new", (&posvSigners{chain: bc, db: receiverDB}).isSigner, nil},
					{"previous", previousSigner, nil},
				} {
					if err := newPool(rule.isSigner).AddRemotesSync([]*types.Transaction{signB})[0]; err != rule.want {
						t.Errorf("head #35, %s rule: zero-price BlockSign of B: err = %v, want %v", rule.name, err, rule.want)
					}
				}
				deliver("sender", sent['A'], sent['C'])
				if got := status(sent['A']) + " " + status(sent['C']); got != "pending rejected" {
					t.Fatalf("head #35: BlockSigns of #36 from A and C are %q, want A pending, C rejected", got)
				}
				importTo(block36, receiver)
				for _, rule := range []struct {
					name     string
					isSigner func(common.Address) bool
					want     error
				}{
					{"new", (&posvSigners{chain: bc, db: receiverDB}).isSigner, core.ErrUnderpriced},
					{"previous", previousSigner, nil},
				} {
					if err := newPool(rule.isSigner).AddRemotesSync([]*types.Transaction{signB})[0]; err != rule.want {
						t.Errorf("head #36, %s rule: zero-price BlockSign of B: err = %v, want %v", rule.name, err, rule.want)
					}
				}
				// Caught up, the receiver would admit C's BlockSign, but the fetcher never requests it on an
				// announcement, as a new peer's transaction sync makes.
				if err := newPool((&posvSigners{chain: bc, db: receiverDB}).isSigner).AddRemotesSync([]*types.Transaction{sent['C']})[0]; err != nil {
					t.Errorf("head #36: C's BlockSign of #36 in a fresh pool: %v", err)
				}
				if got := announce(sent['C'].Hash()); len(got) != 0 {
					t.Errorf("head #36: fetcher requested %x, want none", got)
				}
				if tt.redeliver {
					// A peer's full broadcast skips the fetcher's cache.
					deliver("relay", sent['C'])
				}
			} else {
				importTo(block36, receiver, sender)
				sent = sign("AC")
				deliver("sender", sent['A'], sent['C'])
			}
			checkStatus(36, sent)
			for _, tx := range sent {
				if status(tx) == rejected {
					rejectedTxs = append(rejectedTxs, tx)
				}
			}
			// The previous sender check, the snapshot signers at the block, signed for A, not for C.
			if snap, err := senderEngine.GetSnapshot(sender.blockchain, block36.Header()); err != nil {
				t.Fatal(err)
			} else if _, okA := snap.Signers[a]; !okA {
				t.Errorf("head #36: previous sender check leaves A out")
			} else if _, okC := snap.Signers[c]; okC {
				t.Errorf("head #36: previous sender check holds C")
			}

			// Heads #37-#39: the sender signs #38 at the next nonces, with its earlier BlockSigns still pending
			// in its own pool unless mined.
			importTo(produce(), receiver, sender)
			sign("")
			importTo(produce(), receiver, sender)
			sent = sign("AC")
			// NextNonce follows the sender's own pending BlockSigns, which hold every one the receiver rejected.
			for _, l := range []byte("AC") {
				local, _ := actors[l].txPool.Content()
				unmined := len(sentBy(rejectedTxs, signer, letters[l]))
				if n := len(local[letters[l]]); n != 1+unmined {
					t.Errorf("head #38: %c has %d pending in its own pool, want %d", l, n, 1+unmined)
				}
				if got, want := sent[l].Nonce(), map[byte]uint64{'A': 2, 'C': 1}[l]; got != want {
					t.Errorf("head #38: BlockSign of %c has nonce %d, want %d", l, got, want)
				}
			}
			deliver("sender", sent['A'], sent['C'])
			checkStatus(38, sent)
			for _, tx := range sent {
				if status(tx) == rejected {
					rejectedTxs = append(rejectedTxs, tx)
				}
			}
			importTo(produce(), receiver, sender)
			sign("")

			// Checkpoint #40 from the receiver's blocks.
			importTo(produce(), receiver, sender)
			for _, node := range []*Ethereum{receiver, sender} {
				checkCheckpoint(t, node.blockchain.GetHeaderByNumber(40), addrs(tt.cp40[0]), addrs(tt.cp40[1]))
			}
			if tt.noRecord {
				if err := posv.WriteElection(receiverDB, gap35.Hash(), []common.Address{a, c, d}); err != nil {
					t.Fatal(err)
				}
			}
			sent = sign("AC")
			deliver("sender", sent['A'], sent['C'])
			checkStatus(40, sent)
			// No rejected BlockSign is ever requested again on an announcement.
			for _, tx := range rejectedTxs {
				if got := announce(tx.Hash()); len(got) != 0 {
					t.Errorf("head #40: fetcher requested rejected %x", got)
				}
			}
			// Delivered again in full, the rejected BlockSigns are admitted, the queued ones behind them
			// promote, and the next block takes all of them.
			if len(rejectedTxs) > 0 {
				deliver("relay", rejectedTxs...)
			}
			pendingTxs, err := pool.Pending(true)
			if err != nil {
				t.Fatal(err)
			}
			_, queuedTxs := pool.Content()
			for _, l := range []byte("AC") {
				if n := len(queuedTxs[letters[l]]); n != 0 {
					t.Errorf("head #40: %c has %d queued after the delivery", l, n)
				}
				st, err := sender.blockchain.State()
				if err != nil {
					t.Fatal(err)
				}
				if got, want := len(pendingTxs[letters[l]]), int(sent[l].Nonce()-st.GetNonce(letters[l])+1); got != want {
					t.Errorf("head #40: Pending(true) holds %d of %c, want %d", got, l, want)
				}
			}
			importTo(produce(), receiver, sender)
			if n := len(bc.CurrentBlock().Transactions()); n != len(pendingTxs[a])+len(pendingTxs[c]) {
				t.Errorf("block #41 has %d txs, want %d", n, len(pendingTxs[a])+len(pendingTxs[c]))
			}
		})
	}
}

// sentBy returns the transactions of txs sent by from.
func sentBy(txs []*types.Transaction, signer types.Signer, from common.Address) []*types.Transaction {
	var out []*types.Transaction
	for _, tx := range txs {
		if s, err := types.Sender(signer, tx); err == nil && s == from {
			out = append(out, tx)
		}
	}
	return out
}

// TestPosvSignerPeersMismatchMainnetHeads computes, with the mainnet and
// victest values (epoch 900, gap 5, sign interval 15, comeback window 150),
// how far a receiver's head must be from the sender's for the two to resolve
// the signers from different sources at a block the sender signs. Under the
// new rule the source is the newest gap block at or below the head's parent,
// switching at head G+1 (896 of each epoch); under the previous rule it was
// the head's checkpoint, switching at 900.
//
// No sign block lies in 896-899, and the comeback window's sign blocks are
// 750-885, so under the new rule a receiver must be 5 blocks behind at the
// checkpoint's BlockSign, or 11 ahead of a sender signing #885, to disagree.
// Under the previous rule one block behind at the checkpoint was enough.
func TestPosvSignerPeersMismatchMainnetHeads(t *testing.T) {
	for name, cfg := range map[string]*params.ChainConfig{"viction": params.VictionChainConfig, "victest": params.VictestChainConfig} {
		t.Run(name, func(t *testing.T) {
			pc, vc := cfg.Posv, cfg.Viction
			if pc.Epoch != 900 || pc.Gap != 5 || vc.ValidatorSignInterval != 15 || vc.PenaltyComebackBlockCount != 150 || vc.PenaltyEpochCount != 4 ||
				vc.RandomizerCommitNthBlock != 800 || vc.RandomizerRevealNthBlock != 850 || vc.RandomizerFinaleNthBlock != 900 {
				t.Fatalf("unexpected config %+v %+v", pc, vc)
			}
			base := 100 * pc.Epoch // any checkpoint well past genesis
			cp := base + pc.Epoch
			gap := cp - pc.Gap
			newSource := func(head uint64) uint64 {
				g, _ := posvNewestGap(pc, head)
				return g
			}
			previousSource := func(head uint64) uint64 { return head - head%pc.Epoch }

			var window []uint64
			for s := base + 1; s <= cp; s++ {
				if s%vc.ValidatorSignInterval != 0 {
					continue
				}
				if s > gap && s < cp {
					t.Errorf("sign block %d lies between gap block %d and checkpoint %d", s, gap, cp)
				}
				if s >= cp-vc.PenaltyComebackBlockCount && s < cp {
					window = append(window, s)
				}
			}
			if len(window) != 10 || window[0] != cp-150 || window[9] != gap-10 {
				t.Errorf("comeback window sign blocks = %v", window)
			}
			// Commit phase heads all resolve to the previous gap block, as does the reveal at its first head.
			for h := base + vc.RandomizerCommitNthBlock; h <= base+vc.RandomizerRevealNthBlock; h++ {
				if newSource(h) != gap-pc.Epoch {
					t.Errorf("randomizer head %d resolves gap %d", h, newSource(h))
				}
			}

			// lag returns the smallest distance from a sign block at which a receiver behind (or ahead) resolves
			// another source, and that sign block.
			lag := func(source func(uint64) uint64, ahead bool) (uint64, uint64) {
				best, at := pc.Epoch, uint64(0)
				for s := base + vc.ValidatorSignInterval; s <= cp; s += vc.ValidatorSignInterval {
					for k := uint64(1); k < best; k++ {
						h := s - k
						if ahead {
							h = s + k
						}
						if source(h) != source(s) {
							best, at = k, s
							break
						}
					}
				}
				return best, at
			}
			for _, tc := range []struct {
				rule      string
				source    func(uint64) uint64
				ahead     bool
				dist, num uint64
			}{
				{"new", newSource, false, 5, cp},
				{"new", newSource, true, 11, gap - 10},
				{"previous", previousSource, false, 1, cp},
				{"previous", previousSource, true, 15, gap - 10},
			} {
				if dist, num := lag(tc.source, tc.ahead); dist != tc.dist || num != tc.num {
					t.Errorf("%s rule, receiver ahead %v: smallest lag %d at sign block %d, want %d at %d", tc.rule, tc.ahead, dist, num, tc.dist, tc.num)
				}
			}
		})
	}
}
