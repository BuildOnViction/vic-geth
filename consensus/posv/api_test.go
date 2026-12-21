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
	"encoding/json"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rpc"
)

// Tests that an RLP argument which is not valid hex is rejected with an
// error instead of panicking while the argument is decoded.
func TestBlockNumberOrHashOrRLPInvalidHex(t *testing.T) {
	inputs := []string{
		`"zz"`,                                // missing 0x prefix
		`"0xzz"`,                              // invalid hex digits
		`"0x` + strings.Repeat("a", 81) + `"`, // odd length, too long for a block number
	}
	for _, input := range inputs {
		var arg blockNumberOrHashOrRLP
		if err := json.Unmarshal([]byte(input), &arg); err == nil {
			t.Errorf("input %s: expected error, got nil", input)
		}
	}
}

// Tests that a valid hex RLP argument is still decoded into RLP bytes.
func TestBlockNumberOrHashOrRLPValidHex(t *testing.T) {
	want := bytes.Repeat([]byte{0xab}, 40) // too long for a block number or a hash
	input, _ := json.Marshal("0x" + common.Bytes2Hex(want))

	var arg blockNumberOrHashOrRLP
	if err := json.Unmarshal(input, &arg); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(arg.RLP, want) {
		t.Errorf("RLP mismatch: have %x, want %x", arg.RLP, want)
	}
}

// Tests that posv_getSigner called over RPC with invalid hex returns an error
// to the caller; argument decoding runs outside the RPC server's panic
// recovery, so a panic there would crash the node.
func TestGetSignerRPCInvalidHex(t *testing.T) {
	server := rpc.NewServer()
	defer server.Stop()
	if err := server.RegisterName("posv", &API{}); err != nil {
		t.Fatalf("failed to register API: %v", err)
	}
	client := rpc.DialInProc(server)
	defer client.Close()

	var signer common.Address
	if err := client.Call(&signer, "posv_getSigner", "0xzz"); err == nil {
		t.Fatal("expected error, got nil")
	}
}

// Start an RPC client for the posv API of a test chain whose head, block 9, is sealed by
// signers[2] and whose block 1 is sealed by signers[0].
func newGetSignerTestClient(t *testing.T) (*rpc.Client, []*ecdsa.PrivateKey) {
	t.Helper()
	signers := make([]*ecdsa.PrivateKey, 3)
	for i := range signers {
		key, err := crypto.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		signers[i] = key
	}
	chain := makeCheckpointTestChain(t, signers)
	server := rpc.NewServer()
	t.Cleanup(server.Stop)
	api := &API{chain: chain, posv: New(chain.config.Posv, rawdb.NewMemoryDatabase())}
	if err := server.RegisterName("posv", api); err != nil {
		t.Fatalf("failed to register API: %v", err)
	}
	client := rpc.DialInProc(server)
	t.Cleanup(client.Close)
	return client, signers
}

// Tests that posv_getSigner with a block tag, or with no block at all, returns the creator
// of the head block.
func TestGetSignerRPCHeadBlock(t *testing.T) {
	client, signers := newGetSignerTestClient(t)
	want := crypto.PubkeyToAddress(signers[2].PublicKey)

	calls := map[string][]interface{}{
		"latest":    {"latest"},
		"pending":   {"pending"},
		"no params": {},
		"null":      {nil},
	}
	for name, args := range calls {
		var signer common.Address
		if err := client.Call(&signer, "posv_getSigner", args...); err != nil {
			t.Errorf("%s: unexpected error: %v", name, err)
			continue
		}
		if signer != want {
			t.Errorf("%s: signer mismatch: have %x, want %x", name, signer, want)
		}
	}
}

// Tests that posv_getSigner with a block number still returns the creator of that block.
func TestGetSignerRPCBlockNumber(t *testing.T) {
	client, signers := newGetSignerTestClient(t)
	want := crypto.PubkeyToAddress(signers[0].PublicKey)

	var signer common.Address
	if err := client.Call(&signer, "posv_getSigner", "0x1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if signer != want {
		t.Errorf("signer mismatch: have %x, want %x", signer, want)
	}
}
