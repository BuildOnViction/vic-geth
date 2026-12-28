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

package vm

import (
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/params"
)

// Check that STATICCALL rejects a state write at every block, on Viction too.
func TestStaticCallWriteProtectionViction(t *testing.T) {
	trading := params.VictionChainConfig.TIPNativeTradingBlock.Int64()
	tip2021 := params.VictionChainConfig.TIP2021Block.Int64()
	writer := common.HexToAddress("0xa001")
	tests := []struct {
		name    string
		config  *params.ChainConfig
		number  int64
		wantErr error
	}{
		{"viction before TIPNativeTrading", params.VictionChainConfig, trading - 1, ErrWriteProtection},
		{"viction at TIPNativeTrading", params.VictionChainConfig, trading, ErrWriteProtection},
		{"viction before TIP2021", params.VictionChainConfig, tip2021 - 1, ErrWriteProtection},
		{"viction at TIP2021", params.VictionChainConfig, tip2021, ErrWriteProtection},
		{"vicdev", params.VicdevChainConfig, 1000000, ErrWriteProtection},
		{"victest", params.VictestChainConfig, params.VictestChainConfig.ByzantiumBlock.Int64(), ErrWriteProtection},
		{"ethereum", params.MainnetChainConfig, params.MainnetChainConfig.ByzantiumBlock.Int64(), ErrWriteProtection},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			statedb, err := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
			if err != nil {
				t.Fatal(err)
			}
			statedb.SetCode(writer, []byte{byte(PUSH1), 1, byte(PUSH1), 0, byte(SSTORE), byte(STOP)})
			evm := NewEVM(BlockContext{BlockNumber: big.NewInt(tt.number)}, TxContext{}, statedb, tt.config, Config{})

			if _, _, err := evm.StaticCall(AccountRef(common.Address{}), writer, nil, 100000); !errors.Is(err, tt.wantErr) {
				t.Errorf("err = %v, want %v", err, tt.wantErr)
			}
			written := statedb.GetState(writer, common.Hash{}) != common.Hash{}
			if written != (tt.wantErr == nil) {
				t.Errorf("state written = %v, want %v", written, tt.wantErr == nil)
			}
		})
	}
}
