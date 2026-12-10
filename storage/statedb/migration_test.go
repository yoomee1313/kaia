// Copyright 2025 The Kaia Authors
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
	"time"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMigration(t *testing.T) {
	cfg := &database.DBConfig{Dir: t.TempDir(), DBType: database.LevelDB}
	db := database.NewDBManager(cfg)
	defer func() { db.Close() }()
	h1, h2, h3 := common.HexToHash("0x1"), common.HexToHash("0x2"), common.HexToHash("0x3")

	// before the migration
	NewDatabase(db, nil).WriteCode(h1, []byte{1})
	NewDatabase(db, nil).WriteTrieNode(h1.ExtendZero(), []byte{1})
	assert.False(t, NewDatabase(db, nil).MigrationStatus().InProgress)

	// during the migration, writes go to both
	require.NoError(t, NewDatabase(db, nil).markMigration(100))
	assert.Error(t, NewDatabase(db, nil).markMigration(100), "already in migration")
	assert.Equal(t, MigrationStatus{InProgress: true, BlockNumber: 100}, NewDatabase(db, nil).MigrationStatus())

	batch := NewDatabase(db, nil).NewBatch() // the first use of the migrating tables
	require.NoError(t, batch.Table(database.TrieNodes).Put(TrieNodeKey(h2.ExtendZero()), []byte{2}))
	require.NoError(t, batch.Write())
	NewDatabase(db, nil).WriteCode(h2, []byte{2})
	assert.Equal(t, []byte{1}, NewDatabase(db, nil).readCode(h1))
	assert.Equal(t, []byte{2}, NewDatabase(db, nil).readCode(h2))
	node, err := NewDatabase(db, nil).ReadTrieNode(h2.ExtendZero())
	require.NoError(t, err)
	assert.Equal(t, []byte{2}, node)

	// the migration is restored when the database is opened again
	db.Close()
	db = database.NewDBManager(cfg)
	assert.Equal(t, MigrationStatus{InProgress: true, BlockNumber: 100}, NewDatabase(db, nil).MigrationStatus())
	assert.Equal(t, []byte{2}, NewDatabase(db, nil).readCode(h2))

	// the migrating tables replace the state tables
	NewDatabase(db, nil).finishMigration(true)
	assert.False(t, NewDatabase(db, nil).MigrationStatus().InProgress)
	assert.Nil(t, NewDatabase(db, nil).readCode(h1), "written before the migration and not copied")
	assert.Equal(t, []byte{2}, NewDatabase(db, nil).readCode(h2))
	node, _ = NewDatabase(db, nil).ReadTrieNode(h2.ExtendZero())
	assert.Equal(t, []byte{2}, node)

	// a failed migration drops the migrating tables
	require.NoError(t, NewDatabase(db, nil).markMigration(200))
	NewDatabase(db, nil).WriteCode(h3, []byte{3})
	NewDatabase(db, nil).finishMigration(false)
	assert.Equal(t, []byte{3}, NewDatabase(db, nil).readCode(h3), "the state tables keep their data")
	assert.Equal(t, []byte{2}, NewDatabase(db, nil).readCode(h2))
}

func TestMigration_SingleDB(t *testing.T) {
	db := database.NewDBManager(&database.DBConfig{Dir: t.TempDir(), DBType: database.LevelDB, SingleDB: true})
	defer db.Close()
	assert.Error(t, NewDatabase(db, nil).markMigration(100), "a single DB does not migrate")
	assert.False(t, NewDatabase(db, nil).MigrationStatus().InProgress)
}

// TestMigration_StopNotRunning tests that stopping a migration fails when the
// database is in migration but no migration runs, as after a restart that could
// not find the migration block.
func TestMigration_StopNotRunning(t *testing.T) {
	db := database.NewDBManager(&database.DBConfig{Dir: t.TempDir(), DBType: database.LevelDB})
	defer db.Close()
	require.NoError(t, NewDatabase(db, nil).markMigration(100))
	assert.Error(t, NewDatabase(db, nil).StopMigration(), "no migration runs")
}

