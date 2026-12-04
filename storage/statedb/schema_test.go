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

package statedb

import (
	"testing"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSchema_Preimages(t *testing.T) {
	db := database.NewMemoryDBManager()
	h1, h2 := common.HexToHash("0x1"), common.HexToHash("0x2")

	assert.Nil(t, ReadPreimage(db, h1))
	WritePreimages(db, 1, map[common.Hash][]byte{h1: h2[:], h2: h1[:]})
	assert.Equal(t, h2[:], ReadPreimage(db, h1))
	assert.Equal(t, h1[:], ReadPreimage(db, h2))
}

func TestSchema_Pruning(t *testing.T) {
	db := database.NewMemoryDBManager()
	assert.False(t, ReadPruningEnabled(db))
	WritePruningEnabled(db)
	assert.True(t, ReadPruningEnabled(db))

	_, err := ReadLastPrunedBlockNumber(db)
	assert.True(t, database.IsNotFound(err))
	WriteLastPrunedBlockNumber(db, 7)
	n, err := ReadLastPrunedBlockNumber(db)
	require.NoError(t, err)
	assert.Equal(t, uint64(7), n)

	var nodes []common.ExtHash
	for i := byte(1); i <= 4; i++ {
		nodes = append(nodes, common.BytesToHash([]byte{i}).Extend())
		WriteTrieNode(db, nodes[i-1], []byte("value"))
	}
	writePruningMarks(db.Table(database.PruningMarks), []PruningMark{
		{100, nodes[0]}, {200, nodes[1]}, {300, nodes[2]}, {400, nodes[3]},
	})
	assert.Equal(t, []PruningMark{{300, nodes[2]}, {400, nodes[3]}}, ReadPruningMarks(db, 300, 0))
	marks := ReadPruningMarks(db, 0, 300)
	assert.Equal(t, []PruningMark{{100, nodes[0]}, {200, nodes[1]}}, marks)

	PruneTrieNodes(db, marks)
	for i, want := range []bool{false, false, true, true} {
		ok, _ := HasTrieNode(db, nodes[i])
		assert.Equal(t, want, ok, "node %d", i)
	}
	DeletePruningMarks(db, marks)
	assert.Equal(t, []PruningMark{{300, nodes[2]}, {400, nodes[3]}}, ReadPruningMarks(db, 0, 0))
}

func TestSchema_Codes(t *testing.T) {
	db := database.NewMemoryDBManager()
	h1, h2 := common.HexToHash("0x1"), common.HexToHash("0x2")

	WriteCode(db, h1, []byte{1})
	assert.Equal(t, []byte{1}, ReadCode(db, h1))
	assert.True(t, HasCodeWithPrefix(db, h1))

	// a code with the legacy key is read first
	require.NoError(t, db.Table(database.LegacyCodes).Put(h2[:], []byte{2}))
	WriteCode(db, h2, []byte{3})
	assert.Equal(t, []byte{2}, ReadCode(db, h2))
	assert.Equal(t, []byte{3}, ReadCodeWithPrefix(db, h2))

	DeleteCode(db, h1)
	assert.Nil(t, ReadCode(db, h1))
}

func TestSchema_Keys(t *testing.T) {
	dbm := database.NewMemoryDBManager()
	h := common.HexToHash("0x1")
	ext := h.Extend()
	WriteTrieNode(dbm, h.ExtendZero(), []byte{1})
	WriteTrieNode(dbm, ext, []byte{1})
	WriteCode(dbm, h, []byte{1})
	WritePreimages(dbm, 1, map[common.Hash][]byte{h: {1}})
	WritePruningEnabled(dbm)
	writePruningMarks(dbm.Table(database.PruningMarks), []PruningMark{{1, ext}})
	WriteLastPrunedBlockNumber(dbm, 1)
	NewProofDB(dbm).WriteMerkleProof(h[:], []byte{1})

	// stored under the keys from before the tables
	for _, key := range [][]byte{
		h[:],
		ext[:],
		append([]byte("c"), h[:]...),
		append([]byte("secure-key-"), h[:]...),
		[]byte("PruningEnabled"),
		append(append([]byte("Pruning-"), common.Int64ToByteBigEndian(1)...), ext[:]...),
		[]byte("lastPrunedBlockNumber"),
	} {
		ok, err := dbm.GetMemDB().Has(key)
		require.NoError(t, err)
		assert.True(t, ok, "%q", key)
	}
}
