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
	"testing"
	"time"

	cli "gopkg.in/urfave/cli.v1"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/eth/downloader"
	"github.com/ethereum/go-ethereum/eth/ethconfig"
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

func Test_VictionSyncModeAndSnapshot(t *testing.T) {
	tests := []struct {
		name         string
		args         []string
		stored       *core.Genesis // genesis committed to the datadir, or set in the config without one
		datadir      bool          // node with a datadir instead of an in-memory node
		wantSyncMode downloader.SyncMode
		wantSnapshot bool
	}{
		{"victestDefault", []string{"--victest"}, nil, false, downloader.FullSync, false},
		{"victestSnapRequested", []string{"--victest", "--syncmode", "snap"}, nil, false, downloader.FullSync, false},
		{"victestSnapshotFlag", []string{"--victest", "--snapshot"}, nil, false, downloader.FullSync, true},
		{"victionDefault", []string{"--viction"}, nil, false, downloader.FullSync, false},
		{"victestSnapshotOff", []string{"--victest", "--snapshot=false"}, nil, false, downloader.FullSync, false},
		{"ethereumFullUnchanged", []string{"--syncmode", "full"}, nil, false, downloader.FullSync, true},
		{"ethereumSnapshotOff", []string{"--syncmode", "full", "--snapshot=false"}, nil, false, downloader.FullSync, false},
		{"ethereumSnapUnchanged", []string{"--syncmode", "snap"}, nil, false, downloader.SnapSync, true},
		{"configVictestGenesis", nil, core.DefaultVictestGenesisBlock(), false, downloader.FullSync, false},
		{"storedVictestNoFlag", []string{"--networkid", "89"}, core.DefaultVictestGenesisBlock(), true, downloader.FullSync, false},
		{"storedVictestSnapRequested", []string{"--networkid", "89", "--syncmode", "snap"}, core.DefaultVictestGenesisBlock(), true, downloader.FullSync, false},
		{"storedVictestSnapshotFlag", []string{"--networkid", "89", "--snapshot"}, core.DefaultVictestGenesisBlock(), true, downloader.FullSync, true},
		{"storedEthereumUnchanged", nil, &core.Genesis{Config: params.AllEthashProtocolChanges}, true, downloader.SnapSync, true},
		{"emptyDatadirUnchanged", nil, nil, true, downloader.SnapSync, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := flag.NewFlagSet("test", flag.ContinueOnError)
			for _, f := range []cli.Flag{VictionFlag, VictestFlag, SyncModeFlag, SnapshotFlag, GCModeFlag, NetworkIdFlag} {
				f.Apply(fs)
			}
			if err := fs.Parse(tt.args); err != nil {
				t.Fatal(err)
			}
			nodeCfg := &node.Config{}
			if tt.datadir {
				nodeCfg.DataDir = t.TempDir()
			}
			stack, err := node.New(nodeCfg)
			if err != nil {
				t.Fatal(err)
			}
			defer stack.Close()
			if tt.stored != nil && tt.datadir {
				db, err := stack.OpenDatabaseWithFreezer("chaindata", 0, 0, "", "", false)
				if err != nil {
					t.Fatal(err)
				}
				tt.stored.MustCommit(db)
				// As after blocks were frozen to an ancient directory set elsewhere.
				rawdb.WriteHeadHeaderHash(db, common.Hash{1})
				db.Close()
			}
			cfg := ethconfig.Defaults
			if !tt.datadir {
				cfg.Genesis = tt.stored
			}

			ctx := cli.NewContext(nil, fs, nil)
			SetEthConfig(ctx, stack, &cfg)

			if cfg.SyncMode != tt.wantSyncMode {
				t.Errorf("SyncMode = %v, want %v", cfg.SyncMode, tt.wantSyncMode)
			}
			if gotFlag := ctx.GlobalBool(SnapshotFlag.Name); gotFlag != tt.wantSnapshot {
				t.Errorf("--snapshot = %v, want %v", gotFlag, tt.wantSnapshot)
			}
			if gotSnapshot := cfg.SnapshotCache > 0; gotSnapshot != tt.wantSnapshot {
				t.Errorf("snapshot enabled = %v, want %v", gotSnapshot, tt.wantSnapshot)
			}
			// The node opens the same database next, so it must not stay locked.
			db, err := stack.OpenDatabase("chaindata", 0, 0, "", false)
			if err != nil {
				t.Fatalf("database still in use: %v", err)
			}
			db.Close()
		})
	}
}
