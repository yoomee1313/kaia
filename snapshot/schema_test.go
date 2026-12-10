// Modifications Copyright 2024 The Kaia Authors
// Copyright 2019 The klaytn Authors
// This file is part of the klaytn library.
//
// The klaytn library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The klaytn library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the klaytn library. If not, see <http://www.gnu.org/licenses/>.
// Modified and improved for the Kaia development.

package snapshot

import (
	"testing"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSchema_AccountSnapshot(t *testing.T) {
	db := openTables(database.NewMemoryDBManager()).accounts
	hash := common.HexToHash("0x1234")

	assert.Nil(t, readAccountSnapshot(db, hash))
	writeAccountSnapshot(db, hash, []byte{1})
	assert.Equal(t, []byte{1}, readAccountSnapshot(db, hash))
	writeAccountSnapshot(db, hash, []byte{}) // an empty entry reads as none
	assert.Empty(t, readAccountSnapshot(db, hash))
	writeAccountSnapshot(db, hash, []byte{2})
	deleteAccountSnapshot(db, hash)
	assert.Nil(t, readAccountSnapshot(db, hash))
}

func TestSchema_Batch(t *testing.T) {
	dbm := database.NewMemoryDBManager()
	tb := openTables(dbm)
	acc, slot, root := common.HexToHash("0x1"), common.HexToHash("0x2"), common.HexToHash("0x3")

	batch := NewBatch(dbm)
	batch.WriteAccountSnapshot(acc, []byte{1})
	batch.WriteStorageSnapshot(acc, slot, []byte{2})
	batch.WriteSnapshotRoot(root)
	batch.WriteSnapshotDisabled()
	assert.Equal(t, common.Hash{}, ReadRoot(dbm), "not written before Write")
	require.NoError(t, batch.Write())

	assert.Equal(t, []byte{1}, readAccountSnapshot(tb.accounts, acc))
	assert.Equal(t, []byte{2}, readStorageSnapshot(tb.storages, acc, slot))
	assert.Equal(t, root, ReadRoot(dbm))
	assert.True(t, readDisabled(tb.disabled))
}

func TestSchema_Keys(t *testing.T) {
	dbm := database.NewMemoryDBManager()
	tb := openTables(dbm)
	acc, slot := common.HexToHash("0x1"), common.HexToHash("0x2")
	writeAccountSnapshot(tb.accounts, acc, []byte{1})
	writeStorageSnapshot(tb.storages, acc, slot, []byte{1})
	writeRoot(tb.root, acc)
	writeJournal(tb.journal, []byte{1})
	writeGenerator(tb.generator, []byte{1})
	writeDisabled(tb.disabled)
	WriteRecoveryNumber(dbm, 1)

	// stored under the keys from before the tables
	for _, key := range [][]byte{
		append([]byte("a"), acc[:]...),
		append(append([]byte("o"), acc[:]...), slot[:]...),
		[]byte("SnapshotRoot"),
		[]byte("SnapshotJournal"),
		[]byte("SnapshotGenerator"),
		[]byte("SnapshotDisabled"),
		[]byte("SnapshotRecovery"),
	} {
		ok, err := dbm.GetMiscDB().Has(key)
		require.NoError(t, err)
		assert.True(t, ok, "%q", key)
	}
}