// TestMigration_Refused tests that a migration neither starts nor stops when it
// is not allowed.
func TestMigration_Refused(t *testing.T) {
	db := database.NewDBManager(&database.DBConfig{Dir: t.TempDir(), DBType: database.LevelDB})
	defer db.Close()
	trieDB := NewDatabase(db, nil)
	require.NoError(t, trieDB.Start(0))
	defer trieDB.Stop(0)

	assert.ErrorIs(t, trieDB.StopMigration(), errNotInMigration)
	assert.ErrorIs(t, trieDB.ResumeMigration(types.EmptyRootHash), errNotInMigration)

	require.NoError(t, trieDB.markMigration(100))
	assert.ErrorContains(t, trieDB.StartMigration(0, types.EmptyRootHash), "already started")
	trieDB.finishMigration(false)

	trieDB.writePruningEnabled()
	assert.ErrorContains(t, trieDB.StartMigration(0, types.EmptyRootHash), "live pruning")
	assert.False(t, trieDB.MigrationStatus().InProgress)
}

// TestMigration_ResumeMigration tests that a migration the node was stopped in
// completes after it is resumed.
func TestMigration_ResumeMigration(t *testing.T) {
	db := database.NewDBManager(&database.DBConfig{Dir: t.TempDir(), DBType: database.LevelDB})
	defer db.Close()
	require.NoError(t, NewDatabase(db, nil).markMigration(100))

	trieDB := NewDatabase(db, nil)
	require.NoError(t, trieDB.Start(0))
	defer trieDB.Stop(0)
	require.NoError(t, trieDB.ResumeMigration(types.EmptyRootHash))
	assert.Eventually(t, func() bool { return !trieDB.MigrationStatus().InProgress }, 5*time.Second, 10*time.Millisecond, "the migration did not end")
	assert.NoError(t, trieDB.MigrationStatus().Err)
}

// TestMigration_StartMigration tests that the migration copies the given
// state, and keeps the code written while it runs.
func TestMigration_StartMigration(t *testing.T) {
	db := database.NewDBManager(&database.DBConfig{Dir: t.TempDir(), DBType: database.LevelDB})
	defer db.Close()
	trieDB := NewDatabase(db, nil)
	require.NoError(t, trieDB.Start(0))
	defer trieDB.Stop(0)

	require.NoError(t, trieDB.StartMigration(0, types.EmptyRootHash))
	code := []byte{0x60, 0x80, 0x60, 0x40}
	codeHash := common.BytesToHash(code)
	trieDB.WriteCode(codeHash, code)

	assert.Eventually(t, func() bool { return !trieDB.MigrationStatus().InProgress }, 5*time.Second, 10*time.Millisecond, "the migration did not end")
	assert.NoError(t, trieDB.MigrationStatus().Err)
	assert.Equal(t, code, trieDB.readCode(codeHash), "the code written during the migration is lost")
}

// TestMigration_Interrupted tests that a migration interrupted after it copied
// the state does not count as completed: a stop drops the copy, and a quit
// leaves the migration to be resumed.
func TestMigration_Interrupted(t *testing.T) {
	closed := make(chan struct{})
	close(closed)

	for name, tc := range map[string]struct {
		stop, quit chan struct{}
		err        error
		resumed    bool
	}{
		"stop": {stop: closed, quit: make(chan struct{}), err: errStopMigration},
		"quit": {stop: make(chan struct{}), quit: closed, err: errQuitBySignal, resumed: true},
	} {
		t.Run(name, func(t *testing.T) {
			db := database.NewDBManager(&database.DBConfig{Dir: t.TempDir(), DBType: database.LevelDB})
			defer db.Close()
			trieDB := NewDatabase(db, nil)
			trieDB.quit = tc.quit
			trieDB.WriteCode(common.HexToHash("0x1"), []byte{1}) // not in the migrated state

			require.NoError(t, trieDB.markMigration(100))
			// The state is empty, so nothing is left to copy.
			assert.ErrorIs(t, trieDB.migrate(types.EmptyRootHash, tc.stop), tc.err)
			assert.Equal(t, tc.resumed, trieDB.MigrationStatus().InProgress)
			assert.Equal(t, []byte{1}, trieDB.readCode(common.HexToHash("0x1")), "the old tables are gone")
		})
	}
}
