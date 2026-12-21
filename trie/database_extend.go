// Copyright 2018 The go-ethereum Authors
// (original work)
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

package trie

import (
	"sync"

	"github.com/ethereum/go-ethereum/common"
)

// GetLock returns a reference to the Database's internal lock.
// Legacy trading and lending tries hold it around InsertPreimage, which needs the write lock held.
func (db *Database) GetLock() *sync.RWMutex {
	return &db.lock
}

// InsertPreimage is a public wrapper around the internal insertPreimage method.
// Used by the legacy trading and lending tries to write preimages.
func (db *Database) InsertPreimage(hash common.Hash, preimage []byte) {
	db.insertPreimage(hash, preimage)
}

// Preimage is a public wrapper around the internal preimage method.
// Used by the legacy trading and lending tries to read preimages.
func (db *Database) Preimage(hash common.Hash) ([]byte, error) {
	p := db.preimage(hash)
	return p, nil
}

// Database returns the underlying trie database.
func (t *Trie) Database() *Database {
	return t.db
}
