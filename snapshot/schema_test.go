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

package snapshot

import (
	"fmt"
	"os"
	"testing"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/log"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
)

// The tests below, moved from storage/database, run on databases of the types
// and layouts below.
var (
	schemaDBs       []database.DBManager
	schemaDBConfigs []*database.DBConfig
)

func init() {
	database.GetOpenFilesLimit()

	for _, dbType := range []database.DBType{database.LevelDB, database.PebbleDB, database.BadgerDB, database.MemoryDB} {
		for _, single := range []bool{false, true} {
			for _, shards := range []uint{1, 4} {
				for _, parallel := range []bool{false, true} {
					dir, _ := os.MkdirTemp(os.TempDir(), fmt.Sprintf("test-schema-%v", len(schemaDBs)))
					c := &database.DBConfig{Dir: dir, DBType: dbType, SingleDB: single, NumStateTrieShards: shards, ParallelDBWrite: parallel}
					schemaDBConfigs = append(schemaDBConfigs, c)
					schemaDBs = append(schemaDBs, database.NewDBManager(c))
				}
			}
		}
	}
}

func schemaGenRandomData() (common.Hash, []byte) {
	rb := common.MakeRandomBytes(common.HashLength)
	hash := common.BytesToHash(rb)
	data := common.MakeRandomBytes(100)
	return hash, data
}

func TestDBManager_WriteAndReadAccountSnapshot(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	var (
		hash     common.Hash
		expected []byte
		actual   []byte
	)

	for _, dbm := range schemaDBs {
		// read unknown key
		hash, _ = schemaGenRandomData()
		actual = readAccountSnapshot(dbm, hash)
		assert.Nil(t, actual)

		// write and read with empty hash
		_, expected = schemaGenRandomData()
		writeAccountSnapshot(dbm.Table(database.SnapshotDB), common.Hash{}, expected)
		actual = readAccountSnapshot(dbm, common.Hash{})
		assert.Equal(t, expected, actual)

		// write and read with empty data
		hash, _ = schemaGenRandomData()
		writeAccountSnapshot(dbm.Table(database.SnapshotDB), hash, []byte{})
		actual = readAccountSnapshot(dbm, hash)
		assert.Equal(t, []byte{}, actual)

		// write and read with random hash and data
		hash, expected = schemaGenRandomData()
		writeAccountSnapshot(dbm.Table(database.SnapshotDB), hash, expected)
		actual = readAccountSnapshot(dbm, hash)
		assert.Equal(t, expected, actual)
	}
}

func TestDBManager_DeleteAccountSnapshot(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	var (
		hash     common.Hash
		expected []byte
		actual   []byte
	)

	for _, dbm := range schemaDBs {
		// delete unknown key
		hash, _ = schemaGenRandomData()
		deleteAccountSnapshot(dbm.Table(database.SnapshotDB), hash)
		actual = readAccountSnapshot(dbm, hash)
		assert.Nil(t, actual)

		// delete empty hash
		_, expected = schemaGenRandomData()
		writeAccountSnapshot(dbm.Table(database.SnapshotDB), common.Hash{}, expected)
		deleteAccountSnapshot(dbm.Table(database.SnapshotDB), common.Hash{})
		actual = readAccountSnapshot(dbm, hash)
		assert.Nil(t, actual)

		// write and read with empty data
		hash, _ = schemaGenRandomData()
		writeAccountSnapshot(dbm.Table(database.SnapshotDB), hash, []byte{})
		deleteAccountSnapshot(dbm.Table(database.SnapshotDB), hash)
		actual = readAccountSnapshot(dbm, hash)
		assert.Nil(t, actual)

		// write and read with random hash and data
		hash, expected = schemaGenRandomData()
		writeAccountSnapshot(dbm.Table(database.SnapshotDB), hash, expected)
		deleteAccountSnapshot(dbm.Table(database.SnapshotDB), hash)
		actual = readAccountSnapshot(dbm, hash)
		assert.Nil(t, actual)
	}
}
