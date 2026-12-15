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
	"os"
	"path/filepath"
	"testing"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openMarkTestDB opens a LevelDB chain database at dir with its pruning mark
// freezer.
func openMarkTestDB(t *testing.T, dir string) (database.DBManager, *Database) {
	dbm := database.NewDBManager(&database.DBConfig{Dir: dir, DBType: database.LevelDB, NumStateTrieShards: 1})
	require.NoError(t, OpenPruningMarkFreezer(dbm))
	return dbm, NewDatabase(dbm)
}

func markFreezerItems(dbm database.DBManager) uint64 {
	n, _ := pruningMarksOf(dbm).f.Ancients()
	return n
}

// TestPruningMarkDir checks that the pruning mark freezer is recorded relative
// to the chaindata and so survives a move of it, that an absolute record of an
// older version whose volume was renamed is found again inside the chaindata
// and rewritten, and that a missing freezer fails instead of being replaced by
// an empty one.
func TestPruningMarkDir(t *testing.T) {
	root := t.TempDir()
	oldDir := filepath.Join(root, "old", "chaindata")
	newDir := filepath.Join(root, "new", "chaindata")
	relative := filepath.Join(database.DefaultAncientDirName, pruningMarkFreezerName)
	marks := []PruningMark{{Number: 3, Hash: common.HexToHash("0x33").ExtendZero()}}
	assertMarks := func(dbm database.DBManager) {
		t.Helper()
		assert.Equal(t, uint64(1), markFreezerItems(dbm), "the marks are still in their freezer")
		marker, _ := dbm.Table(database.PruningMarkDir).Get(nil)
		assert.Equal(t, relative, string(marker))
	}

	dbm, db := openMarkTestDB(t, oldDir)
	db.writeMarks(marks)
	assertMarks(dbm)
	dbm.Close()

	// The chaindata moves.
	require.NoError(t, os.MkdirAll(filepath.Dir(newDir), 0o755))
	require.NoError(t, os.Rename(oldDir, newDir))
	dbm, _ = openMarkTestDB(t, newDir)
	assertMarks(dbm)

	// An older version recorded the absolute path, now gone.
	require.NoError(t, dbm.Table(database.PruningMarkDir).Put(nil, []byte(filepath.Join(oldDir, relative))))
	dbm.Close()
	dbm, _ = openMarkTestDB(t, newDir)
	assertMarks(dbm)
	dbm.Close()

	// The freezer itself is gone.
	require.NoError(t, os.RemoveAll(filepath.Join(newDir, relative)))
	dbm = database.NewDBManager(&database.DBConfig{Dir: newDir, DBType: database.LevelDB, NumStateTrieShards: 1})
	defer dbm.Close()
	assert.ErrorContains(t, OpenPruningMarkFreezer(dbm), "does not exist")
	assert.Nil(t, pruningMarksOf(dbm).f)
}

