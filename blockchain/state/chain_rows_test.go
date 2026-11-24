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

package state

import (
	"encoding/binary"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
)

// The tests write the chain rows that the package reads, in the form blockchain
// writes them; blockchain imports this package.

func writeCanonicalHash(db database.Tables, hash common.Hash, number uint64) {
	if err := db.Table(database.CanonicalHashes).Put(binary.BigEndian.AppendUint64(nil, number), hash[:]); err != nil {
		panic(err)
	}
}

func deleteCanonicalHash(db database.Tables, number uint64) {
	if err := db.Table(database.CanonicalHashes).Delete(binary.BigEndian.AppendUint64(nil, number)); err != nil {
		panic(err)
	}
}

func writeHeader(db database.Tables, header *types.Header) {
	enc, err := rlp.EncodeToBytes(header)
	if err != nil {
		panic(err)
	}
	hash, number := header.Hash(), header.Number.Uint64()
	if err := db.Table(database.HeaderNumbers).Put(hash[:], binary.BigEndian.AppendUint64(nil, number)); err != nil {
		panic(err)
	}
	if err := db.Table(database.Headers).Put(balKey(number, hash), enc); err != nil {
		panic(err)
	}
}
