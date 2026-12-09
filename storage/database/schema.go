// Modifications Copyright 2024 The Kaia Authors
// Modifications Copyright 2018 The klaytn Authors
// Copyright 2018 The go-ethereum Authors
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
//
// This file is derived from core/rawdb/schema.go (2018/06/04).
// Modified and improved for the klaytn development.
// Modified and improved for the Kaia development.

package database

import (
	"github.com/kaiachain/kaia/common"
)

// The fields below define the low level database schema prefixing.
var (

	// snapshotKeyPrefix is a governance snapshot prefix
	snapshotKeyPrefix = []byte("snapshot")

	governancePrefix     = []byte("governance")
	governanceHistoryKey = []byte("governanceIdxHistory")

	databaseDirPrefix = []byte("databaseDirectory")

	migrationOldDBPathKey = []byte("migrationOldDBPath")
)

func snapshotKey(hash common.Hash) []byte {
	return append(snapshotKeyPrefix, hash[:]...)
}

func makeKey(prefix []byte, num uint64) []byte {
	byteKey := common.Int64ToByteLittleEndian(num)
	return append(prefix, byteKey...)
}

func databaseDirKey(dbEntryType uint64) []byte {
	return append(databaseDirPrefix, common.Int64ToByteBigEndian(dbEntryType)...)
}
