// Copyright 2017 The go-ethereum Authors
// (original work)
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

package posv

import (
	"bytes"
	"crypto/ecdsa"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	lru "github.com/hashicorp/golang-lru"
)

func TestNewSnapshot(t *testing.T) {
	config := &params.PosvConfig{
		Period: 2,
		Epoch:  900,
	}
	sigcache, _ := lru.NewARC(128)

	signers := []common.Address{
		common.HexToAddress("0x1111111111111111111111111111111111111111"),
		common.HexToAddress("0x2222222222222222222222222222222222222222"),
		common.HexToAddress("0x3333333333333333333333333333333333333333"),
	}

	snap := newSnapshot(config, sigcache, 0, common.Hash{}, signers)

	if snap.Number != 0 {
		t.Errorf("Expected number 0, got %d", snap.Number)
	}

	if len(snap.Signers) != len(signers) {
		t.Errorf("Expected %d signers, got %d", len(signers), len(snap.Signers))
	}

	for _, signer := range signers {
		if _, ok := snap.Signers[signer]; !ok {
			t.Errorf("Signer %s not found in snapshot", signer.Hex())
		}
	}

	if len(snap.Recents) != 0 {
		t.Errorf("Expected 0 recent signers, got %d", len(snap.Recents))
	}
}

func TestSnapshotStore(t *testing.T) {
	config := &params.PosvConfig{
		Period: 2,
		Epoch:  900,
	}
	sigcache, _ := lru.NewARC(128)
	db := rawdb.NewMemoryDatabase()

	signers := []common.Address{
		common.HexToAddress("0x1111111111111111111111111111111111111111"),
		common.HexToAddress("0x2222222222222222222222222222222222222222"),
	}

	hash := common.HexToHash("0xabcdef1234567890abcdef1234567890abcdef1234567890abcdef1234567890")
	snap := newSnapshot(config, sigcache, 100, hash, signers)

	// Add some recents
	snap.Recents[95] = signers[0]
	snap.Recents[98] = signers[1]

	// Store the snapshot
	if err := snap.store(db); err != nil {
		t.Fatalf("Failed to store snapshot: %v", err)
	}

	// Load the snapshot
	loaded, err := loadSnapshot(config, sigcache, db, hash)
	if err != nil {
		t.Fatalf("Failed to load snapshot: %v", err)
	}

	// Verify the loaded snapshot
	if loaded.Number != snap.Number {
		t.Errorf("Expected number %d, got %d", snap.Number, loaded.Number)
	}

	if loaded.Hash != snap.Hash {
		t.Errorf("Expected hash %s, got %s", snap.Hash.Hex(), loaded.Hash.Hex())
	}

	if len(loaded.Signers) != len(snap.Signers) {
		t.Errorf("Expected %d signers, got %d", len(snap.Signers), len(loaded.Signers))
	}

	if len(loaded.Recents) != len(snap.Recents) {
		t.Errorf("Expected %d recents, got %d", len(snap.Recents), len(loaded.Recents))
	}
}

// Check that a snapshot stored by an older version, with clique votes in it, still loads.
func TestSnapshotLoadWithVotes(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	signer, hash := common.HexToAddress("0x1111111111111111111111111111111111111111"), common.HexToHash("0x01")
	blob := `{"number":95,"hash":"0x0000000000000000000000000000000000000000000000000000000000000001",
		"signers":{"0x1111111111111111111111111111111111111111":{}},"signersNext":{"0x1111111111111111111111111111111111111111":{}},
		"recents":{"95":"0x1111111111111111111111111111111111111111"},
		"votes":[{"signer":"0x1111111111111111111111111111111111111111","block":95,"address":"0x4444444444444444444444444444444444444444","authorize":true}],
		"tally":{"0x4444444444444444444444444444444444444444":{"authorize":true,"votes":1}}}`
	if err := db.Put(append([]byte("posv-"), hash[:]...), []byte(blob)); err != nil {
		t.Fatal(err)
	}
	snap, err := loadSnapshot(&params.PosvConfig{Period: 2, Epoch: 900}, nil, db, hash)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := []common.Address{signer}
	if snap.Number != 95 || snap.Hash != hash || snap.Recents[95] != signer ||
		!common.AreSimilarSlices(snap.signers(), want) || !common.AreSimilarSlices(snap.signersNext(), want) {
		t.Errorf("loaded snapshot = %+v", snap)
	}
}

