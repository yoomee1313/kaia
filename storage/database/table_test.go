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
	db := dbm.Table(CanonicalHashes)
	n := numberKey(1)

	_, err := db.Get(n)
	assert.ErrorIs(t, err, dataNotFoundErr)

	require.NoError(t, db.Put(n, []byte{7}))
	v, err := db.Get(n)
	require.NoError(t, err)
	assert.Equal(t, []byte{7}, v)

	// stored under prefix || key || suffix, in the directory of the table
	raw, err := dbm.(*databaseManager).getDatabase(headerDB).Get([]byte("h\x00\x00\x00\x00\x00\x00\x00\x01n"))
	require.NoError(t, err)
	assert.Equal(t, []byte{7}, raw)

	// an empty value counts as none
	require.NoError(t, db.Put(n, []byte{}))
	_, err = db.Get(n)
	assert.ErrorIs(t, err, dataNotFoundErr)

	// but not in the tables of emptyValued
	bloom := dbm.Table(BloomBits)
	require.NoError(t, bloom.Put([]byte{1}, []byte{}))
	v, err = bloom.Get([]byte{1})
	require.NoError(t, err)
	assert.Empty(t, v)

	require.NoError(t, db.Delete(n))
	ok, err := db.Has(n)
	require.NoError(t, err)
	assert.False(t, ok)

	// a key that does not fit the layout
	assert.Error(t, db.Put([]byte{1}, []byte{7}))
	_, err = dbm.Table(HeadHeaderHash).Get([]byte{1})
	assert.Error(t, err)
}

func TestTableBatch(t *testing.T) {
	dbm := NewMemoryDBManager()
	db := dbm.Table(CanonicalHashes)

	batch := db.NewBatch()
	require.NoError(t, batch.Put(numberKey(1), []byte{1}))
	require.NoError(t, batch.Put(numberKey(2), []byte{2}))
	require.NoError(t, batch.Delete(numberKey(2)))
	_, err := db.Get(numberKey(1))
	assert.ErrorIs(t, err, dataNotFoundErr, "not written before Write")
	require.NoError(t, batch.Write())

	v, err := db.Get(numberKey(1))
	require.NoError(t, err)
	assert.Equal(t, []byte{1}, v)
	_, err = db.Get(numberKey(2))
	assert.ErrorIs(t, err, dataNotFoundErr)

	// Replay gives the variable parts of the keys
	mem := NewMemDB()
	require.NoError(t, batch.Replay(mem))
	v, err = mem.Get(numberKey(1))
	require.NoError(t, err)
	assert.Equal(t, []byte{1}, v)
}

func TestTableIterator(t *testing.T) {
	dbm := NewMemoryDBManager()
	var hash common.Hash

	// Headers, canonical hashes and total block scores share the prefix "h"
	for i := uint64(1); i <= 3; i++ {
		require.NoError(t, dbm.Table(CanonicalHashes).Put(numberKey(i), []byte{byte(i)}))
		require.NoError(t, dbm.Table(Headers).Put(testNumHashKey(i, hash), []byte{0xff}))
		require.NoError(t, dbm.Table(TotalBlockScores).Put(testNumHashKey(i, hash), []byte{0xfe}))
	}

	it := dbm.Table(CanonicalHashes).NewIterator(nil, numberKey(2))
	defer it.Release()
	var keys [][]byte
	var values []byte
	for it.Next() {
		keys = append(keys, append([]byte{}, it.Key()...))
		values = append(values, it.Value()...)
	}
	require.NoError(t, it.Error())
	assert.Equal(t, [][]byte{numberKey(2), numberKey(3)}, keys)
	assert.Equal(t, []byte{2, 3}, values)
}

func TestCheckTables(t *testing.T) {
	a := table{"a", "storage", MiscDB, "ab", "", layoutFixed}
	b := table{"b", "storage", headerDB, "abc", "", layoutFixed}
	c := table{"c", "storage", MiscDB, "c", "", layoutFixed}

	assert.NoError(t, checkTables([]table{a, c}, nil, nil))
	assert.Error(t, checkTables([]table{a, {}}, nil, nil), "a row not filled")
	assert.Error(t, checkTables([]table{a, a}, nil, nil), "equal prefixes")
	assert.Error(t, checkTables([]table{c, a, b}, nil, nil), "one starts with the other, across directories")
	assert.NoError(t, checkTables([]table{c, a, b}, nil, [][2]TableID{{2, 1}}), "a known overlap")

	none := table{"none", "storage", MiscDB, "", "", layoutRaw}
	assert.Error(t, checkTables([]table{a, none}, nil, nil), "no prefix")
	assert.NoError(t, checkTables([]table{a, none}, []TableID{1}, nil), "unprefixed")
}

func TestTablesBatch(t *testing.T) {
	dbm := NewMemoryDBManager()
	var hash common.Hash

	batch := dbm.NewTablesBatch(AccountSnapshots, SnapshotRoot)
	require.NoError(t, batch.Table(AccountSnapshots).Put(hash[:], []byte{1}))
	require.NoError(t, batch.Table(SnapshotRoot).Put(nil, hash[:]))
	_, err := dbm.Table(SnapshotRoot).Get(nil)
	assert.ErrorIs(t, err, dataNotFoundErr, "not written before Write")
	require.NoError(t, batch.Write())

	v, err := dbm.Table(AccountSnapshots).Get(hash[:])
	require.NoError(t, err)
	assert.Equal(t, []byte{1}, v)
	v, err = dbm.Table(SnapshotRoot).Get(nil)
	require.NoError(t, err)
	assert.Equal(t, hash[:], v)

	// tables of another directory
	assert.Panics(t, func() { dbm.NewTablesBatch(AccountSnapshots, Headers) })
	assert.Panics(t, func() { batch.Table(Headers) })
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

// testNumHashKey is the key of the data of one block: number (uint64 big
// endian) + hash.
func testNumHashKey(number uint64, hash common.Hash) []byte {
	return append(numberKey(number), hash.Bytes()...)
}
