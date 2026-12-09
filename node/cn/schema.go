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

package cn

import (
	"encoding/binary"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
)

// BloomBits operations.
// readBloomBits retrieves the compressed bloom bit vector belonging to the given
// section and bit index from the.
func readBloomBits(db database.DBManager, bloomBitsKey []byte) ([]byte, error) {
	return db.Table(database.MiscDB).Get(bloomBitsKey)
}

// writeBloomBits stores the compressed bloom bits vector belonging to the given
// section and bit index.
func writeBloomBits(db database.DBManager, bloomBitsKey, bits []byte) {
	if err := db.Table(database.MiscDB).Put(bloomBitsKey, bits); err != nil {
		logger.Crit("Failed to write bloom bits", "err", err)
	}
}

// bloomBitsPrefix + bit (uint16 big endian) + section (uint64 big endian) + hash -> bloom bits
var bloomBitsPrefix = []byte("B")

// bloomBitsKey = bloomBitsPrefix + bit (uint16 big endian) + section (uint64 big endian) + hash
func bloomBitsKey(bit uint, section uint64, hash common.Hash) []byte {
	key := append(append(bloomBitsPrefix, make([]byte, 10)...), hash.Bytes()...)

	binary.BigEndian.PutUint16(key[1:], uint16(bit))
	binary.BigEndian.PutUint64(key[3:], section)

	return key
}