func TestSnapshotCopy(t *testing.T) {
	config := &params.PosvConfig{
		Period: 2,
		Epoch:  900,
	}
	sigcache, _ := lru.NewARC(128)

	signers := []common.Address{
		common.HexToAddress("0x1111111111111111111111111111111111111111"),
		common.HexToAddress("0x2222222222222222222222222222222222222222"),
	}

	snap := newSnapshot(config, sigcache, 100, common.Hash{}, signers)
	snap.Recents[95] = signers[0]
	snap.Recents[98] = signers[1]

	// Create a copy
	copy := snap.copy()

	// Verify the copy
	if copy.Number != snap.Number {
		t.Errorf("Expected number %d, got %d", snap.Number, copy.Number)
	}

	if len(copy.Signers) != len(snap.Signers) {
		t.Errorf("Expected %d signers, got %d", len(snap.Signers), len(copy.Signers))
	}

	if len(copy.Recents) != len(snap.Recents) {
		t.Errorf("Expected %d recents, got %d", len(snap.Recents), len(copy.Recents))
	}

	// Modify the copy and ensure the original is unchanged
	copy.Recents[100] = signers[0]
	if len(snap.Recents) == len(copy.Recents) {
		t.Error("Modifying copy affected the original snapshot")
	}
}

func TestGetSigners(t *testing.T) {
	config := &params.PosvConfig{
		Period: 2,
		Epoch:  900,
	}
	sigcache, _ := lru.NewARC(128)

	signers := []common.Address{
		common.HexToAddress("0x3333333333333333333333333333333333333333"),
		common.HexToAddress("0x1111111111111111111111111111111111111111"),
		common.HexToAddress("0x2222222222222222222222222222222222222222"),
	}

	snap := newSnapshot(config, sigcache, 0, common.Hash{}, signers)

	result := snap.signers()

	// Should return sorted addresses
	if len(result) != len(signers) {
		t.Errorf("Expected %d signers, got %d", len(signers), len(result))
	}

	// Verify sorted order
	for i := 0; i < len(result)-1; i++ {
		if bytes.Compare(result[i][:], result[i+1][:]) >= 0 {
			t.Error("Signers not properly sorted")
		}
	}
}

func TestInturn(t *testing.T) {
	config := &params.PosvConfig{
		Period: 2,
		Epoch:  900,
	}
	sigcache, _ := lru.NewARC(128)

	signers := []common.Address{
		common.HexToAddress("0x1111111111111111111111111111111111111111"),
		common.HexToAddress("0x2222222222222222222222222222222222222222"),
		common.HexToAddress("0x3333333333333333333333333333333333333333"),
	}

	snap := newSnapshot(config, sigcache, 0, common.Hash{}, signers)

	// Get sorted signers
	sortedSigners := snap.signers()

	// Test inturn for different block numbers
	for i := uint64(0); i < 10; i++ {
		expectedSigner := sortedSigners[i%uint64(len(sortedSigners))]
		if !snap.inturn(i, expectedSigner) {
			t.Errorf("Block %d: Expected signer %s to be inturn", i, expectedSigner.Hex())
		}

		// Test that other signers are not inturn
		for _, signer := range sortedSigners {
			if signer != expectedSigner && snap.inturn(i, signer) {
				t.Errorf("Block %d: Signer %s should not be inturn", i, signer.Hex())
			}
		}
	}
}

