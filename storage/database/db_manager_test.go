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

package database

import (
	"crypto/ecdsa"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	dbManagers  []DBManager
	dbConfigs   = make([]*DBConfig, 0, len(baseConfigs)*3)
	baseConfigs = []*DBConfig{
		{DBType: LevelDB, SingleDB: false, NumStateTrieShards: 1, ParallelDBWrite: false},
		{DBType: LevelDB, SingleDB: false, NumStateTrieShards: 1, ParallelDBWrite: true},
		{DBType: LevelDB, SingleDB: false, NumStateTrieShards: 4, ParallelDBWrite: false},
		{DBType: LevelDB, SingleDB: false, NumStateTrieShards: 4, ParallelDBWrite: true},

		{DBType: LevelDB, SingleDB: true, NumStateTrieShards: 1, ParallelDBWrite: false},
		{DBType: LevelDB, SingleDB: true, NumStateTrieShards: 1, ParallelDBWrite: true},
		{DBType: LevelDB, SingleDB: true, NumStateTrieShards: 4, ParallelDBWrite: false},
		{DBType: LevelDB, SingleDB: true, NumStateTrieShards: 4, ParallelDBWrite: true},

		{DBType: PebbleDB, SingleDB: false, NumStateTrieShards: 1, ParallelDBWrite: false},
		{DBType: PebbleDB, SingleDB: false, NumStateTrieShards: 1, ParallelDBWrite: true},
		{DBType: PebbleDB, SingleDB: false, NumStateTrieShards: 4, ParallelDBWrite: false},
		{DBType: PebbleDB, SingleDB: false, NumStateTrieShards: 4, ParallelDBWrite: true},

		{DBType: PebbleDB, SingleDB: true, NumStateTrieShards: 1, ParallelDBWrite: false},
		{DBType: PebbleDB, SingleDB: true, NumStateTrieShards: 1, ParallelDBWrite: true},
		{DBType: PebbleDB, SingleDB: true, NumStateTrieShards: 4, ParallelDBWrite: false},
		{DBType: PebbleDB, SingleDB: true, NumStateTrieShards: 4, ParallelDBWrite: true},
	}
)

var (
	hash1 = common.HexToHash("1341655") // 20190805 in hexadecimal
	hash2 = common.HexToHash("1343A3F") // 20199999 in hexadecimal
)

var (
	key    *ecdsa.PrivateKey
	addr   common.Address
	signer types.Signer
)

var addRocksDB = false

func init() {
	GetOpenFilesLimit()

	key, _ = crypto.GenerateKey()
	addr = crypto.PubkeyToAddress(key.PublicKey)
	signer = types.LatestSignerForChainID(big.NewInt(18))

	for _, bc := range baseConfigs {
		badgerConfig := *bc
		badgerConfig.DBType = BadgerDB
		memoryConfig := *bc
		memoryConfig.DBType = MemoryDB
		rockdbConfig := *bc
		rockdbConfig.DBType = RocksDB

		dbConfigs = append(dbConfigs, bc)
		dbConfigs = append(dbConfigs, &badgerConfig)
		dbConfigs = append(dbConfigs, &memoryConfig)
		if addRocksDB {
			dbConfigs = append(dbConfigs, &rockdbConfig)
		}
	}

	dbManagers = createDBManagers(dbConfigs)
}

// createDBManagers generates a list of DBManagers to test various combinations of DBConfig.
func createDBManagers(configs []*DBConfig) []DBManager {
	dbManagers := make([]DBManager, 0, len(configs))

	for i, c := range configs {
		c.Dir, _ = os.MkdirTemp(os.TempDir(), fmt.Sprintf("test-db-manager-%v", i))
		dbManagers = append(dbManagers, NewDBManager(c))
	}

	return dbManagers
}

