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

func TestTable(t *testing.T) {
	saved := allocations
	defer func() { allocations = saved }()
	allocations = []allocation{{bridgeServiceDB, "test", "owner"}}

	assert.Panics(t, func() { NewTable[struct{}]("other", "t", "test", nil, EncodeUint64BE, DecodeUint64BE) })
	assert.Panics(t, func() { NewTable[struct{}]("owner", "t", "tes", nil, EncodeUint64BE, DecodeUint64BE) })

	db := NewMemoryDBManager().getDatabase(bridgeServiceDB)
	tbl := NewTable("owner", "t", "test", common.Int64ToByteBigEndian, EncodeUint64BE, DecodeUint64BE)
	assert.Equal(t, bridgeServiceDB, tbl.db, "in the database of the allocation")

	_, ok, err := tbl.Get(db, 1)
	require.NoError(t, err)
	assert.False(t, ok)

	require.NoError(t, tbl.Put(db, 1, 7))
	v, ok, err := tbl.Get(db, 1)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, uint64(7), v)

	// stored under prefix || Uint64BE(1)
	raw, err := db.Get(append([]byte("test"), 0, 0, 0, 0, 0, 0, 0, 1))
	require.NoError(t, err)
	assert.Equal(t, []byte{0, 0, 0, 0, 0, 0, 0, 7}, raw)

	batch := db.NewBatch()
	require.NoError(t, tbl.Put(batch, 2, 8))
	_, ok, _ = tbl.Get(db, 2)
	assert.False(t, ok, "not written before the batch")
	require.NoError(t, batch.Write())
	v, _, _ = tbl.Get(db, 2)
	assert.Equal(t, uint64(8), v)

	require.NoError(t, db.Put(append([]byte("test"), 0, 0, 0, 0, 0, 0, 0, 3), []byte{1}))
	_, _, err = tbl.Get(db, 3)
	assert.True(t, IsDecodeError(err))

	require.NoError(t, tbl.Delete(db, 1))
	ok, err = tbl.Has(db, 1)
	require.NoError(t, err)
	assert.False(t, ok)
}
