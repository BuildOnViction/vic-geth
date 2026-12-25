// Copyright 2026 The Vic-geth Authors
// POSV-specific transaction pool tests.
// Tests ensure:
// 1. Old code (non-POSV, Ethash) still works unchanged.
// 2. New code (POSV) handles special transactions (BlockSigner, Randomize) correctly.
// 3. ApplyTransaction routes correctly for both consensus engines.

package core

import (
	"crypto/ecdsa"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/consensus"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/event"
	"github.com/ethereum/go-ethereum/params"
)

// --- Test chain configs ---

var (
	// blockSignerAddr is the block signer contract address (0x89)
	blockSignerAddr = common.HexToAddress("0x0000000000000000000000000000000000000089")
	// randomizerAddr is the randomize contract address (0x90)
	randomizerAddr = common.HexToAddress("0x0000000000000000000000000000000000000090")

	// testPosvConfig is a minimal POSV chain config for testing.
	testPosvConfig = &params.ChainConfig{
		ChainID:           big.NewInt(69),
		HomesteadBlock:    big.NewInt(0),
		EIP150Block:       big.NewInt(0),
		EIP155Block:       big.NewInt(0),
		EIP158Block:       big.NewInt(0),
		ByzantiumBlock:    big.NewInt(0),
		TIP2019Block:      big.NewInt(0),
		TIPSigningBlock:   big.NewInt(0),
		TIPRandomizeBlock: big.NewInt(0),
		TIPGasPriceBlock:  big.NewInt(0),
		Posv:              &params.PosvConfig{Period: 2, Epoch: 900, Gap: 5},
		Viction: &params.VictionConfig{
			ValidatorBlockSignContract: blockSignerAddr,
			RandomizerContract:         randomizerAddr,
			VRC25GasPrice:              (*math.Decimal256)(big.NewInt(2500)),
		},
	}
)

// setupTxPoolPosv creates a txpool with POSV chain config.
func setupTxPoolPosv() (*TxPool, *ecdsa.PrivateKey) {
	statedb, _ := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	blockchain := &testBlockChain{statedb, 84000000, new(event.Feed)}

	key, _ := crypto.GenerateKey()
	pool := NewTxPool(testTxPoolConfig, testPosvConfig, blockchain)
	return pool, key
}

// setupTxPoolEthash creates a txpool with standard Ethash config (non-POSV).
func setupTxPoolEthash() (*TxPool, *ecdsa.PrivateKey) {
	return setupTxPool() // uses params.TestChainConfig (Ethash)
}

// makeBlockSignerTx creates a BlockSigner special tx: sign(uint256 blockNumber, bytes32 blockHash)
func makeBlockSignerTx(nonce uint64, blockNum uint64, blockHash common.Hash, key *ecdsa.PrivateKey) *types.Transaction {
	// ABI: selector(4) + uint256(32) + bytes32(32) = 68 bytes
	data := make([]byte, 68)
	// sign method selector: 0xe341eaa4
	data[0] = 0xe3
	data[1] = 0x41
	data[2] = 0xea
	data[3] = 0xa4
	// uint256 block number (big-endian, last 8 bytes of 32-byte word)
	data[28] = byte(blockNum >> 56)
	data[29] = byte(blockNum >> 48)
	data[30] = byte(blockNum >> 40)
	data[31] = byte(blockNum >> 32)
	data[32] = byte(blockNum >> 24)
	data[33] = byte(blockNum >> 16)
	data[34] = byte(blockNum >> 8)
	data[35] = byte(blockNum)
	// bytes32 block hash
	copy(data[36:68], blockHash.Bytes())

	tx := types.NewTransaction(nonce, blockSignerAddr, big.NewInt(0), 100000, big.NewInt(0), data)
	signedTx, _ := types.SignTx(tx, types.NewEIP155Signer(big.NewInt(69)), key)
	return signedTx
}

// makeRandomizeTx creates a Randomize contract tx (e.g. setSecret).
func makeRandomizeTx(nonce uint64, gasPrice *big.Int, key *ecdsa.PrivateKey) *types.Transaction {
	// Just a tx to the Randomize contract with some data
	data := make([]byte, 100) // arbitrary payload
	tx := types.NewTransaction(nonce, randomizerAddr, big.NewInt(0), 100000, gasPrice, data)
	signedTx, _ := types.SignTx(tx, types.NewEIP155Signer(big.NewInt(69)), key)
	return signedTx
}

// makeRegularTx creates a normal value transfer tx.
func makeRegularTx(nonce uint64, gasPrice *big.Int, key *ecdsa.PrivateKey) *types.Transaction {
	to := common.HexToAddress("0x1234567890abcdef1234567890abcdef12345678")
	tx := types.NewTransaction(nonce, to, big.NewInt(1000), 21000, gasPrice, nil)
	signedTx, _ := types.SignTx(tx, types.NewEIP155Signer(big.NewInt(69)), key)
	return signedTx
}

// --- Tests: Ethash (non-POSV) still works ---

func TestTxPool_Ethash_RegularTxAccepted(t *testing.T) {
	pool, key := setupTxPoolEthash()
	defer pool.Stop()

	addr := crypto.PubkeyToAddress(key.PublicKey)
	pool.currentState.AddBalance(addr, big.NewInt(1000000000))

	tx := transaction(0, 100000, key)
	if err := pool.AddRemote(tx); err != nil {
		t.Fatalf("ethash: regular tx should be accepted, got: %v", err)
	}
	pending, _ := pool.Pending()
	if len(pending[addr]) != 1 {
		// Check if it ended up in the queue (normal for freshly added txs)
		if pool.queue[addr] == nil || pool.queue[addr].Len() != 1 {
			t.Fatal("ethash: regular tx not in pending or queue")
		}
	}
}

