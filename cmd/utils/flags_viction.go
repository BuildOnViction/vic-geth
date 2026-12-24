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
	cli "gopkg.in/urfave/cli.v1"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/eth/downloader"
	"github.com/ethereum/go-ethereum/eth/ethconfig"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/node"
)

// setPosvSyncDefaults forces full sync on a PoSV chain, the only mode it supports, and
// keeps the snapshot off unless --snapshot is set.
func setPosvSyncDefaults(ctx *cli.Context, stack *node.Node, cfg *ethconfig.Config) {
	if !isPosvChain(ctx, stack, cfg) {
		return
	}
	if ctx.GlobalIsSet(SyncModeFlag.Name) && cfg.SyncMode != downloader.FullSync {
		log.Warn("PoSV chains only support full sync, ignoring --syncmode", "requested", cfg.SyncMode)
	}
	cfg.SyncMode = downloader.FullSync
	if !ctx.GlobalIsSet(SnapshotFlag.Name) {
		ctx.GlobalSet(SnapshotFlag.Name, "false")
	}
}

// isPosvChain reports whether the node is about to run a PoSV chain, from the network
// flag, the genesis in the config, or the chain config stored in the datadir.
func isPosvChain(ctx *cli.Context, stack *node.Node, cfg *ethconfig.Config) bool {
	if ctx.GlobalBool(VictionFlag.Name) || ctx.GlobalBool(VictestFlag.Name) {
		return true
	}
	if cfg.Genesis != nil && cfg.Genesis.Config != nil {
		return cfg.Genesis.Config.Posv != nil
	}
	if !common.FileExist(stack.ResolvePath("chaindata")) {
		return false
	}
	// The key-value store always keeps the genesis, no need for the ancient directory. Own
	// namespace, or the metrics of the real database opened later would not register.
	db, err := stack.OpenDatabase("chaindata", 16, 16, "posvcheck/", true)
	if err != nil {
		log.Warn("Cannot read the stored chain config, assuming the chain is not PoSV", "err", err)
		return false
	}
	defer db.Close()

	config := rawdb.ReadChainConfig(db, rawdb.ReadCanonicalHash(db, 0))
	return config != nil && config.Posv != nil
}
