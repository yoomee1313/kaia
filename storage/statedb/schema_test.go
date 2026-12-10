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

	assert.Nil(t, NewDatabase(db).ReadPreimage(h1))
	NewDatabase(db).WritePreimages(1, map[common.Hash][]byte{h1: h2[:], h2: h1[:]})
	assert.Equal(t, h2[:], NewDatabase(db).ReadPreimage(h1))
	assert.Equal(t, h1[:], NewDatabase(db).ReadPreimage(h2))
}

func TestSchema_Pruning(t *testing.T) {
	db := database.NewMemoryDBManager()
	assert.False(t, NewDatabase(db).ReadPruningEnabled())
	NewDatabase(db).WritePruningEnabled()
	assert.True(t, NewDatabase(db).ReadPruningEnabled())

	_, err := NewDatabase(db).ReadLastPrunedBlockNumber()
	assert.True(t, database.IsNotFound(err))
	NewDatabase(db).WriteLastPrunedBlockNumber(7)
	n, err := NewDatabase(db).ReadLastPrunedBlockNumber()
	require.NoError(t, err)
	assert.Equal(t, uint64(7), n)

	var nodes []common.ExtHash
	for i := byte(1); i <= 4; i++ {
		nodes = append(nodes, common.BytesToHash([]byte{i}).Extend())
		NewDatabase(db).WriteTrieNode(nodes[i-1], []byte("value"))
	}
	writePruningMarks(db.Table(database.PruningMarks), []PruningMark{
		{100, nodes[0]}, {200, nodes[1]}, {300, nodes[2]}, {400, nodes[3]},
	})
	assert.Equal(t, []PruningMark{{300, nodes[2]}, {400, nodes[3]}}, NewDatabase(db).ReadPruningMarks(300, 0))
	marks := NewDatabase(db).ReadPruningMarks(0, 300)
	assert.Equal(t, []PruningMark{{100, nodes[0]}, {200, nodes[1]}}, marks)

	NewDatabase(db).PruneTrieNodes(marks)
	for i, want := range []bool{false, false, true, true} {
		ok, _ := NewDatabase(db).HasTrieNode(nodes[i])
		assert.Equal(t, want, ok, "node %d", i)
	}
	NewDatabase(db).DeletePruningMarks(marks)
	assert.Equal(t, []PruningMark{{300, nodes[2]}, {400, nodes[3]}}, NewDatabase(db).ReadPruningMarks(0, 0))
}

func TestSchema_Codes(t *testing.T) {
	db := database.NewMemoryDBManager()
	h1, h2 := common.HexToHash("0x1"), common.HexToHash("0x2")

	NewDatabase(db).WriteCode(h1, []byte{1})
	assert.Equal(t, []byte{1}, NewDatabase(db).ReadCode(h1))
	assert.True(t, NewDatabase(db).HasCodeWithPrefix(h1))

	// a code with the legacy key is read first
	require.NoError(t, db.Table(database.LegacyCodes).Put(h2[:], []byte{2}))
	NewDatabase(db).WriteCode(h2, []byte{3})
	assert.Equal(t, []byte{2}, NewDatabase(db).ReadCode(h2))
	assert.Equal(t, []byte{3}, NewDatabase(db).ReadCodeWithPrefix(h2))

	NewDatabase(db).DeleteCode(h1)
	assert.Nil(t, NewDatabase(db).ReadCode(h1))
}

func TestSchema_Keys(t *testing.T) {
	dbm := database.NewMemoryDBManager()
	h := common.HexToHash("0x1")
	ext := h.Extend()
	NewDatabase(dbm).WriteTrieNode(h.ExtendZero(), []byte{1})
	NewDatabase(dbm).WriteTrieNode(ext, []byte{1})
	NewDatabase(dbm).WriteCode(h, []byte{1})
	NewDatabase(dbm).WritePreimages(1, map[common.Hash][]byte{h: {1}})
	NewDatabase(dbm).WritePruningEnabled()
	writePruningMarks(dbm.Table(database.PruningMarks), []PruningMark{{1, ext}})
	NewDatabase(dbm).WriteLastPrunedBlockNumber(1)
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
