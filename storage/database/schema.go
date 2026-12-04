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
	"encoding/binary"
	"errors"

	"github.com/kaiachain/kaia/common"
)

// The functions below make the variable part of the keys of the tables of
// storage (table.go), and decode their values.

// numberKey is the key of a number: uint64 big endian.
func numberKey(number uint64) []byte {
	return common.Int64ToByteBigEndian(number)
}

var errValueLength = errors.New("unexpected value length")

func decodeString(b []byte) (string, error) { return string(b), nil }

// decodeUint64BE reads a uint64 stored as 8 bytes, big endian.
func decodeUint64BE(b []byte) (uint64, error) {
	if len(b) != 8 {
		return 0, errValueLength
	}
	return binary.BigEndian.Uint64(b), nil
}
