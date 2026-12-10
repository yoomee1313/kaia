// Copyright 2026 The Kaia Authors
// This file is part of the Kaia library.
//
// The Kaia library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The Kaia library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the Kaia library. If not, see <http://www.gnu.org/licenses/>.

package downloader

import (
	"math/big"

	"github.com/kaiachain/kaia/storage/database"
)

// Fast Trie Progress operations.
// readFastTrieProgress retrieves the number of tries nodes fast synced to allow
// reporting correct numbers across restarts.
func readFastTrieProgress(db database.Tables) uint64 {
	data, _ := db.Table(database.FastTrieProgress).Get(nil)
	if len(data) == 0 {
		return 0
	}
	return new(big.Int).SetBytes(data).Uint64()
}

// writeFastTrieProgress stores the fast sync trie process counter to support
// retrieving it across restarts.
func writeFastTrieProgress(db database.Tables, count uint64) {
	if err := db.Table(database.FastTrieProgress).Put(nil, new(big.Int).SetUint64(count).Bytes()); err != nil {
		logger.Crit("Failed to store fast sync trie progress", "err", err)
	}
}