func TestSnapshotApply(t *testing.T) {
	config := &params.PosvConfig{
		Period: 2,
		Epoch:  900,
	}
	sigcache, _ := lru.NewARC(128)

	// Create test signers
	key1, _ := crypto.GenerateKey()
	key2, _ := crypto.GenerateKey()

	signer1 := crypto.PubkeyToAddress(key1.PublicKey)
	signer2 := crypto.PubkeyToAddress(key2.PublicKey)

	// Create initial snapshot
	snap := newSnapshot(config, sigcache, 0, common.Hash{}, []common.Address{signer1, signer2})

	// Create a chain of headers
	var headers []*types.Header
	parentHash := common.Hash{}

	for i := uint64(1); i <= 5; i++ {
		key := key1
		if i%2 == 0 {
			key = key2
		}

		header := makeSnapshotTestHeader(i, parentHash, common.Address{}, nonceDropVote)
		if err := signHeader(header, key); err != nil {
			t.Fatalf("Failed to sign header: %v", err)
		}

		headers = append(headers, header)
		parentHash = header.Hash()
	}

	// Apply headers
	newSnap, err := snap.apply(headers)
	if err != nil {
		t.Fatalf("Failed to apply headers: %v", err)
	}

	// Verify the new snapshot
	if newSnap.Number != snap.Number+uint64(len(headers)) {
		t.Errorf("Expected number %d, got %d", snap.Number+uint64(len(headers)), newSnap.Number)
	}

	if newSnap.Hash != headers[len(headers)-1].Hash() {
		t.Error("Snapshot hash doesn't match last header hash")
	}

	// Verify recents are tracked
	if len(newSnap.Recents) == 0 {
		t.Error("Expected recent signers to be tracked")
	}
}

func TestSnapshotApplyCheckpoint(t *testing.T) {
	config := &params.PosvConfig{
		Period: 2,
		Epoch:  10, // Small epoch for testing
	}
	sigcache, _ := lru.NewARC(128)

	// Create test signers
	key1, _ := crypto.GenerateKey()
	signer1 := crypto.PubkeyToAddress(key1.PublicKey)

	// Create initial snapshot
	snap := newSnapshot(config, sigcache, 5, common.Hash{}, []common.Address{signer1})
	next := common.HexToAddress("0x4444444444444444444444444444444444444444")
	snap.SignersNext = map[common.Address]struct{}{next: {}}

	// Create headers up to checkpoint
	var headers []*types.Header
	parentHash := common.Hash{}

	for i := uint64(6); i <= 10; i++ {
		header := makeSnapshotTestHeader(i, parentHash, common.Address{}, nonceDropVote)
		if err := signHeader(header, key1); err != nil {
			t.Fatalf("Failed to sign header: %v", err)
		}

		headers = append(headers, header)
		parentHash = header.Hash()
	}

	// Apply headers
	newSnap, err := snap.apply(headers)
	if err != nil {
		t.Fatalf("Failed to apply headers: %v", err)
	}

	// At checkpoint, the signers become the ones elected at the gap block
	if want := []common.Address{next}; !common.AreSimilarSlices(newSnap.signers(), want) {
		t.Errorf("signers = %v, want %v", newSnap.signers(), want)
	}
}

