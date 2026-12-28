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

package gasprice

import (
	"context"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
)

// victionTestBackend serves blocks with a zero coinbase, like PoSV headers.
type victionTestBackend struct {
	config *params.ChainConfig
	blocks []*types.Block // blocks[i] has number i
}

func (b *victionTestBackend) HeaderByNumber(ctx context.Context, number rpc.BlockNumber) (*types.Header, error) {
	block, err := b.BlockByNumber(ctx, number)
	return block.Header(), err
}

func (b *victionTestBackend) BlockByNumber(ctx context.Context, number rpc.BlockNumber) (*types.Block, error) {
	if number == rpc.LatestBlockNumber {
		return b.blocks[len(b.blocks)-1], nil
	}
	return b.blocks[number], nil
}

func (b *victionTestBackend) ChainConfig() *params.ChainConfig { return b.config }

// makeVictionTestBackend builds 4 blocks, each holding one tx of the given gas
// price from a non-coinbase sender.
func makeVictionTestBackend(t *testing.T, viction bool, gasPrice *big.Int) *victionTestBackend {
	config := *params.TestChainConfig
	if viction {
		config.Viction = &params.VictionConfig{}
	}
	key, _ := crypto.GenerateKey()
	signer := types.NewEIP155Signer(config.ChainID)
	blocks := []*types.Block{types.NewBlockWithHeader(&types.Header{Number: big.NewInt(0)})}
	for i := uint64(1); i < 4; i++ {
		tx, err := types.SignTx(types.NewTransaction(i, common.Address{}, nil, 21000, gasPrice, nil), signer, key)
		if err != nil {
			t.Fatalf("failed to sign tx: %v", err)
		}
		header := &types.Header{Number: new(big.Int).SetUint64(i)}
		blocks = append(blocks, types.NewBlockWithHeader(header).WithBody([]*types.Transaction{tx}, nil))
	}
	return &victionTestBackend{config: &config, blocks: blocks}
}

func TestSuggestPriceViction(t *testing.T) {
	tests := []struct {
		name         string
		viction      bool
		gasPrice     int64
		defaultPrice *big.Int
		want         int64
	}{
		{"VictionZeroPrice", true, 0, big.NewInt(0), params.VictionMinGasPrice},
		{"VictionNilDefault", true, 0, nil, params.VictionMinGasPrice},
		{"VictionDefaultAboveMin", true, 0, big.NewInt(500000000), 500000000},
		{"VictionDefaultBelowMin", true, 0, big.NewInt(100000000), params.VictionMinGasPrice},
		{"VictionPriceAboveMin", true, params.GWei, big.NewInt(params.VictionMinGasPrice), params.GWei},
		{"NonVictionZeroPrice", false, 0, big.NewInt(0), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend := makeVictionTestBackend(t, tt.viction, big.NewInt(tt.gasPrice))
			oracle := NewOracle(backend, Config{Blocks: 3, Percentile: 60, Default: tt.defaultPrice})
			got, err := oracle.SuggestPrice(context.Background())
			if err != nil {
				t.Fatalf("failed to suggest price: %v", err)
			}
			if got.Cmp(big.NewInt(tt.want)) != 0 {
				t.Fatalf("gas price mismatch: want %v, got %v", tt.want, got)
			}
		})
	}
}

func TestSuggestPriceVictionReturnsCopy(t *testing.T) {
	backend := makeVictionTestBackend(t, true, new(big.Int))
	defaultPrice := big.NewInt(500000000)
	oracle := NewOracle(backend, Config{Blocks: 3, Percentile: 60, Default: defaultPrice})
	got, err := oracle.SuggestPrice(context.Background())
	if err != nil {
		t.Fatalf("failed to suggest price: %v", err)
	}
	got.SetInt64(1)
	if oracle.minPrice.Cmp(big.NewInt(500000000)) != 0 {
		t.Fatalf("minimum price was mutated to %v", oracle.minPrice)
	}
	if defaultPrice.Cmp(big.NewInt(500000000)) != 0 {
		t.Fatalf("default price was mutated to %v", defaultPrice)
	}
}
