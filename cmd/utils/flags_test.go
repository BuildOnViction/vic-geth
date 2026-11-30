// Copyright 2019 The go-ethereum Authors
// This file is part of go-ethereum.
//
// go-ethereum is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// go-ethereum is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with go-ethereum. If not, see <http://www.gnu.org/licenses/>.

// Package utils contains internal helper functions for go-ethereum commands.
package utils

import (
	"flag"
	"reflect"
	"testing"
	"time"

	cli "gopkg.in/urfave/cli.v1"

	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/eth/downloader"
	"github.com/ethereum/go-ethereum/eth/ethconfig"
	"github.com/ethereum/go-ethereum/node"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
)

func Test_SplitTagsFlag(t *testing.T) {
	tests := []struct {
		name string
		args string
		want map[string]string
	}{
		{
			"2 tags case",
			"host=localhost,bzzkey=123",
			map[string]string{
				"host":   "localhost",
				"bzzkey": "123",
			},
		},
		{
			"1 tag case",
			"host=localhost123",
			map[string]string{
				"host": "localhost123",
			},
		},
		{
			"empty case",
			"",
			map[string]string{},
		},
		{
			"garbage",
			"smth=smthelse=123",
			map[string]string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SplitTagsFlag(tt.args); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("splitTagsFlag() = %v, want %v", got, tt.want)
			}
		})
	}
}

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
		stored       *core.Genesis // genesis committed to the datadir before SetEthConfig
		datadir      bool          // node with a datadir instead of an in-memory node
		wantSyncMode downloader.SyncMode
		wantSnapshot bool
	}{
		{"victestDefault", []string{"--victest"}, nil, false, downloader.FullSync, false},
		{"victestSnapRequested", []string{"--victest", "--syncmode", "snap"}, nil, false, downloader.FullSync, false},
		{"victestSnapshotFlag", []string{"--victest", "--snapshot"}, nil, false, downloader.FullSync, true},
		{"victionDefault", []string{"--viction"}, nil, false, downloader.FullSync, false},
		{"ethereumSnapUnchanged", []string{"--syncmode", "snap"}, nil, false, downloader.SnapSync, true},
		{"storedVictestNoFlag", []string{"--networkid", "89"}, core.DefaultVictestGenesisBlock(), true, downloader.FullSync, false},
		{"storedVictestSnapRequested", []string{"--networkid", "89", "--syncmode", "snap"}, core.DefaultVictestGenesisBlock(), true, downloader.FullSync, false},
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
			if tt.stored != nil {
				db, err := stack.OpenDatabaseWithFreezer("chaindata", 0, 0, "", "", false)
				if err != nil {
					t.Fatal(err)
				}
				tt.stored.MustCommit(db)
				db.Close()
			}
			cfg := ethconfig.Defaults

			SetEthConfig(cli.NewContext(nil, fs, nil), stack, &cfg)

			if cfg.SyncMode != tt.wantSyncMode {
				t.Errorf("SyncMode = %v, want %v", cfg.SyncMode, tt.wantSyncMode)
			}
			if gotSnapshot := cfg.SnapshotCache > 0; gotSnapshot != tt.wantSnapshot {
				t.Errorf("snapshot enabled = %v, want %v", gotSnapshot, tt.wantSnapshot)
			}
		})
	}
}
