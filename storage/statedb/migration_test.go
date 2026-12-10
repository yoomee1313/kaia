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

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func waitRemoved(t *testing.T, done chan struct{}) {
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("takes too long for a DB to be removed")
	}
}

func TestMigration(t *testing.T) {
	cfg := &database.DBConfig{Dir: t.TempDir(), DBType: database.LevelDB}
	db := database.NewDBManager(cfg)
	defer func() { db.Close() }()
	h1, h2, h3 := common.HexToHash("0x1"), common.HexToHash("0x2"), common.HexToHash("0x3")

	// before the migration
	NewDatabase(db).WriteCode(h1, []byte{1})
	NewDatabase(db).WriteTrieNode(h1.ExtendZero(), []byte{1})
	_, ok := NewDatabase(db).MigrationStatus()
	assert.False(t, ok)

	// during the migration, writes go to both
	require.NoError(t, NewDatabase(db).StartMigration(100))
	assert.Error(t, NewDatabase(db).StartMigration(100), "already in migration")
	n, ok := NewDatabase(db).MigrationStatus()
	assert.True(t, ok)
	assert.Equal(t, uint64(100), n)

	batch := NewDatabase(db).NewBatch() // the first use of the migrating tables
	require.NoError(t, batch.Table(database.TrieNodes).Put(TrieNodeKey(h2.ExtendZero()), []byte{2}))
	require.NoError(t, batch.Write())
	NewDatabase(db).WriteCode(h2, []byte{2})
	assert.Equal(t, []byte{1}, NewDatabase(db).ReadCode(h1))
	assert.Equal(t, []byte{2}, NewDatabase(db).ReadCode(h2))
	node, err := NewDatabase(db).ReadTrieNode(h2.ExtendZero())
	require.NoError(t, err)
	assert.Equal(t, []byte{2}, node)

	// the migration is restored when the database is opened again
	db.Close()
	db = database.NewDBManager(cfg)
	n, ok = NewDatabase(db).MigrationStatus()
	assert.True(t, ok)
	assert.Equal(t, uint64(100), n)
	assert.Equal(t, []byte{2}, NewDatabase(db).ReadCode(h2))

	// the migrating tables replace the state tables
	waitRemoved(t, NewDatabase(db).FinishMigration(true))
	_, ok = NewDatabase(db).MigrationStatus()
	assert.False(t, ok)
	assert.Nil(t, NewDatabase(db).ReadCode(h1), "written before the migration and not copied")
	assert.Equal(t, []byte{2}, NewDatabase(db).ReadCode(h2))
	node, _ = NewDatabase(db).ReadTrieNode(h2.ExtendZero())
	assert.Equal(t, []byte{2}, node)

	// a failed migration drops the migrating tables
	require.NoError(t, NewDatabase(db).StartMigration(200))
	NewDatabase(db).WriteCode(h3, []byte{3})
	waitRemoved(t, NewDatabase(db).FinishMigration(false))
	assert.Equal(t, []byte{3}, NewDatabase(db).ReadCode(h3), "the state tables keep their data")
	assert.Equal(t, []byte{2}, NewDatabase(db).ReadCode(h2))
}

func TestMigration_SingleDB(t *testing.T) {
	db := database.NewDBManager(&database.DBConfig{Dir: t.TempDir(), DBType: database.LevelDB, SingleDB: true})
	defer db.Close()
	assert.Error(t, NewDatabase(db).StartMigration(100), "a single DB does not migrate")
	_, ok := NewDatabase(db).MigrationStatus()
	assert.False(t, ok)
}