func TestTxPool_Ethash_UnderpricedTxRejected(t *testing.T) {
	pool, key := setupTxPoolEthash()
	defer pool.Stop()

	addr := crypto.PubkeyToAddress(key.PublicKey)
	pool.currentState.AddBalance(addr, big.NewInt(1000000000))

	// Set pool min gas price above 0
	pool.SetGasPrice(big.NewInt(100))

	tx := pricedTransaction(0, 100000, big.NewInt(1), key)
	err := pool.AddRemote(tx)
	if err != ErrUnderpriced {
		t.Fatalf("ethash: underpriced tx should be rejected, got: %v", err)
	}
}

func TestTxPool_Ethash_SpecialTxNotExempt(t *testing.T) {
	// On Ethash chains, a "special" tx (to 0x89) is NOT exempt from gas price
	// because Posv is nil → isPosvSpecialTx returns false.
	pool, key := setupTxPoolEthash()
	defer pool.Stop()

	addr := crypto.PubkeyToAddress(key.PublicKey)
	pool.currentState.AddBalance(addr, big.NewInt(1000000000))

	pool.SetGasPrice(big.NewInt(100))

	// Create a tx to blocksigner contract with zero gas price
	data := make([]byte, 68)
	data[0], data[1], data[2], data[3] = 0xe3, 0x41, 0xea, 0xa4
	tx := types.NewTransaction(0, blockSignerAddr, big.NewInt(0), 100000, big.NewInt(0), data)
	signedTx, _ := types.SignTx(tx, types.HomesteadSigner{}, key)

	err := pool.AddRemote(signedTx)
	if err != ErrUnderpriced {
		t.Fatalf("ethash: blocksigner tx should NOT be exempt from gas price, got: %v", err)
	}
}

// --- Tests: POSV special tx handling ---

func TestTxPool_Posv_BlockSignerTxAccepted_ZeroGasPrice(t *testing.T) {
	pool, key := setupTxPoolPosv()
	defer pool.Stop()

	addr := crypto.PubkeyToAddress(key.PublicKey)
	pool.currentState.AddBalance(addr, big.NewInt(1000000000))
	pool.SetGasPrice(big.NewInt(2500))

	// Set IsSigner to recognize this address
	pool.IsSigner = func(a common.Address) bool { return a == addr }

	tx := makeBlockSignerTx(0, 100, common.HexToHash("0xdeadbeef"), key)

	if err := pool.AddRemote(tx); err != nil {
		t.Fatalf("posv: block signer tx from signer should be accepted with zero gas price, got: %v", err)
	}
}

func TestTxPool_Posv_BlockSignerTxRejected_NonSigner(t *testing.T) {
	pool, key := setupTxPoolPosv()
	defer pool.Stop()

	addr := crypto.PubkeyToAddress(key.PublicKey)
	pool.currentState.AddBalance(addr, big.NewInt(1000000000))
	pool.SetGasPrice(big.NewInt(2500))

	// This address is NOT a signer
	pool.IsSigner = func(a common.Address) bool { return false }

	tx := makeBlockSignerTx(0, 100, common.HexToHash("0xdeadbeef"), key)

	err := pool.AddRemote(tx)
	if err != ErrUnderpriced {
		t.Fatalf("posv: block signer tx from non-signer should be rejected (underpriced), got: %v", err)
	}
}

func TestTxPool_Posv_RandomizeTxAccepted_ZeroGasPrice(t *testing.T) {
	pool, key := setupTxPoolPosv()
	defer pool.Stop()

	addr := crypto.PubkeyToAddress(key.PublicKey)
	pool.currentState.AddBalance(addr, big.NewInt(1000000000))
	pool.SetGasPrice(big.NewInt(2500))

	pool.IsSigner = func(a common.Address) bool { return a == addr }

	tx := makeRandomizeTx(0, big.NewInt(0), key)

	if err := pool.AddRemote(tx); err != nil {
		t.Fatalf("posv: randomize tx from signer should be accepted with zero gas price, got: %v", err)
	}
}

func TestTxPool_Posv_RegularTxRejected_ZeroGasPrice(t *testing.T) {
	pool, key := setupTxPoolPosv()
	defer pool.Stop()

	addr := crypto.PubkeyToAddress(key.PublicKey)
	pool.currentState.AddBalance(addr, big.NewInt(1000000000))
	pool.SetGasPrice(big.NewInt(2500))

	pool.IsSigner = func(a common.Address) bool { return a == addr }

	// Regular tx with zero gas price should still be rejected
	tx := makeRegularTx(0, big.NewInt(0), key)

	err := pool.AddRemote(tx)
	if err != ErrUnderpriced {
		t.Fatalf("posv: regular tx with zero gas price should be rejected, got: %v", err)
	}
}

func TestTxPool_Posv_RegularTxAccepted_SufficientGasPrice(t *testing.T) {
	pool, key := setupTxPoolPosv()
	defer pool.Stop()

	addr := crypto.PubkeyToAddress(key.PublicKey)
	pool.currentState.AddBalance(addr, big.NewInt(1000000000))
	pool.SetGasPrice(big.NewInt(2500))

	tx := makeRegularTx(0, big.NewInt(2500), key)

	if err := pool.AddRemote(tx); err != nil {
		t.Fatalf("posv: regular tx with sufficient gas price should be accepted, got: %v", err)
	}
}