// Check that headers carrying clique votes (coinbase = the account voted on, nonce = drop or authorize)
// do not change the signers, and that a nonce other than the two vote values is still rejected.
func TestSnapshotApplyIgnoresHeaderVotes(t *testing.T) {
	config := &params.PosvConfig{Period: 2, Epoch: 900}
	sigcache, _ := lru.NewARC(128)
	keyA, _ := crypto.GenerateKey()
	keyB, _ := crypto.GenerateKey()
	keyC, _ := crypto.GenerateKey()
	a, b, c := crypto.PubkeyToAddress(keyA.PublicKey), crypto.PubkeyToAddress(keyB.PublicKey), crypto.PubkeyToAddress(keyC.PublicKey)
	d := common.HexToAddress("0x4444444444444444444444444444444444444444")
	snap := newSnapshot(config, sigcache, 0, common.Hash{}, []common.Address{a, b, c})

	var headers []*types.Header
	parentHash := common.Hash{}
	for i, vote := range []struct {
		key     *ecdsa.PrivateKey
		address common.Address
		nonce   []byte
	}{
		{keyA, c, nonceDropVote}, {keyB, c, nonceDropVote}, // drop C
		{keyA, d, nonceAuthVote}, {keyB, d, nonceAuthVote}, // add D
	} {
		header := makeSnapshotTestHeader(uint64(i+1), parentHash, vote.address, vote.nonce)
		if err := signHeader(header, vote.key); err != nil {
			t.Fatal(err)
		}
		headers = append(headers, header)
		parentHash = header.Hash()
	}
	got, err := snap.apply(headers)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	want := []common.Address{a, b, c}
	if !common.AreSimilarSlices(got.signers(), want) {
		t.Errorf("signers = %v, want %v", got.signers(), want)
	}
	if !common.AreSimilarSlices(got.signersNext(), want) {
		t.Errorf("signersNext = %v, want %v", got.signersNext(), want)
	}

	bad := makeSnapshotTestHeader(1, common.Hash{}, common.Address{}, []byte{1, 0, 0, 0, 0, 0, 0, 0})
	if err := signHeader(bad, keyA); err != nil {
		t.Fatal(err)
	}
	if _, err := snap.apply([]*types.Header{bad}); !errors.Is(err, errInvalidVote) {
		t.Errorf("apply with nonce 0x01..0 = %v, want %v", err, errInvalidVote)
	}
}

func TestSnapshotApplyInvalidChain(t *testing.T) {
	config := &params.PosvConfig{
		Period: 2,
		Epoch:  900,
	}
	sigcache, _ := lru.NewARC(128)

	key1, _ := crypto.GenerateKey()
	signer1 := crypto.PubkeyToAddress(key1.PublicKey)

	snap := newSnapshot(config, sigcache, 10, common.Hash{}, []common.Address{signer1})

	// Test 1: Non-contiguous headers
	headers := []*types.Header{
		makeSnapshotTestHeader(11, common.Hash{}, common.Address{}, nonceDropVote),
		makeSnapshotTestHeader(13, common.Hash{}, common.Address{}, nonceDropVote), // Skip block 12
	}

	_, err := snap.apply(headers)
	if err != errInvalidVotingChain {
		t.Errorf("Expected errInvalidVotingChain for non-contiguous headers, got: %v", err)
	}

	// Test 2: Headers starting from wrong number
	headers = []*types.Header{
		makeSnapshotTestHeader(15, common.Hash{}, common.Address{}, nonceDropVote),
	}

	_, err = snap.apply(headers)
	if err != errInvalidVotingChain {
		t.Errorf("Expected errInvalidVotingChain for wrong starting number, got: %v", err)
	}
}

func makeSnapshotTestHeader(number uint64, parentHash common.Hash, coinbase common.Address, nonce []byte) *types.Header {
	header := &types.Header{
		ParentHash: parentHash,
		Number:     big.NewInt(int64(number)),
		Time:       number * 15,
		GasLimit:   8000000,
		GasUsed:    0,
		Coinbase:   coinbase,
		Difficulty: big.NewInt(1),
		Extra:      make([]byte, ExtraVanity+ExtraSeal),
		MixDigest:  common.Hash{},
		UncleHash:  types.CalcUncleHash(nil),
	}
	copy(header.Nonce[:], nonce)
	return header
}

func signHeader(header *types.Header, key *ecdsa.PrivateKey) error {
	sig, err := crypto.Sign(SealHash(header).Bytes(), key)
	if err != nil {
		return err
	}
	copy(header.Extra[len(header.Extra)-ExtraSeal:], sig)
	return nil
}
