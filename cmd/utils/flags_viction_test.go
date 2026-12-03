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

	"github.com/ethereum/go-ethereum/node"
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
