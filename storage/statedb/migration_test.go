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

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/log"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
)

// TestPreimage tests read/write operations of preimages.
func TestPreimage(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	hash1, hash2 := common.HexToHash("1341655"), common.HexToHash("1343a3f")
	for _, dbm := range schemaDBs {
		assert.Nil(t, nil, readPreimage(dbm, hash1))

		preimages1 := map[common.Hash][]byte{hash1: hash2[:], hash2: hash1[:]}
		writePreimages(dbm, 20190815, preimages1)

		assert.Equal(t, hash2[:], readPreimage(dbm, hash1))
		assert.Equal(t, hash1[:], readPreimage(dbm, hash2))

		preimages2 := map[common.Hash][]byte{hash1: hash1[:], hash2: hash2[:]}
		writePreimages(dbm, 20190815, preimages2)

		assert.Equal(t, hash1[:], readPreimage(dbm, hash1))
		assert.Equal(t, hash2[:], readPreimage(dbm, hash2))
	}
}

// TestMigrationStatus tests that the state trie migration status is kept on
// disk, read back when the database is opened again, and that a migration is
// not started while another one runs.
func TestMigrationStatus(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	dir := t.TempDir()
	dbc := &database.DBConfig{Dir: dir, DBType: database.LevelDB}
	dbm := database.NewDBManager(dbc)
	db := NewDatabase(dbm)
	assert.False(t, db.InMigration())

	assert.NoError(t, db.CreateMigrationDBAndSetStatus(12345))
	assert.True(t, db.InMigration())
	assert.Equal(t, uint64(12345), db.MigrationBlockNumber())
	assert.Equal(t, uint64(12345), readMigrationStatus(dbm))

	// a migration is not started while another one runs
	assert.Error(t, db.CreateMigrationDBAndSetStatus(23456))
	assert.Equal(t, uint64(12345), db.MigrationBlockNumber())

	// the status is read back when the database is opened again
	dbm.Close()
	dbm = database.NewDBManager(dbc)
	db = NewDatabase(dbm)
	assert.True(t, db.InMigration())
	assert.Equal(t, uint64(12345), db.MigrationBlockNumber())

	<-db.FinishStateMigration(false)
	assert.False(t, db.InMigration())
	assert.Equal(t, uint64(0), readMigrationStatus(dbm))
	dbm.Close()
}