// TestDBManager_IsParallelDBWrite compares the return value of IsParallelDBWrite with the value in the config.
func TestDBManager_IsParallelDBWrite(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for i, dbm := range dbManagers {
		c := dbConfigs[i]
		assert.Equal(t, c.ParallelDBWrite, dbm.IsParallelDBWrite())
	}
}

// TestDBManager_TrieNode tests read and write operations of state trie nodes.
func TestDBManager_TrieNode(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	var (
		key1  = hash1[:]               // a legacy 32-byte key
		key2  = hash2.Extend().Bytes() // an extended key
		node1 = hash1[:]
		node2 = hash2[:]
	)
	for _, dbm := range dbManagers {
		nodes := dbm.Table(TrieNodes)
		get := func(db Database, key []byte) []byte { v, _ := db.Get(key); return v }
		has := func(key []byte) bool { ok, _ := nodes.Has(key); return ok }

		assert.Nil(t, get(nodes, key1))
		assert.False(t, has(key1))

		batch := dbm.NewTablesBatch(TrieNodes)
		require.NoError(t, batch.Table(TrieNodes).Put(key1, node2))
		require.NoError(t, batch.Write())
		assert.Equal(t, node2, get(nodes, key1))

		batch.Reset()
		require.NoError(t, batch.Table(TrieNodes).Put(key1, node1))
		require.NoError(t, batch.Write())
		assert.Equal(t, node1, get(nodes, key1))
		assert.True(t, has(key1))

		if dbm.IsSingle() {
			continue
		}
		require.NoError(t, dbm.CreateMigrationDBAndSetStatus(123))

		// during the migration, writes go to both databases
		assert.Equal(t, node1, get(nodes, key1))
		assert.Equal(t, node1, get(dbm.MigrationSourceTable(TrieNodes), key1))
		assert.True(t, has(key1))

		batch = dbm.NewTablesBatch(TrieNodes)
		require.NoError(t, batch.Table(TrieNodes).Put(key2, node2))
		require.NoError(t, batch.Write())
		assert.Equal(t, node2, get(nodes, key2))
		assert.Equal(t, node2, get(dbm.MigrationSourceTable(TrieNodes), key2))
		assert.True(t, has(key2))

		dbm.FinishStateMigration(true)
	}
}

// TestDBManager_Preimage tests read/write operations of preimages.
func TestDBManager_Governance(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	// TODO-Kaia-Database Implement this!
}

func TestDatabaseManager_CreateMigrationDBAndSetStatus(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for i, dbm := range dbManagers {
		if dbConfigs[i].DBType == MemoryDB {
			continue
		}

		// check if migration fails on single DB
		if dbm.IsSingle() {
			migrationBlockNum := uint64(12345)

			// check if not in migration
			assert.False(t, dbManagers[i].InMigration(), "migration status should be not set before testing")

			// check if create migration fails
			err := dbm.CreateMigrationDBAndSetStatus(migrationBlockNum)
			assert.Error(t, err, "error expected on single DB") // expect error

			continue
		}

		// check if migration fails when in migration
		{
			migrationBlockNum := uint64(34567)

			// check if not in migration
			assert.False(t, dbManagers[i].InMigration(), "migration status should be not set before testing")

			// set migration status
			dbm.(*databaseManager).setStateTrieMigrationStatus(migrationBlockNum)
			assert.True(t, dbManagers[i].InMigration())

			// check if create migration fails
			err := dbm.CreateMigrationDBAndSetStatus(migrationBlockNum)
			assert.Error(t, err, "error expected when in migration state") // expect error

			// reset migration status for next test
			dbm.(*databaseManager).setStateTrieMigrationStatus(0)
		}

		// check if CreateMigrationDBAndSetStatus works as expected
		{
			migrationBlockNum := uint64(56789)

			// check if not in migration state
			assert.False(t, dbManagers[i].InMigration(), "migration status should be not set before testing")

			err := dbm.CreateMigrationDBAndSetStatus(migrationBlockNum)
			assert.NoError(t, err)

			// check if in migration state
			assert.True(t, dbm.InMigration())

			// check migration DB path in MiscDB
			migrationDBPathKey := append([]byte("databaseDirectory"), common.Int64ToByteBigEndian(uint64(StateTrieMigrationDB))...)
			fetchedMigrationPath, err := dbm.(*databaseManager).getDatabase(MiscDB).Get(migrationDBPathKey)
			assert.NoError(t, err)
			expectedMigrationPath := "statetrie_migrated_" + strconv.FormatUint(migrationBlockNum, 10)
			assert.Equal(t, expectedMigrationPath, string(fetchedMigrationPath))

			// check block number in MiscDB
			fetchedBlockNum, err := dbm.(*databaseManager).getDatabase(MiscDB).Get([]byte("migrationStatus"))
			assert.NoError(t, err)
			assert.Equal(t, common.Int64ToByteBigEndian(migrationBlockNum), fetchedBlockNum)

			// reset migration status for next test
			dbm.FinishStateMigration(false) // migration fail
		}
	}
}

