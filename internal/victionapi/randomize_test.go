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

package victionapi

import (
	"math/rand"
	"reflect"
	"sync"
	"testing"
	"time"
)

// Attestor indices computed before the shuffle used a source of its own. A change in
// these values would change the checkpoints of every network.
var seededAttestors = []struct {
	randomizes []int64
	count      int64
	want       []int64
}{
	{[]int64{0}, 1, []int64{0}},
	{[]int64{7, 9}, 2, []int64{1, 0}},
	{[]int64{1, 2, 3}, 3, []int64{1, 2, 0}},
	{[]int64{0, 0, 0}, 3, []int64{1, 2, 0}},
	{[]int64{5, 0, 7, 11, 13}, 5, []int64{1, 2, 3, 4, 0}},
	{[]int64{-42, 17}, 2, []int64{1, 0}},
	{[]int64{123456789}, 10, []int64{5, 8, 7, 2, 1, 4, 3, 9, 6, 0}},
	{[]int64{9223372036854775807, 1}, 4, []int64{3, 2, 0, 1}},
	{[]int64{31415926, 27182818, 14142135}, 18, []int64{9, 12, 1, 15, 7, 11, 4, 0, 17, 14, 6, 16, 8, 5, 13, 2, 3, 10}},
}

func TestGetAttestorsFromRandomizeKeepsSeededResults(t *testing.T) {
	for _, tt := range seededAttestors {
		got, err := GetAttestorsFromRandomize(tt.randomizes, tt.count)
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Fatalf("randomizes %v, %d validators: attestors = %v (err %v), want %v", tt.randomizes, tt.count, got, err, tt.want)
		}
	}
}

// Other goroutines of the node draw from and reseed the shared math/rand source. The
// attestors must still depend on the seed only.
func TestGetAttestorsFromRandomizeIgnoresSharedRand(t *testing.T) {
	tt := seededAttestors[len(seededAttestors)-1]
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				rand.Seed(time.Now().UnixNano())
				rand.Intn(100)
			}
		}
	}()
	defer func() {
		close(stop)
		wg.Wait()
	}()
	for i := 0; i < 1000; i++ {
		if got, _ := GetAttestorsFromRandomize(tt.randomizes, tt.count); !reflect.DeepEqual(got, tt.want) {
			t.Fatalf("run %d: attestors = %v, want %v", i, got, tt.want)
		}
	}
}
