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

package rpc

import (
	"encoding/json"
	"testing"

	"github.com/ethereum/go-ethereum/common/math"
)

func TestEpochNumberJSONUnmarshal(t *testing.T) {
	tests := []struct {
		input    string
		mustFail bool
		expected EpochNumber
	}{
		0:  {`"0x"`, true, EpochNumber(0)},
		1:  {`"0x0"`, false, EpochNumber(0)},
		2:  {`"0x1"`, false, EpochNumber(1)},
		3:  {`"0x12"`, false, EpochNumber(18)},
		4:  {`"0x7fffffffffffffff"`, false, EpochNumber(math.MaxInt64)},
		5:  {`"0x8000000000000000"`, true, EpochNumber(0)},
		6:  {`1`, false, EpochNumber(1)},
		7:  {`"0"`, false, EpochNumber(0)},
		8:  {`""`, false, EpochNumber(0)},
		9:  {`"-1"`, true, EpochNumber(0)},
		10: {`"ff"`, true, EpochNumber(0)},
		11: {`"latest"`, false, LatestEpochNumber},
		12: {`"pending"`, true, EpochNumber(0)},
		13: {`"earliest"`, true, EpochNumber(0)},
		14: {`someString`, true, EpochNumber(0)},
		15: {``, true, EpochNumber(0)},
	}
	for i, test := range tests {
		var num EpochNumber
		err := json.Unmarshal([]byte(test.input), &num)
		if test.mustFail && err == nil {
			t.Errorf("Test %d should fail", i)
			continue
		}
		if !test.mustFail && err != nil {
			t.Errorf("Test %d should pass but got err: %v", i, err)
			continue
		}
		if num != test.expected {
			t.Errorf("Test %d got unexpected value, want %d, got %d", i, test.expected, num)
		}
	}
}