func TestDatabaseManager_FinishStateMigration(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for i, dbm := range dbManagers {
		if dbm.IsSingle() || dbConfigs[i].DBType == MemoryDB {
			continue
		}

		migrationBlockNum := uint64(12345)
		migrationBlockNum2 := uint64(23456)

		// check status in miscDB on state migration failure
		{
			// check if not in migration state
			assert.False(t, dbManagers[i].InMigration(), "migration status should be not set before testing")
			// fetch state trie db name before migration
			initialDirNames := getFilesInDir(t, dbm.GetDBConfig().Dir, "statetrie")
			assert.Equal(t, 1, len(initialDirNames), "migration status should be not set before testing")

			// finish migration with failure
			err := dbm.CreateMigrationDBAndSetStatus(migrationBlockNum)
			assert.NoError(t, err)
			endCheck := dbm.FinishStateMigration(false) // migration fail
			select {
			case <-endCheck: // wait for removing DB
			case <-time.After(1 * time.Second):
				t.Log("Take too long for a DB to be removed")
				t.FailNow()
			}

			// check if in migration state
			assert.False(t, dbm.InMigration())

			// check if state DB Path is set to old DB in MiscDB
			statDBPathKey := append([]byte("databaseDirectory"), common.Int64ToByteBigEndian(uint64(StateTrieDB))...)
			fetchedStateDBPath, err := dbm.(*databaseManager).getDatabase(MiscDB).Get(statDBPathKey)
			assert.NoError(t, err)
			dirNames := getFilesInDir(t, dbm.GetDBConfig().Dir, "statetrie")
			assert.Equal(t, 1, len(dirNames)) // check if DB is removed
			assert.Equal(t, initialDirNames[0], string(fetchedStateDBPath), "old DB should remain")

			// check if migration DB Path is not set in MiscDB
			migrationDBPathKey := append([]byte("databaseDirectory"), common.Int64ToByteBigEndian(uint64(StateTrieMigrationDB))...)
			fetchedMigrationPath, err := dbm.(*databaseManager).getDatabase(MiscDB).Get(migrationDBPathKey)
			assert.NoError(t, err)
			assert.Equal(t, "", string(fetchedMigrationPath))

			// check if block number is not set in MiscDB
			fetchedBlockNum, err := dbm.(*databaseManager).getDatabase(MiscDB).Get([]byte("migrationStatus"))
			assert.NoError(t, err)
			assert.Equal(t, common.Int64ToByteBigEndian(0), fetchedBlockNum)
		}

		// check status in miscDB on successful state migration
		{
			// check if not in migration state
			assert.False(t, dbManagers[i].InMigration(), "migration status should be not set before testing")

			// finish migration successfully
			err := dbm.CreateMigrationDBAndSetStatus(migrationBlockNum2)
			assert.NoError(t, err)
			endCheck := dbm.FinishStateMigration(true) // migration succeed
			select {
			case <-endCheck: // wait for removing DB
			case <-time.After(1 * time.Second):
				t.Log("Take too long for a DB to be removed")
				t.FailNow()
			}

			// check if in migration state
			assert.False(t, dbm.InMigration())

			// check if state DB Path is set to new DB in MiscDB
			statDBPathKey := append([]byte("databaseDirectory"), common.Int64ToByteBigEndian(uint64(StateTrieDB))...)
			fetchedStateDBPath, err := dbm.(*databaseManager).getDatabase(MiscDB).Get(statDBPathKey)
			assert.NoError(t, err)
			dirNames := getFilesInDir(t, dbm.GetDBConfig().Dir, "statetrie")
			assert.Equal(t, 1, len(dirNames))                                                         // check if DB is removed
			expectedStateDBPath := "statetrie_migrated_" + strconv.FormatUint(migrationBlockNum2, 10) // new DB format
			assert.Equal(t, expectedStateDBPath, string(fetchedStateDBPath), "new DB should remain")

			// check if migration DB Path is not set in MiscDB
			migrationDBPathKey := append([]byte("databaseDirectory"), common.Int64ToByteBigEndian(uint64(StateTrieMigrationDB))...)
			fetchedMigrationPath, err := dbm.(*databaseManager).getDatabase(MiscDB).Get(migrationDBPathKey)
			assert.NoError(t, err)
			assert.Equal(t, "", string(fetchedMigrationPath))

			// check if block number is not set in MiscDB
			fetchedBlockNum, err := dbm.(*databaseManager).getDatabase(MiscDB).Get([]byte("migrationStatus"))
			assert.NoError(t, err)
			assert.Equal(t, common.Int64ToByteBigEndian(0), fetchedBlockNum)
		}
	}
}

