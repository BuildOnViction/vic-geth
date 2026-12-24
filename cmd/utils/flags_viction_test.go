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

package utils

import (
	"flag"
	"math/big"
	"testing"
	"time"

	cli "gopkg.in/urfave/cli.v1"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/consensus/posv"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/eth"
	"github.com/ethereum/go-ethereum/node"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/ethereum/go-ethereum/trie"
)

func Test_HTTPTimeoutFlag(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		wantTimeout time.Duration
	}{
		{"defaultFlag", nil, 120 * time.Second},
		{"explicitValue", []string{"--http.timeout", "300"}, 300 * time.Second},
		{"zeroValueKeepsDefaults", []string{"--http.timeout", "0"}, 30 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := flag.NewFlagSet("test", flag.ContinueOnError)
			HTTPTimeoutFlag.Apply(fs)
			if tt.args != nil {
				if err := fs.Parse(tt.args); err != nil {
					t.Fatal(err)
				}
			}
			cfg := node.DefaultConfig

			SetNodeConfig(cli.NewContext(nil, fs, nil), &cfg)

			if cfg.HTTPTimeouts.ReadTimeout != tt.wantTimeout {
				t.Errorf("ReadTimeout = %v, want %v", cfg.HTTPTimeouts.ReadTimeout, tt.wantTimeout)
			}
			if cfg.HTTPTimeouts.WriteTimeout != tt.wantTimeout {
				t.Errorf("WriteTimeout = %v, want %v", cfg.HTTPTimeouts.WriteTimeout, tt.wantTimeout)
			}
			if cfg.HTTPTimeouts.IdleTimeout != rpc.DefaultHTTPTimeouts.IdleTimeout {
				t.Errorf("IdleTimeout = %v, want default %v", cfg.HTTPTimeouts.IdleTimeout, rpc.DefaultHTTPTimeouts.IdleTimeout)
			}
		})
	}
}

// Two checkpoints with native trading active need the engine, its backend and the exchange engines.
func TestMakeChainImportsPosvBlocks(t *testing.T) {
	key, _ := crypto.GenerateKey()
	validator := crypto.PubkeyToAddress(key.PublicKey)
	validatorContract := common.HexToAddress("0x88")
	candidates := state.StorageLocationFromSlot(3)
	info := state.StorageLocationOfMappingElement(state.StorageLocationFromSlot(1), validator.Hash().Bytes())

	config := *params.AllPosvProtocolChanges
	config.SaigonBlock, config.AtlasBlock, config.AtlasRefreshBlock = nil, nil, nil // Atlas ends native trading
	config.PrometheusBlock, config.BerlinBlock, config.LondonBlock = nil, nil, nil
	config.Posv = &params.PosvConfig{Period: 2, Epoch: 6, Gap: 2}
	config.Viction = &params.VictionConfig{
		ValidatorContract: validatorContract, ValidatorMaxCount: 1, ValidatorBlockSignContract: common.HexToAddress("0x89"),
		RandomizerContract: common.HexToAddress("0x90"), TradingStateContract: common.HexToAddress("0x92"),
		ValidatorSignInterval: 1, RewardPerEpoch: (*math.Decimal256)(common.Big1),
	}
	genesis := &core.Genesis{
		Config:     &config,
		ExtraData:  append(append(make([]byte, posv.ExtraVanity), validator[:]...), make([]byte, posv.ExtraSeal)...),
		GasLimit:   params.GenesisGasLimit,
		Difficulty: common.Big1,
		Timestamp:  uint64(time.Now().Unix()) - 1000,
		Alloc: core.GenesisAlloc{validatorContract: {Balance: new(big.Int), Nonce: 1, Storage: map[common.Hash]common.Hash{
			candidates.Hash(): common.BigToHash(common.Big1),
			state.StorageLocationOfDynamicArrayElement(candidates, 0, 160).Hash(): validator.Hash(),
			info.Hash(): validator.Hash(), // owner
			state.StorageLocationOfStructElement(info, common.Big1).Hash(): common.BigToHash(common.Big1),
		}}},
	}

	stack, err := node.New(&node.Config{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer stack.Close()
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	GCModeFlag.Apply(fs)
	ctx := cli.NewContext(nil, fs, nil)
	db := MakeChainDatabase(ctx, stack, false)
	genesis.MustCommit(db)
	db.Close()

	chain, _ := MakeChain(ctx, stack)
	if err := eth.SetupPosvChain(chain, stack); err != nil {
		t.Fatal(err)
	}
	engine := chain.Engine().(*posv.Posv)
	engine.Authorize(validator, nil)
	for number := uint64(1); number <= 2*config.Posv.Epoch; number++ {
		parent := chain.CurrentBlock()
		header := &types.Header{ParentHash: parent.Hash(), Number: new(big.Int).SetUint64(number), GasLimit: parent.GasLimit()}
		if err := engine.Prepare(chain, header); err != nil {
			t.Fatalf("prepare #%d: %v", number, err)
		}
		header.Time = parent.Time() + config.Posv.Period
		header.Root = parent.Root() // no transactions and no signed blocks to reward
		header = types.NewBlock(header, nil, nil, nil, trie.NewStackTrie(nil)).Header()
		seal, err := crypto.Sign(posv.SealHash(header).Bytes(), key)
		if err != nil {
			t.Fatal(err)
		}
		copy(header.Extra[len(header.Extra)-posv.ExtraSeal:], seal)
		if _, err := chain.InsertChain(types.Blocks{types.NewBlockWithHeader(header)}); err != nil {
			t.Fatalf("import #%d: %v", number, err)
		}
	}
	chain.Stop()
}
