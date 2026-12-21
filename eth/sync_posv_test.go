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

package eth

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/consensus/posv"
)

// A sync that stopped on missing local checkpoint data waits before the next attempt,
// unless the handler stops; any other failure returns at once.
func TestPosvSyncBackoff(t *testing.T) {
	unavailable := fmt.Errorf("%w: checkpoint #900", posv.ErrCheckpointDataUnavailable)
	for _, tc := range []struct {
		name    string
		err     error
		quit    bool
		wait    time.Duration
		minTook time.Duration
		maxTook time.Duration
	}{
		{"other error", errors.New("timeout"), false, time.Hour, 0, time.Second},
		{"missing data", unavailable, false, 200 * time.Millisecond, 200 * time.Millisecond, 2 * time.Second},
		{"missing data, handler stopping", unavailable, true, time.Hour, 0, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := &ProtocolManager{quitSync: make(chan struct{})}
			if tc.quit {
				close(pm.quitSync)
			}
			start := time.Now()
			pm.posvSyncBackoff(tc.err, tc.wait)
			if took := time.Since(start); took < tc.minTook || took > tc.maxTook {
				t.Fatalf("took %v, want between %v and %v", took, tc.minTook, tc.maxTook)
			}
		})
	}
}
