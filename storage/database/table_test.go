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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTables(t *testing.T) {
	dbm := NewMemoryDBManager()
	n := numberKey(1)

	_, ok, err := dbm.Get(canonicalHashes, n)
	require.NoError(t, err)
	assert.False(t, ok)

	require.NoError(t, dbm.Put(canonicalHashes, n, []byte{7}))
	v, ok, err := dbm.Get(canonicalHashes, n)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, []byte{7}, v)

	// stored under prefix || key || suffix, in the directory of the table
	raw, err := dbm.getDatabase(headerDB).Get([]byte("h\x00\x00\x00\x00\x00\x00\x00\x01n"))
	require.NoError(t, err)
	assert.Equal(t, []byte{7}, raw)

	// an empty value counts as none
	require.NoError(t, dbm.Put(canonicalHashes, n, []byte{}))
	_, ok, err = dbm.Get(canonicalHashes, n)
	require.NoError(t, err)
	assert.False(t, ok)

	require.NoError(t, dbm.Delete(canonicalHashes, n))
	ok, err = dbm.Has(canonicalHashes, n)
	require.NoError(t, err)
	assert.False(t, ok)

	// a key that does not fit the layout
	assert.Error(t, dbm.Put(canonicalHashes, []byte{1}, []byte{7}))
	_, _, err = dbm.Get(headHeaderHash, []byte{1})
	assert.Error(t, err)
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
