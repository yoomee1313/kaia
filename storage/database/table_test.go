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

func TestCheckAllocations(t *testing.T) {
	assert.NoError(t, checkAllocations([]allocation{{MiscDB, "aa", "x"}, {MiscDB, "ab", "y"}}))
	assert.Error(t, checkAllocations([]allocation{{MiscDB, "aa", "x"}, {MiscDB, "aa", "y"}}))
	assert.Error(t, checkAllocations([]allocation{{MiscDB, "aab", "x"}, {MiscDB, "aa", "y"}}))
	assert.Error(t, checkAllocations([]allocation{{MiscDB, "aa", "x"}, {bridgeServiceDB, "aab", "y"}}), "a single DB shares one key space")
	assert.Error(t, checkAllocations([]allocation{{MiscDB, "", "x"}}))
}

func TestBoundTable(t *testing.T) {
	saved := allocations
	defer func() { allocations = saved }()
	allocations = []allocation{{bridgeServiceDB, "test", "owner"}}

	assert.Panics(t, func() { NewTable[struct{}]("other", "t", "test", nil, EncodeUint64BE, DecodeUint64BE) })
	assert.Panics(t, func() { NewTable[struct{}]("owner", "t", "tes", nil, EncodeUint64BE, DecodeUint64BE) })

	dbm := NewMemoryDBManager()
	tbl := Bind(dbm, NewTable("owner", "t", "test", common.Int64ToByteBigEndian, EncodeUint64BE, DecodeUint64BE))

	_, ok, err := tbl.Get(1)
	require.NoError(t, err)
	assert.False(t, ok)

	require.NoError(t, tbl.Put(1, 7))
	v, ok, err := tbl.Get(1)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, uint64(7), v)

	// stored in the allocated database under prefix || Uint64BE(1)
	raw, err := dbm.getDatabase(bridgeServiceDB).Get(append([]byte("test"), 0, 0, 0, 0, 0, 0, 0, 1))
	require.NoError(t, err)
	assert.Equal(t, []byte{0, 0, 0, 0, 0, 0, 0, 7}, raw)

	batch := dbm.getDatabase(bridgeServiceDB).NewBatch()
	require.NoError(t, tbl.With(batch).Put(2, 8))
	_, ok, _ = tbl.Get(2)
	assert.False(t, ok, "not written before the batch")
	require.NoError(t, batch.Write())
	v, _, _ = tbl.Get(2)
	assert.Equal(t, uint64(8), v)

	require.NoError(t, dbm.getDatabase(bridgeServiceDB).Put(append([]byte("test"), 0, 0, 0, 0, 0, 0, 0, 3), []byte{1}))
	_, _, err = tbl.Get(3)
	assert.True(t, IsDecodeError(err))

	require.NoError(t, tbl.Delete(1))
	ok, err = tbl.Has(1)
	require.NoError(t, err)
	assert.False(t, ok)
}