// TestPruningMarks_Freezer checks that pruning marks are appended to the
// pruning mark freezer and consumed from its tail, that marks in the misc
// database are still consumed, and that without the freezer they stay in the
// misc database.
func TestPruningMarks_Freezer(t *testing.T) {
	dir := t.TempDir()
	dbm, db := openMarkTestDB(t, dir)

	node := func(i byte) common.ExtHash { return common.Hash{i}.ExtendZero() }
	for i := byte(1); i <= 6; i++ {
		db.WriteTrieNode(node(i), []byte{i})
	}
	hasNode := func(db *Database, i byte) bool {
		has, _ := db.HasTrieNode(node(i))
		return has
	}
	writePruningMarks(db.tables.pruningMarks, []PruningMark{{Number: 2, Hash: node(6)}})
	db.writeMarks([]PruningMark{{Number: 1, Hash: node(1)}, {Number: 2, Hash: node(2)}})
	db.writeMarks(nil)
	db.writeMarks([]PruningMark{{Number: 3, Hash: node(3)}})
	db.writeMarks([]PruningMark{{Number: 5, Hash: node(5)}, {Number: 4, Hash: node(4)}})
	assert.Equal(t, uint64(3), markFreezerItems(dbm))
	assert.Empty(t, db.ReadPruningMarks(3, 0), "marks are not put to the misc database")

	assert.Equal(t, 4, db.PruneMarkedTrieNodes(1, 4, nil))
	for i := byte(1); i <= 6; i++ {
		assert.Equal(t, i == 4 || i == 5, hasNode(db, i), "node %d", i)
	}
	assert.Empty(t, db.ReadPruningMarks(1, 0))
	dbm.Close()

	dbm, db = openMarkTestDB(t, dir)
	defer dbm.Close()
	tail, _ := pruningMarksOf(dbm).f.Tail(pruningMarkGroup)
	assert.Equal(t, uint64(2), tail)
	assert.Equal(t, 0, db.PruneMarkedTrieNodes(4, 5, nil))
	var pruned []PruningMark
	assert.Equal(t, 2, db.PruneMarkedTrieNodes(4, 6, func(marks []PruningMark) {
		pruned = append(pruned, marks...)
		db.PruneTrieNodes(marks)
	}))
	assert.ElementsMatch(t, []PruningMark{{Number: 5, Hash: node(5)}, {Number: 4, Hash: node(4)}}, pruned)
	assert.False(t, hasNode(db, 4))
	assert.False(t, hasNode(db, 5))
	assert.Equal(t, 0, db.PruneMarkedTrieNodes(6, 10, nil))

	// Without the freezer, the marks stay in the misc database.
	mem := NewDatabase(database.NewMemoryDBManager())
	mem.writeMarks([]PruningMark{{Number: 1, Hash: node(1)}})
	assert.Len(t, mem.ReadPruningMarks(1, 0), 1)
	assert.Equal(t, 1, mem.PruneMarkedTrieNodes(1, 2, nil))
	assert.Empty(t, mem.ReadPruningMarks(1, 0))
}

// TestPruningMarks_DeleteFrom deletes the marks of the blocks a rewind deleted,
// from the freezer and from the misc database: whole items at the head of the
// freezer, and the marks at or above the block of the item it stops in.
func TestPruningMarks_DeleteFrom(t *testing.T) {
	node := func(i byte) common.ExtHash { return common.Hash{i}.ExtendZero() }
	marksOf := func(db *Database) []PruningMark {
		var marks []PruningMark
		db.PruneMarkedTrieNodes(0, 0, func(m []PruningMark) { marks = append(marks, m...) })
		return marks
	}

	dbm, db := openMarkTestDB(t, t.TempDir())
	defer dbm.Close()
	db.writeMarks([]PruningMark{{Number: 1, Hash: node(1)}, {Number: 2, Hash: node(2)}})
	db.writeMarks([]PruningMark{{Number: 3, Hash: node(3)}, {Number: 4, Hash: node(4)}})
	db.writeMarks([]PruningMark{{Number: 5, Hash: node(5)}})
	db.DeletePruningMarksFrom(4)
	assert.Equal(t, uint64(2), markFreezerItems(dbm))
	assert.ElementsMatch(t, []PruningMark{{Number: 1, Hash: node(1)}, {Number: 2, Hash: node(2)}, {Number: 3, Hash: node(3)}}, marksOf(db))

	mem := NewDatabase(database.NewMemoryDBManager())
	mem.writeMarks([]PruningMark{{Number: 1, Hash: node(1)}, {Number: 3, Hash: node(3)}, {Number: 4, Hash: node(4)}})
	mem.DeletePruningMarksFrom(3)
	assert.Equal(t, []PruningMark{{Number: 1, Hash: node(1)}}, mem.ReadPruningMarks(0, 0))
}

// TestRestorePruningMarks checks that the marks of the freezer move to the misc
// database and the freezer is consumed.
func TestRestorePruningMarks(t *testing.T) {
	dbm, db := openMarkTestDB(t, t.TempDir())
	defer dbm.Close()
	marks := []PruningMark{{Number: 3, Hash: common.HexToHash("0x33").ExtendZero()}, {Number: 4, Hash: common.HexToHash("0x44").ExtendZero()}}
	db.writeMarks(marks)
	require.Empty(t, db.ReadPruningMarks(0, 0), "the marks are in their freezer")
	n, err := db.RestorePruningMarks()
	require.NoError(t, err)
	assert.Equal(t, uint64(2), n)
	assert.ElementsMatch(t, marks, db.ReadPruningMarks(0, 0))
	tail, _ := pruningMarksOf(dbm).f.Tail(pruningMarkGroup)
	head, _ := pruningMarksOf(dbm).f.Ancients()
	assert.Equal(t, head, tail, "the mark freezer is consumed")
}
