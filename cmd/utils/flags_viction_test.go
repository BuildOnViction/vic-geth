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

	"github.com/ethereum/go-ethereum/eth"
	"github.com/ethereum/go-ethereum/node"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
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

func TestSetVictionMinerGasPrice(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		cfgPrice *big.Int // config file value, nil keeps the upstream default
		want     *big.Int
	}{
		{"Viction", []string{"--viction"}, nil, big.NewInt(params.VictionMinGasPrice)},
		{"Victest", []string{"--victest"}, nil, big.NewInt(params.VictionMinGasPrice)},
		{"Vicdev", []string{"--" + VicdevFlag.Name}, nil, big.NewInt(params.VictionMinGasPrice)},
		{"MinerGasPriceFlag", []string{"--viction", "--miner.gasprice", "2000000000"}, nil, big.NewInt(2000000000)},
		{"LegacyGasPriceFlag", []string{"--victest", "--gasprice", "100000000"}, nil, big.NewInt(100000000)},
		{"MinerGasPriceFlagAtDefault", []string{"--viction", "--miner.gasprice", "1000000000"}, nil, big.NewInt(params.GWei)},
		{"ConfigFile", []string{"--viction"}, big.NewInt(3000000000), big.NewInt(3000000000)},
		{"NoVictionFlag", nil, nil, big.NewInt(params.GWei)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Parsing a gas price flag writes into eth.DefaultConfig through the flag's shared value.
			saved := new(big.Int).Set(eth.DefaultConfig.Miner.GasPrice)
			t.Cleanup(func() { eth.DefaultConfig.Miner.GasPrice.Set(saved) })
			fs := flag.NewFlagSet("test", flag.ContinueOnError)
			for _, f := range []cli.Flag{VictionFlag, VictestFlag, VicdevFlag, MinerGasPriceFlag, LegacyMinerGasPriceFlag, GCModeFlag} {
				f.Apply(fs)
			}
			if err := fs.Parse(tt.args); err != nil {
				t.Fatal(err)
			}
			stack, err := node.New(&node.Config{DataDir: t.TempDir()})
			if err != nil {
				t.Fatalf("failed to create node: %v", err)
			}
			defer stack.Close()
			cfg := eth.DefaultConfig
			if tt.cfgPrice != nil {
				cfg.Miner.GasPrice = tt.cfgPrice
			}
			SetEthConfig(cli.NewContext(nil, fs, nil), stack, &cfg)
			if cfg.Miner.GasPrice.Cmp(tt.want) != 0 {
				t.Errorf("GasPrice = %v, want %v", cfg.Miner.GasPrice, tt.want)
			}
		})
	}
}
