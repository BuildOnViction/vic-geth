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
	"math/big"

	cli "gopkg.in/urfave/cli.v1"

	"github.com/ethereum/go-ethereum/eth"
	"github.com/ethereum/go-ethereum/miner"
	"github.com/ethereum/go-ethereum/params"
)

// Set the miner gas price to the legacy client's minimum gas price on Viction
// networks, unless the operator set one by flag or config file.
func setVictionMinerGasPrice(ctx *cli.Context, cfg *miner.Config) {
	if !ctx.GlobalBool(VictionFlag.Name) && !ctx.GlobalBool(VictestFlag.Name) && !ctx.GlobalBool(VicdevFlag.Name) {
		return
	}
	if ctx.GlobalIsSet(MinerGasPriceFlag.Name) || ctx.GlobalIsSet(LegacyMinerGasPriceFlag.Name) {
		return
	}
	// A config file value differs from the upstream default, keep it.
	if cfg.GasPrice != nil && cfg.GasPrice.Cmp(eth.DefaultConfig.Miner.GasPrice) != 0 {
		return
	}
	cfg.GasPrice = big.NewInt(params.VictionMinGasPrice)
}
