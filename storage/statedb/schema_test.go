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

	assert.Nil(t, NewDatabase(db, nil).ReadPreimage(h1))
	NewDatabase(db, nil).writePreimages(1, map[common.Hash][]byte{h1: h2[:], h2: h1[:]})
	assert.Equal(t, h2[:], NewDatabase(db, nil).ReadPreimage(h1))
	assert.Equal(t, h1[:], NewDatabase(db, nil).ReadPreimage(h2))
}

func TestSchema_Pruning(t *testing.T) {
	db := database.NewMemoryDBManager()
	assert.False(t, NewDatabase(db, nil).readPruningEnabled())
	NewDatabase(db, nil).writePruningEnabled()
	assert.True(t, NewDatabase(db, nil).readPruningEnabled())

	_, err := NewDatabase(db, nil).ReadLastPrunedBlockNumber()
	assert.True(t, database.IsNotFound(err))
	NewDatabase(db, nil).WriteLastPrunedBlockNumber(7)
	n, err := NewDatabase(db, nil).ReadLastPrunedBlockNumber()
	require.NoError(t, err)
	assert.Equal(t, uint64(7), n)

	var nodes []common.ExtHash
	for i := byte(1); i <= 4; i++ {
		nodes = append(nodes, common.BytesToHash([]byte{i}).Extend())
		NewDatabase(db, nil).WriteTrieNode(nodes[i-1], []byte("value"))
	}
	writePruningMarks(db.Table(database.PruningMarks), []pruningMark{
		{100, nodes[0]}, {200, nodes[1]}, {300, nodes[2]}, {400, nodes[3]},
	})
	assert.Equal(t, []pruningMark{{300, nodes[2]}, {400, nodes[3]}}, NewDatabase(db, nil).readPruningMarks(300, 0))
	marks := NewDatabase(db, nil).readPruningMarks(0, 300)
	assert.Equal(t, []pruningMark{{100, nodes[0]}, {200, nodes[1]}}, marks)

	NewDatabase(db, nil).pruneTrieNodes(marks)
	for i, want := range []bool{false, false, true, true} {
		enc, _ := NewDatabase(db, nil).ReadTrieNode(nodes[i])
		assert.Equal(t, want, len(enc) > 0, "node %d", i)
	}
	NewDatabase(db, nil).deletePruningMarks(marks)
	assert.Equal(t, []pruningMark{{300, nodes[2]}, {400, nodes[3]}}, NewDatabase(db, nil).readPruningMarks(0, 0))
}

func TestSchema_Codes(t *testing.T) {
	db := database.NewMemoryDBManager()
	h1, h2 := common.HexToHash("0x1"), common.HexToHash("0x2")

	NewDatabase(db, nil).writeCode(h1, []byte{1})
	assert.Equal(t, []byte{1}, NewDatabase(db, nil).readCode(h1))
	assert.True(t, NewDatabase(db, nil).HasCodeWithPrefix(h1))

	// a code with the legacy key is read first
	require.NoError(t, db.Table(database.LegacyCodes).Put(h2[:], []byte{2}))
	NewDatabase(db, nil).writeCode(h2, []byte{3})
	assert.Equal(t, []byte{2}, NewDatabase(db, nil).readCode(h2))
	assert.Equal(t, []byte{3}, NewDatabase(db, nil).readCodeWithPrefix(h2))

	NewDatabase(db, nil).DeleteCode(h1)
	assert.Nil(t, NewDatabase(db, nil).readCode(h1))
}