func TestTxPool_Posv_SpecialTxSkipsIntrinsicGas(t *testing.T) {
	pool, key := setupTxPoolPosv()
	defer pool.Stop()

	addr := crypto.PubkeyToAddress(key.PublicKey)
	pool.currentState.AddBalance(addr, big.NewInt(1000000000))

	pool.IsSigner = func(a common.Address) bool { return a == addr }

	// Create a blocksigner tx with very low gas limit (below intrinsic gas for 68 bytes of data)
	data := make([]byte, 68)
	data[0], data[1], data[2], data[3] = 0xe3, 0x41, 0xea, 0xa4
	tx := types.NewTransaction(0, blockSignerAddr, big.NewInt(0), 100, big.NewInt(0), data) // gas=100, way below intrinsic
	signedTx, _ := types.SignTx(tx, types.NewEIP155Signer(big.NewInt(69)), key)

	// On POSV, special txs skip intrinsic gas check
	if err := pool.AddRemote(signedTx); err != nil {
		t.Fatalf("posv: special tx should skip intrinsic gas check, got: %v", err)
	}
}

// Only a known signer may send a special transaction below the intrinsic gas. Anyone else is checked like a normal
// transaction, and real signer transactions (gas limit 200000) are unaffected.
func TestTxPoolPosvSpecialTxIntrinsicGas(t *testing.T) {
	signerKey, _ := crypto.GenerateKey()
	signer := crypto.PubkeyToAddress(signerKey.PublicKey)
	huge := new(big.Int).Exp(big.NewInt(10), big.NewInt(30), nil)
	data := make([]byte, 68)
	data[0], data[1], data[2], data[3] = 0xe3, 0x41, 0xea, 0xa4

	tests := []struct {
		name     string
		fromKey  bool // true: signer key, false: a fresh non-signer key
		noSigner bool // pool without an IsSigner hook
		to       common.Address
		gas      uint64
		price    *big.Int
		balance  bool
		wantErr  error
	}{
		{"signer below intrinsic gas", true, false, blockSignerAddr, 100, big.NewInt(0), false, nil},
		{"signer real sign tx", true, false, blockSignerAddr, 200000, big.NewInt(0), false, nil},
		{"non-signer gas limit 0 to 0x89", false, false, blockSignerAddr, 0, huge, false, ErrIntrinsicGas},
		{"non-signer gas limit 0 to 0x90", false, false, randomizerAddr, 0, huge, false, ErrIntrinsicGas},
		{"no signer hook below intrinsic gas", true, true, blockSignerAddr, 100, big.NewInt(1), true, ErrIntrinsicGas},
		{"non-signer normal tx to 0x90", false, false, randomizerAddr, 200000, big.NewInt(1), true, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool, _ := setupTxPoolPosv()
			defer pool.Stop()
			if !tt.noSigner {
				pool.IsSigner = func(a common.Address) bool { return a == signer }
			}
			key := signerKey
			if !tt.fromKey {
				key, _ = crypto.GenerateKey()
			}
			if tt.balance {
				pool.currentState.AddBalance(crypto.PubkeyToAddress(key.PublicKey), big.NewInt(1e18))
			}
			tx, _ := types.SignTx(types.NewTransaction(0, tt.to, big.NewInt(0), tt.gas, tt.price, data), types.NewEIP155Signer(big.NewInt(69)), key)
			if err := pool.AddRemote(tx); err != tt.wantErr {
				t.Fatalf("AddRemote error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

// Accounts without VIC cannot fill the pool with gas-limit-0 special transactions anymore, so a normal transaction
// from a peer is still accepted.
func TestTxPoolPosvZeroGasLimitSpecialTxFlood(t *testing.T) {
	statedb, _ := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	blockchain := &testBlockChain{statedb, 84000000, new(event.Feed)}
	cfg := testTxPoolConfig
	cfg.GlobalSlots = 32
	cfg.GlobalQueue = 1
	pool := NewTxPool(cfg, testPosvConfig, blockchain)
	defer pool.Stop()
	pool.IsSigner = func(common.Address) bool { return false }

	huge := new(big.Int).Exp(big.NewInt(10), big.NewInt(30), nil)
	for i := 0; i < 33; i++ {
		key, _ := crypto.GenerateKey() // no VIC
		tx, _ := types.SignTx(types.NewTransaction(0, randomizerAddr, big.NewInt(0), 0, huge, nil), types.NewEIP155Signer(big.NewInt(69)), key)
		if err := pool.AddRemote(tx); err != ErrIntrinsicGas {
			t.Fatalf("flood tx %d: error = %v, want %v", i, err, ErrIntrinsicGas)
		}
	}
	if pending, queued := pool.Stats(); pending != 0 || queued != 0 {
		t.Fatalf("pool holds flood transactions: pending=%d queued=%d", pending, queued)
	}
	key, _ := crypto.GenerateKey()
	pool.currentState.AddBalance(crypto.PubkeyToAddress(key.PublicKey), big.NewInt(1e18))
	if err := pool.AddRemote(makeRegularTx(0, big.NewInt(1000000000), key)); err != nil {
		t.Fatalf("normal transaction rejected: %v", err)
	}
}

func TestTxPool_Posv_SpecialTxPromotedDirectly(t *testing.T) {
	pool, key := setupTxPoolPosv()
	defer pool.Stop()

	addr := crypto.PubkeyToAddress(key.PublicKey)
	pool.currentState.AddBalance(addr, big.NewInt(1000000000))

	pool.IsSigner = func(a common.Address) bool { return a == addr }

	tx := makeBlockSignerTx(0, 100, common.HexToHash("0xdeadbeef"), key)

	if err := pool.AddRemote(tx); err != nil {
		t.Fatalf("posv: special tx should be accepted, got: %v", err)
	}

	// Special txs from signers should be promoted directly to pending
	pending, _ := pool.Pending()
	if len(pending[addr]) == 0 {
		t.Fatal("posv: special tx should be directly in pending")
	}
	if pending[addr][0].Hash() != tx.Hash() {
		t.Fatal("posv: wrong tx in pending")
	}
}

func TestTxPool_Posv_DuplicateSpecialTxRejected(t *testing.T) {
	pool, key := setupTxPoolPosv()
	defer pool.Stop()

	addr := crypto.PubkeyToAddress(key.PublicKey)
	pool.currentState.AddBalance(addr, big.NewInt(1000000000))

	pool.IsSigner = func(a common.Address) bool { return a == addr }

	tx1 := makeBlockSignerTx(0, 100, common.HexToHash("0xdeadbeef"), key)
	tx2 := makeBlockSignerTx(0, 200, common.HexToHash("0xcafebabe"), key) // same nonce, different content

	if err := pool.AddRemote(tx1); err != nil {
		t.Fatalf("posv: first special tx should be accepted, got: %v", err)
	}

	err := pool.AddRemote(tx2)
	if err == nil {
		t.Fatal("posv: duplicate special tx (same nonce) should be rejected")
	}
}

func TestTxPool_Posv_NonceTooLow(t *testing.T) {
	pool, key := setupTxPoolPosv()
	defer pool.Stop()

	addr := crypto.PubkeyToAddress(key.PublicKey)
	pool.currentState.AddBalance(addr, big.NewInt(1000000000))
	pool.currentState.SetNonce(addr, 5) // state nonce = 5

	pool.IsSigner = func(a common.Address) bool { return a == addr }

	// Try to add a tx with nonce 3 (below state nonce)
	tx := makeBlockSignerTx(3, 100, common.HexToHash("0xdeadbeef"), key)

	err := pool.AddRemote(tx)
	if err != ErrNonceTooLow {
		t.Fatalf("posv: tx with nonce too low should be rejected, got: %v", err)
	}
}

// The sender must hold minFee plus the amount it sends out of its own balance:
// transfer(to, value) is 68 bytes and transferFrom(from, to, value) is 100 bytes.
// The token ignores extra trailing calldata, so padding must not hide the value.
func TestValidateSponsoredTxTransferValue(t *testing.T) {
	token := common.HexToAddress("0x00000000000000000000000000000000000000aa")
	sender := common.HexToAddress("0x00000000000000000000000000000000000000bb")
	other := common.HexToAddress("0x00000000000000000000000000000000000000cc")

	transfer := append(common.Hex2Bytes(state.TransferMethodHex), make([]byte, 64)...)
	transfer[4+31], transfer[4+63] = 0x01, 5
	transferFrom := func(from common.Address) []byte {
		data := append(common.Hex2Bytes(state.TransferFromMethodHex), make([]byte, 96)...)
		copy(data[4+12:4+32], from.Bytes())
		data[4+63], data[4+95] = 0x01, 5
		return data
	}

	tests := []struct {
		name    string
		data    []byte
		balance int64
		wantErr error
	}{
		{"transfer, enough for minFee and value", transfer, 15, nil},
		{"transfer, not enough for minFee and value", transfer, 14, ErrInsufficientFee},
		{"transferFrom own tokens, enough for minFee and value", transferFrom(sender), 15, nil},
		{"transferFrom own tokens, not enough for minFee and value", transferFrom(sender), 14, ErrInsufficientFee},
		{"transferFrom another owner, value not taken from the sender", transferFrom(other), 10, nil},
		{"transfer with trailing bytes, not enough for minFee and value", append(append([]byte{}, transfer...), 0xff), 14, ErrInsufficientFee},
		{"transferFrom with trailing bytes, not enough for minFee and value", append(transferFrom(sender), 0xff), 14, ErrInsufficientFee},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			statedb, _ := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
			statedb.SetState(token, state.StorageLocationFromSlot(1).Hash(), common.BigToHash(big.NewInt(10))) // minFee slot
			statedb.VicSetVrc25Balance(token, sender, big.NewInt(tt.balance))
			if err := ValidateSponsoredTx(statedb, token, sender, tt.data); !errors.Is(err, tt.wantErr) {
				t.Fatalf("ValidateSponsoredTx error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

// exemptTestPool is a PoSV pool at a 1 gwei minimum price, as on a validator,
// holding one transaction of each kind the price exemption covers.
type exemptTestPool struct {
	pool            *TxPool
	registry, token common.Address
	addrA           common.Address
	txs             []*types.Transaction // signB, randB, zeroGas, regular, signA
}

// Set up a PoSV pool holding, received from a peer: a block-sign and a randomize
// transaction of validator B and a zero-gas transaction of a user without VIC, all
// at price 0, and a regular transaction paying 1 gwei. Validator A's own block-sign
// transaction is added as local.
func setupExemptTestPool(t *testing.T) *exemptTestPool {
	t.Helper()
	registry := common.HexToAddress("0x8c0faeb5c6bed2129b8674f262fd45c4e9468bee")
	token := common.HexToAddress("0x00000000000000000000000000000000000000aa")
	config := *testPosvConfig
	vc := *testPosvConfig.Viction
	vc.VRC25RegistryContract = registry
	config.Viction = &vc

	keyA, _ := crypto.GenerateKey()
	keyB, _ := crypto.GenerateKey()
	keyUser, _ := crypto.GenerateKey()
	keyRich, _ := crypto.GenerateKey()
	addrA, addrB := crypto.PubkeyToAddress(keyA.PublicKey), crypto.PubkeyToAddress(keyB.PublicKey)

	statedb, _ := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	statedb.SetState(registry, state.StorageLocationFromSlot(1).Hash(), common.BigToHash(big.NewInt(1)))
	statedb.VicSetZeroGasCapacity(registry, token, big.NewInt(1e18))
	statedb.SetState(token, state.StorageLocationFromSlot(1).Hash(), common.BigToHash(big.NewInt(10))) // minFee slot
	statedb.VicSetVrc25Balance(token, crypto.PubkeyToAddress(keyUser.PublicKey), big.NewInt(100))
	statedb.AddBalance(crypto.PubkeyToAddress(keyRich.PublicKey), big.NewInt(1e18))
	blockchain := &testBlockChain{statedb, 84000000, new(event.Feed)}
	pool := NewTxPool(testTxPoolConfig, &config, blockchain)
	t.Cleanup(pool.Stop)
	pool.IsSigner = func(a common.Address) bool { return a == addrA || a == addrB }
	pool.SetGasPrice(big.NewInt(params.GWei))

	signer := types.NewEIP155Signer(config.ChainID)
	transfer := append(common.Hex2Bytes(state.TransferMethodHex), make([]byte, 64)...)
	transfer[4+31], transfer[4+63] = 0x01, 5 // transfer(0x01, 5): needs minFee 10 + 5 token
	zeroGas, _ := types.SignTx(types.NewTransaction(0, token, big.NewInt(0), 100000, big.NewInt(0), transfer), signer, keyUser)
	regular, _ := types.SignTx(types.NewTransaction(0, common.HexToAddress("0x01"), big.NewInt(1), params.TxGas, big.NewInt(params.GWei), nil), signer, keyRich)
	remotes := []*types.Transaction{
		makeBlockSignerTx(0, 100, common.HexToHash("0xb1"), keyB),
		makeRandomizeTx(1, big.NewInt(0), keyB),
		zeroGas,
		regular,
	}
	for i, err := range pool.AddRemotesSync(remotes) {
		if err != nil {
			t.Fatalf("remote tx %d rejected: %v", i, err)
		}
	}
	signA := makeBlockSignerTx(0, 100, common.HexToHash("0xa1"), keyA)
	if err := pool.AddLocal(signA); err != nil {
		t.Fatal(err)
	}
	return &exemptTestPool{pool: pool, registry: registry, token: token, addrA: addrA, txs: append(remotes, signA)}
}

// Withdraw the exemption of validator B's transactions and of the zero-gas one.
func (p *exemptTestPool) revokeExemption() {
	p.pool.IsSigner = func(a common.Address) bool { return a == p.addrA }
	p.pool.currentState.VicSetZeroGasCapacity(p.registry, p.token, big.NewInt(0))
}

func pendingContains(pending map[common.Address]types.Transactions, tx *types.Transaction) bool {
	for _, txs := range pending {
		for _, pooled := range txs {
			if pooled.Hash() == tx.Hash() {
				return true
			}
		}
	}
	return false
}

var exemptTestTxNames = []string{"block-sign of B", "randomize of B", "zero-gas", "regular 1 gwei", "local block-sign of A"}

// Check that raising the minimum price keeps the transactions exempt at admission
// and drops the ones that pay too little and are not, or no longer, exempt.
func TestTxPoolPosvSetGasPriceKeepsExemptTxs(t *testing.T) {
	tests := []struct {
		name   string
		change func(p *exemptTestPool)
		want   []bool // still in the pool, in exemptTestTxNames order
	}{
		{"exempt transactions stay", func(*exemptTestPool) {}, []bool{true, true, true, false, true}},
		{"transactions no longer exempt are dropped", (*exemptTestPool).revokeExemption, []bool{false, false, false, false, true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := setupExemptTestPool(t)
			tt.change(p)
			p.pool.SetGasPrice(big.NewInt(2 * params.GWei))
			for i, tx := range p.txs {
				if got := p.pool.Get(tx.Hash()) != nil; got != tt.want[i] {
					t.Errorf("%s: in pool = %v, want %v", exemptTestTxNames[i], got, tt.want[i])
				}
			}
		})
	}
}

// Check that a non-PoSV pool keeps the upstream price handling: a remote
// transaction below the minimum price is dropped when the price is raised.
func TestTxPoolEthashUnderpricedRemoteDropped(t *testing.T) {
	pool, key := setupTxPoolEthash()
	defer pool.Stop()
	pool.currentState.AddBalance(crypto.PubkeyToAddress(key.PublicKey), big.NewInt(1e18))
	pool.SetGasPrice(big.NewInt(params.GWei))
	tx := pricedTransaction(0, params.TxGas, big.NewInt(params.GWei), key)
	if err := pool.AddRemote(tx); err != nil {
		t.Fatal(err)
	}

	pool.SetGasPrice(big.NewInt(3 * params.GWei))
	if pool.Get(tx.Hash()) != nil {
		t.Errorf("remote tx below the raised price is still in the pool")
	}
}

// Check exempt and underpriced regular transactions of the same sender: the regular
// one is dropped and the exempt one stays in the pool, queued if a dropped transaction
// came before it in nonce order.
func TestTxPoolPosvExemptAndUnderpricedSameSender(t *testing.T) {
	setup := func(t *testing.T) (p *exemptTestPool, regularB, regularC, signC *types.Transaction) {
		p = setupExemptTestPool(t)
		keyB, _ := crypto.GenerateKey()
		keyC, _ := crypto.GenerateKey()
		addrB, addrC := crypto.PubkeyToAddress(keyB.PublicKey), crypto.PubkeyToAddress(keyC.PublicKey)
		p.pool.mu.Lock()
		p.pool.IsSigner = func(a common.Address) bool { return a == addrB || a == addrC }
		p.pool.currentState.AddBalance(addrB, big.NewInt(1e18))
		p.pool.currentState.AddBalance(addrC, big.NewInt(1e18))
		p.pool.mu.Unlock()

		// Validator B: exempt transactions first, then a regular one.
		// Validator C: a regular transaction first, then an exempt one.
		regularB = makeRegularTx(2, big.NewInt(params.GWei), keyB)
		regularC = makeRegularTx(0, big.NewInt(params.GWei), keyC)
		signC = makeBlockSignerTx(1, 100, common.HexToHash("0xc1"), keyC)
		txs := []*types.Transaction{makeBlockSignerTx(0, 100, common.HexToHash("0xb2"), keyB), makeRandomizeTx(1, big.NewInt(0), keyB), regularB, regularC, signC}
		for i, err := range p.pool.AddRemotesSync(txs) {
			if err != nil {
				t.Fatalf("tx %d rejected: %v", i, err)
			}
		}
		p.txs = txs
		return p, regularB, regularC, signC
	}
	names := []string{"block-sign of B", "randomize of B", "regular of B", "regular of C", "block-sign of C"}

	t.Run("SetGasPrice drops only the regular transactions", func(t *testing.T) {
		p, _, regularC, signC := setup(t)
		p.pool.SetGasPrice(big.NewInt(2 * params.GWei))
		pending, queued := p.pool.Content()
		// The exempt transaction of C loses its predecessor and waits in the queue.
		wantPending := []bool{true, true, false, false, false}
		wantQueued := []bool{false, false, false, false, true}
		for i, tx := range p.txs {
			if got := pendingContains(pending, tx); got != wantPending[i] {
				t.Errorf("%s: pending = %v, want %v", names[i], got, wantPending[i])
			}
			if got := pendingContains(queued, tx); got != wantQueued[i] {
				t.Errorf("%s: queued = %v, want %v", names[i], got, wantQueued[i])
			}
		}
		if p.pool.Get(regularC.Hash()) != nil || p.pool.Get(signC.Hash()) == nil {
			t.Errorf("regular of C should be dropped and block-sign of C kept")
		}
		if err := validateTxPoolInternals(p.pool); err != nil {
			t.Error(err)
		}
	})
}

// Check that raising the minimum price keeps the exempt transactions on the price
// list and drops the others from it, so the list still matches the pool.
func TestTxPoolPosvSetGasPriceKeepsPriceList(t *testing.T) {
	p := setupExemptTestPool(t)
	for _, price := range []int64{2, 3} { // the first raise drops the regular 1 gwei transaction, the second none
		p.pool.SetGasPrice(big.NewInt(price * params.GWei))
		if err := validateTxPoolInternals(p.pool); err != nil {
			t.Errorf("price raised to %d gwei: %v", price, err)
		}
		if got := p.pool.priced.items.Len() - p.pool.priced.stales; got != 4 {
			t.Errorf("price raised to %d gwei: %d transactions on the price list, want 4", price, got)
		}
	}
}

// --- Tests: ApplyTransaction ---

// A zero-gas transaction to a sponsored VRC25 token, received from a peer, is
// exempt from the gas price check only when the sender holds enough of that
// token to pay its fee: the check reads the token, not the registry.
func TestTxPoolPosvRemoteZeroGasTx(t *testing.T) {
	registry := common.HexToAddress("0x8c0faeb5c6bed2129b8674f262fd45c4e9468bee")
	token := common.HexToAddress("0x00000000000000000000000000000000000000aa")
	config := *testPosvConfig
	vc := *testPosvConfig.Viction
	vc.VRC25RegistryContract = registry
	config.Viction = &vc

	// transfer(0x01, 5) needs a token balance of at least minFee (10) + 5.
	data := append(common.Hex2Bytes(state.TransferMethodHex), make([]byte, 64)...)
	data[4+31] = 0x01
	data[4+63] = 5

	tests := []struct {
		name    string
		balance int64
		wantErr error
	}{
		{"enough token balance", 15, nil},
		{"not enough token balance", 14, ErrUnderpriced},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key, _ := crypto.GenerateKey()
			from := crypto.PubkeyToAddress(key.PublicKey)
			statedb, _ := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
			statedb.VicSetZeroGasCapacity(registry, token, big.NewInt(1e18))
			statedb.VicSetVrc25Balance(token, from, big.NewInt(tt.balance))
			statedb.SetState(token, state.StorageLocationFromSlot(1).Hash(), common.BigToHash(big.NewInt(10))) // minFee slot
			// The registry slot 1 holds a non-zero value, as on a real chain, so reading
			// the registry instead of the token would reject the transaction.
			statedb.SetState(registry, state.StorageLocationFromSlot(1).Hash(), common.BigToHash(big.NewInt(1)))

			blockchain := &testBlockChain{statedb, 84000000, new(event.Feed)}
			pool := NewTxPool(testTxPoolConfig, &config, blockchain)
			defer pool.Stop()

			tx, _ := types.SignTx(types.NewTransaction(0, token, big.NewInt(0), 100000, big.NewInt(0), data), types.NewEIP155Signer(config.ChainID), key)
			if err := pool.AddRemotesSync([]*types.Transaction{tx})[0]; err != tt.wantErr {
				t.Fatalf("AddRemote error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestApplyTransaction_BlockSignerBypassesEVM(t *testing.T) {
	// Setup a state with an account that has a nonce
	statedb, _ := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)

	key, _ := crypto.GenerateKey()
	addr := crypto.PubkeyToAddress(key.PublicKey)
	statedb.AddBalance(addr, big.NewInt(1000000000))
	statedb.SetNonce(addr, 0)

	header := &types.Header{
		Number:   big.NewInt(1000), // > epoch (900), so signing is active
		GasLimit: 84000000,
	}

	var usedGas uint64
	gp := new(GasPool).AddGas(header.GasLimit)

	tx := makeBlockSignerTx(0, 100, common.HexToHash("0xdeadbeef"), key)
	statedb.Prepare(tx.Hash(), common.Hash{}, 0)

	receipt, err := ApplyTransaction(testPosvConfig, nil, nil, gp, statedb, header, tx, &usedGas, vm.Config{})
	if err != nil {
		t.Fatalf("ApplyTransaction failed: %v", err)
	}
	if receipt == nil {
		t.Fatal("receipt should not be nil")
	}
	// BlockSigner tx should have zero gas used
	if receipt.GasUsed != 0 {
		t.Fatalf("expected gasUsed=0 for blocksigner tx, got: %d", receipt.GasUsed)
	}
	// Total usedGas should not increase
	if usedGas != 0 {
		t.Fatalf("expected total usedGas=0 after blocksigner tx, got: %d", usedGas)
	}
	// Nonce should be incremented
	if statedb.GetNonce(addr) != 1 {
		t.Fatalf("expected nonce=1 after blocksigner tx, got: %d", statedb.GetNonce(addr))
	}
	// Should have a log entry
	if len(receipt.Logs) == 0 {
		t.Fatal("expected at least one log entry in receipt")
	}
	if receipt.Logs[0].Address != blockSignerAddr {
		t.Fatalf("log address should be blocksigner contract, got: %v", receipt.Logs[0].Address)
	}
}

func TestApplyTransaction_RegularTxGoesEVM(t *testing.T) {
	// For a regular tx, ApplyTransaction should route to normal EVM path.
	// We just verify it doesn't bypass (i.e., gas is consumed).
	statedb, _ := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)

	key, _ := crypto.GenerateKey()
	addr := crypto.PubkeyToAddress(key.PublicKey)
	statedb.AddBalance(addr, big.NewInt(10000000000))
	statedb.SetNonce(addr, 0)

	header := &types.Header{
		Number:     big.NewInt(1000),
		GasLimit:   84000000,
		Difficulty: big.NewInt(1),
		Time:       1000,
	}

	var usedGas uint64
	gp := new(GasPool).AddGas(header.GasLimit)

	to := common.HexToAddress("0x1234567890abcdef1234567890abcdef12345678")
	tx := types.NewTransaction(0, to, big.NewInt(100), 21000, big.NewInt(2500), nil)
	signedTx, _ := types.SignTx(tx, types.NewEIP155Signer(big.NewInt(69)), key)
	statedb.Prepare(signedTx.Hash(), common.Hash{}, 0)

	// We need a ChainContext for the EVM path. Use a minimal mock.
	bc := &applyTxTestChain{config: testPosvConfig}
	author := common.HexToAddress("0xaaaa")

	receipt, err := ApplyTransaction(testPosvConfig, bc, &author, gp, statedb, header, signedTx, &usedGas, vm.Config{})
	if err != nil {
		t.Fatalf("ApplyTransaction for regular tx failed: %v", err)
	}
	if receipt == nil {
		t.Fatal("receipt should not be nil")
	}
	// Regular tx should consume gas (at least 21000 for transfer)
	if receipt.GasUsed != 21000 {
		t.Fatalf("expected gasUsed=21000 for transfer, got: %d", receipt.GasUsed)
	}
	if usedGas != 21000 {
		t.Fatalf("expected total usedGas=21000, got: %d", usedGas)
	}
}

func TestApplyTransaction_NonPosvConfig_RegularPath(t *testing.T) {
	// With Ethash config (Posv=nil, Viction=nil), ApplyTransaction should
	// always go through normal EVM path even for txs addressed to 0x89.
	statedb, _ := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)

	key, _ := crypto.GenerateKey()
	addr := crypto.PubkeyToAddress(key.PublicKey)
	statedb.AddBalance(addr, big.NewInt(10000000000))
	statedb.SetNonce(addr, 0)

	header := &types.Header{
		Number:     big.NewInt(1000),
		GasLimit:   10000000,
		Difficulty: big.NewInt(1),
		Time:       1000,
	}

	var usedGas uint64
	gp := new(GasPool).AddGas(header.GasLimit)

	// A tx to blocksigner address but on non-POSV chain
	data := make([]byte, 68)
	data[0], data[1], data[2], data[3] = 0xe3, 0x41, 0xea, 0xa4
	tx := types.NewTransaction(0, blockSignerAddr, big.NewInt(0), 100000, big.NewInt(1), data)
	signedTx, _ := types.SignTx(tx, types.HomesteadSigner{}, key)
	statedb.Prepare(signedTx.Hash(), common.Hash{}, 0)

	bc := &applyTxTestChain{config: params.TestChainConfig}
	author := common.HexToAddress("0xbbbb")

	// On non-POSV, Viction is nil so the bypass is skipped → goes to EVM
	receipt, err := ApplyTransaction(params.TestChainConfig, bc, &author, gp, statedb, header, signedTx, &usedGas, vm.Config{})
	if err != nil {
		t.Fatalf("ApplyTransaction on ethash should work: %v", err)
	}
	// Gas should be consumed (EVM path)
	if receipt.GasUsed == 0 {
		t.Fatal("ethash: tx to 0x89 should go through EVM and consume gas")
	}
}

func TestApplySignTransaction_NonceMismatch(t *testing.T) {
	statedb, _ := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)

	key, _ := crypto.GenerateKey()
	addr := crypto.PubkeyToAddress(key.PublicKey)
	statedb.AddBalance(addr, big.NewInt(1000000000))
	statedb.SetNonce(addr, 5)

	header := &types.Header{
		Number:   big.NewInt(1000),
		GasLimit: 84000000,
	}

	var usedGas uint64

	// Tx with nonce 3 (too low)
	tx := makeBlockSignerTx(3, 100, common.HexToHash("0xdeadbeef"), key)
	statedb.Prepare(tx.Hash(), common.Hash{}, 0)

	_, receipt, err := NewVictionProcessor(testPosvConfig, nil, nil).applyBlockSigningTransaction(tx, header, statedb, &usedGas)
	if err == nil {
		t.Fatal("expected error for nonce too low")
	}
	if receipt != nil {
		t.Fatal("receipt should be nil on error")
	}

	// Tx with nonce 10 (too high)
	tx2 := makeBlockSignerTx(10, 100, common.HexToHash("0xdeadbeef"), key)
	statedb.Prepare(tx2.Hash(), common.Hash{}, 0)

	_, receipt2, err2 := NewVictionProcessor(testPosvConfig, nil, nil).applyBlockSigningTransaction(tx2, header, statedb, &usedGas)
	if err2 == nil {
		t.Fatal("expected error for nonce too high")
	}
	if receipt2 != nil {
		t.Fatal("receipt should be nil on error")
	}

	// Correct nonce = 5
	tx3 := makeBlockSignerTx(5, 100, common.HexToHash("0xdeadbeef"), key)
	statedb.Prepare(tx3.Hash(), common.Hash{}, 0)

	_, receipt3, err3 := NewVictionProcessor(testPosvConfig, nil, nil).applyBlockSigningTransaction(tx3, header, statedb, &usedGas)
	if err3 != nil {
		t.Fatalf("expected no error for correct nonce, got: %v", err3)
	}
	if receipt3 == nil {
		t.Fatal("receipt should not be nil for correct nonce")
	}
	if statedb.GetNonce(addr) != 6 {
		t.Fatalf("nonce should be incremented to 6, got: %d", statedb.GetNonce(addr))
	}
}

func TestTxPool_Posv_InsufficientFundsRejected(t *testing.T) {
	// The upstream balance check applies to POSV pools as well: a regular tx
	// costing more than the sender's balance is rejected.
	pool, key := setupTxPoolPosv()
	defer pool.Stop()

	addr := crypto.PubkeyToAddress(key.PublicKey)
	pool.currentState.AddBalance(addr, big.NewInt(1000)) // cost = 1000 + 21000*2500

	tx := makeRegularTx(0, big.NewInt(2500), key)

	err := pool.AddRemote(tx)
	if err != ErrInsufficientFunds {
		t.Fatalf("posv: tx above sender balance should be rejected, got: %v", err)
	}
}

func TestTxPool_Posv_SpecialTxNotExemptWithoutSigner(t *testing.T) {
	// Without a configured IsSigner callback, no special-tx exemption is granted:
	// a zero-gas-price BlockSigner tx is rejected as underpriced.
	pool, key := setupTxPoolPosv()
	defer pool.Stop()

	addr := crypto.PubkeyToAddress(key.PublicKey)
	pool.currentState.AddBalance(addr, big.NewInt(1000000000))
	pool.SetGasPrice(big.NewInt(2500))

	// IsSigner deliberately left nil

	tx := makeBlockSignerTx(0, 100, common.HexToHash("0xdeadbeef"), key)

	err := pool.AddRemote(tx)
	if err != ErrUnderpriced {
		t.Fatalf("posv: block signer tx without IsSigner should be rejected (underpriced), got: %v", err)
	}
}

// --- Test helpers ---

// applyTxTestChain is a minimal ChainContext for ApplyTransaction tests.
type applyTxTestChain struct {
	config *params.ChainConfig
}

func (c *applyTxTestChain) Engine() consensus.Engine { return nil }

func (c *applyTxTestChain) GetHeader(common.Hash, uint64) *types.Header {
	return &types.Header{
		Number:   big.NewInt(999),
		GasLimit: 84000000,
	}
}
