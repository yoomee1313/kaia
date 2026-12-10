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

package database

import (
	"testing"

	"github.com/kaiachain/kaia/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTables(t *testing.T) {
	dbm := NewMemoryDBManager()
	db := dbm.Table(ChildChainTxHashes)
	k := testHash(1)

	_, err := db.Get(k)
	assert.ErrorIs(t, err, dataNotFoundErr)

	require.NoError(t, db.Put(k, []byte{7}))
	v, err := db.Get(k)
	require.NoError(t, err)
	assert.Equal(t, []byte{7}, v)

	// stored under prefix || key || suffix, in the directory of the table
	raw, err := dbm.(*databaseManager).getDatabase(bridgeServiceDB).Get(append([]byte("ccTxHash"), k...))
	require.NoError(t, err)
	assert.Equal(t, []byte{7}, raw)

	// an empty value counts as none
	require.NoError(t, db.Put(k, []byte{}))
	_, err = db.Get(k)
	assert.ErrorIs(t, err, dataNotFoundErr)

	// but not in BloomBits
	bloom := dbm.Table(BloomBits)
	require.NoError(t, bloom.Put([]byte{1}, []byte{}))
	v, err = bloom.Get([]byte{1})
	require.NoError(t, err)
	assert.Empty(t, v)

	require.NoError(t, db.Delete(k))
	ok, err := db.Has(k)
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestTablesOfAllDatabases(t *testing.T) {
	for _, dbm := range dbManagers {
		for _, id := range []TableID{ChildChainTxHashes, BloomBits} {
			require.NoError(t, dbm.Table(id).Put(testHash(1), []byte{1}))
			v, err := dbm.Table(id).Get(testHash(1))
			require.NoError(t, err)
			assert.Equal(t, []byte{1}, v)
		}
	}
}

func TestTableBatch(t *testing.T) {
	dbm := NewMemoryDBManager()
	db := dbm.Table(ChildChainTxHashes)

	batch := db.NewBatch()
	require.NoError(t, batch.Put(testHash(1), []byte{1}))
	require.NoError(t, batch.Put(testHash(2), []byte{2}))
	require.NoError(t, batch.Delete(testHash(2)))
	_, err := db.Get(testHash(1))
	assert.ErrorIs(t, err, dataNotFoundErr, "not written before Write")
	require.NoError(t, batch.Write())

	v, err := db.Get(testHash(1))
	require.NoError(t, err)
	assert.Equal(t, []byte{1}, v)
	_, err = db.Get(testHash(2))
	assert.ErrorIs(t, err, dataNotFoundErr)
}

func TestTableIterator(t *testing.T) {
	dbm := NewMemoryDBManager()
	for i := byte(1); i <= 3; i++ {
		require.NoError(t, dbm.Table(ChildChainTxHashes).Put(testHash(i), []byte{i}))
	}

	it := dbm.Table(ChildChainTxHashes).NewIterator(nil, testHash(2))
	defer it.Release()
	var keys [][]byte
	var values []byte
	for it.Next() {
		keys = append(keys, append([]byte{}, it.Key()...))
		values = append(values, it.Value()...)
	}
	require.NoError(t, it.Error())
	assert.Equal(t, [][]byte{testHash(2), testHash(3)}, keys)
	assert.Equal(t, []byte{2, 3}, values)
}

func TestCheckTables(t *testing.T) {
	a := table{"a", "storage", MiscDB, "ab", ""}
	b := table{"b", "storage", headerDB, "abc", ""}
	c := table{"c", "storage", MiscDB, "c", ""}

	assert.NoError(t, checkTables([]table{a, c}, nil))
	assert.Error(t, checkTables([]table{a, {}}, nil), "a row not filled")
	assert.Error(t, checkTables([]table{a, a}, nil), "equal prefixes")
	assert.Error(t, checkTables([]table{c, a, b}, nil), "one starts with the other, across directories")
	assert.NoError(t, checkTables([]table{c, a, b}, [][2]TableID{{2, 1}}), "a known overlap")

	none := table{"none", "storage", MiscDB, "", ""}
	assert.NoError(t, checkTables([]table{a, none, none}, nil), "tables without a prefix are left out")
}

func TestTablesBatch(t *testing.T) {
	dbm := NewMemoryDBManager()

	batch := dbm.NewTablesBatch(ChildChainTxHashes, LastIndexedBlock)
	require.NoError(t, batch.Table(ChildChainTxHashes).Put(testHash(1), []byte{1}))
	require.NoError(t, batch.Table(LastIndexedBlock).Put(nil, []byte{2}))
	_, err := dbm.Table(LastIndexedBlock).Get(nil)
	assert.ErrorIs(t, err, dataNotFoundErr, "not written before Write")
	require.NoError(t, batch.Write())

	v, err := dbm.Table(ChildChainTxHashes).Get(testHash(1))
	require.NoError(t, err)
	assert.Equal(t, []byte{1}, v)
	v, err = dbm.Table(LastIndexedBlock).Get(nil)
	require.NoError(t, err)
	assert.Equal(t, []byte{2}, v)

	// tables of another directory
	assert.Panics(t, func() { dbm.NewTablesBatch(ChildChainTxHashes, BloomBits) })
	assert.Panics(t, func() { batch.Table(BloomBits) })
}

type testCloser struct{ closed bool }

func (c *testCloser) Close() { c.closed = true }

func TestAttach(t *testing.T) {
	dbm := NewMemoryDBManager()
	type key struct{}
	made := 0
	c := dbm.Attach(key{}, func() any { made++; return &testCloser{} }).(*testCloser)
	assert.Same(t, c, dbm.Attach(key{}, func() any { made++; return &testCloser{} }))
	assert.Equal(t, 1, made)

	dbm.Close()
	assert.True(t, c.closed, "closed with the database")
}

// testHash is a hash ending with b.
func testHash(b byte) []byte {
	return common.BytesToHash([]byte{b}).Bytes()
}

func TestTableSuffix(t *testing.T) {
	dbm := NewMemoryDBManager()
	require.NoError(t, dbm.Table(CanonicalHashes).Put(common.Int64ToByteBigEndian(1), []byte{7}))

	// stored under prefix || key || suffix, in the directory of the table
	raw, err := dbm.(*databaseManager).getDatabase(headerDB).Get([]byte("h\x00\x00\x00\x00\x00\x00\x00\x01n"))
	require.NoError(t, err)
	assert.Equal(t, []byte{7}, raw)
}

func TestTableIteratorSharedPrefix(t *testing.T) {
	dbm := NewMemoryDBManager()
	var hash common.Hash

	// Headers, canonical hashes and total block scores share the prefix "h"
	for i := uint64(1); i <= 3; i++ {
		require.NoError(t, dbm.Table(CanonicalHashes).Put(common.Int64ToByteBigEndian(i), []byte{byte(i)}))
		require.NoError(t, dbm.Table(Headers).Put(testNumHashKey(i, hash), []byte{0xff}))
		require.NoError(t, dbm.Table(TotalBlockScores).Put(testNumHashKey(i, hash), []byte{0xfe}))
	}

	it := dbm.Table(CanonicalHashes).NewIterator(nil, common.Int64ToByteBigEndian(2))
	defer it.Release()
	var keys [][]byte
	var values []byte
	for it.Next() {
		keys = append(keys, append([]byte{}, it.Key()...))
		values = append(values, it.Value()...)
	}
	require.NoError(t, it.Error())
	assert.Equal(t, [][]byte{common.Int64ToByteBigEndian(2), common.Int64ToByteBigEndian(3)}, keys)
	assert.Equal(t, []byte{2, 3}, values)
}

// testNumHashKey is the key of the data of one block: number (uint64 big
// endian) + hash.
func testNumHashKey(number uint64, hash common.Hash) []byte {
	return append(common.Int64ToByteBigEndian(number), hash.Bytes()...)
}