// While state trie migration, directory should be created with expected name
func TestDBManager_StateMigrationDBPath(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for i, dbm := range dbManagers {
		if dbm.IsSingle() || dbConfigs[i].DBType == MemoryDB {
			continue
		}

		// check directory creation on successful migration
		{
			migrationBlockNum := uint64(12345)
			NewMigrationPath := dbBaseDirs[StateTrieMigrationDB] + "_" + strconv.FormatUint(migrationBlockNum, 10)

			// check if there is only one state trie db before migration
			initialDirNames := getFilesInDir(t, dbm.GetDBConfig().Dir, "statetrie")
			assert.Equal(t, 1, len(initialDirNames), "migration status should be not set before testing")

			// check if new db is created
			err := dbm.CreateMigrationDBAndSetStatus(migrationBlockNum)
			assert.NoError(t, err)
			dirNames := getFilesInDir(t, dbm.GetDBConfig().Dir, "statetrie")
			assert.Equal(t, 2, len(dirNames))
			assert.True(t, dirNames[0] == NewMigrationPath || dirNames[1] == NewMigrationPath)

			// check if old db is deleted on migration success
			endCheck := dbm.FinishStateMigration(true) // migration succeed
			select {
			case <-endCheck: // wait for removing DB
			case <-time.After(1 * time.Second):
				t.Log("Take too long for a DB to be removed")
				t.FailNow()
			}

			newDirNames := getFilesInDir(t, dbm.GetDBConfig().Dir, "statetrie")
			assert.Equal(t, 1, len(newDirNames)) // check if DB is removed
			assert.Equal(t, NewMigrationPath, newDirNames[0], "new DB should remain")
		}

		// check directory creation on failed migration
		{
			migrationBlockNum := uint64(54321)
			NewMigrationPath := dbBaseDirs[StateTrieMigrationDB] + "_" + strconv.FormatUint(migrationBlockNum, 10)

			// check if there is only one state trie db before migration
			initialDirNames := getFilesInDir(t, dbm.GetDBConfig().Dir, "statetrie")
			assert.Equal(t, 1, len(initialDirNames), "migration status should be not set before testing")

			// check if new db is created
			err := dbm.CreateMigrationDBAndSetStatus(migrationBlockNum)
			assert.NoError(t, err)
			dirNames := getFilesInDir(t, dbm.GetDBConfig().Dir, "statetrie")
			assert.Equal(t, 2, len(dirNames))

			assert.True(t, dirNames[0] == NewMigrationPath || dirNames[1] == NewMigrationPath)

			// check if new db is deleted on migration fail
			endCheck := dbm.FinishStateMigration(false) // migration fail
			select {
			case <-endCheck: // wait for removing DB
			case <-time.After(1 * time.Second):
				t.Log("Take too long for a DB to be removed")
				t.FailNow()
			}

			newDirNames := getFilesInDir(t, dbm.GetDBConfig().Dir, dbm.(*databaseManager).getDBDir(StateTrieDB))
			assert.Equal(t, 1, len(newDirNames)) // check if DB is removed
			assert.Equal(t, initialDirNames[0], newDirNames[0], "old DB should remain")
		}
	}
}

// getFilesInDir returns all file names containing the substring in the directory
func getFilesInDir(t *testing.T, dirPath string, substr string) []string {
	files, err := os.ReadDir(dirPath)
	assert.NoError(t, err)

	var dirNames []string
	for _, f := range files {
		if strings.Contains(f.Name(), substr) {
			dirNames = append(dirNames, f.Name())
		}
	}

	return dirNames
}

func TestDBManager_WriteCode(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for i, dbm := range dbManagers {
		if dbm.IsSingle() || dbConfigs[i].DBType == MemoryDB {
			continue
		}
		codes := dbm.Table(Codes)
		get := func(hash common.Hash) []byte { v, _ := codes.Get(hash[:]); return v }

		// write code before statedb migration
		hash1, data1 := genRandomData()
		require.NoError(t, codes.Put(hash1[:], data1))
		assert.Equal(t, data1, get(hash1))

		// start migration
		assert.NoError(t, dbm.CreateMigrationDBAndSetStatus(uint64(i+100)))

		// write code while statedb migration
		hash2, data2 := genRandomData()
		require.NoError(t, codes.Put(hash2[:], data2))
		assert.Equal(t, data1, get(hash1))
		assert.Equal(t, data2, get(hash2))

		// finished migration
		errCh := dbm.FinishStateMigration(true)
		select {
		case <-errCh:
		case <-time.NewTicker(1 * time.Second).C:
			t.Fatalf("takes too much time to delete original db")
		}

		// write code after statedb migration
		hash3, data3 := genRandomData()
		require.NoError(t, codes.Put(hash3[:], data3))
		assert.Nil(t, get(hash1)) // returns nil after removing original db
		assert.Equal(t, data2, get(hash2))
		assert.Equal(t, data3, get(hash3))
	}
}

// RemoveOldDB runs in the background, so the DB manager can be closed before it finishes.
// It must not crash the process in that case.
func TestDatabaseManager_RemoveOldDBAfterClose(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	dir := t.TempDir()
	dbm := NewDBManager(&DBConfig{Dir: dir, DBType: LevelDB, NumStateTrieShards: 4})

	oldDBPath := filepath.Join(dir, "statetrie_old")
	assert.NoError(t, os.MkdirAll(oldDBPath, 0o755))

	dbm.Close()

	endCheck := make(chan struct{})
	go dbm.RemoveOldDB(oldDBPath, endCheck)
	select {
	case <-endCheck:
	case <-time.After(1 * time.Second):
		t.Fatal("takes too much time to delete old db")
	}

	_, err := os.Stat(oldDBPath)
	assert.True(t, os.IsNotExist(err))
}

func genRandomData() (common.Hash, []byte) {
	rb := common.MakeRandomBytes(common.HashLength)
	hash := common.BytesToHash(rb)
	data := common.MakeRandomBytes(100)
	return hash, data
}
