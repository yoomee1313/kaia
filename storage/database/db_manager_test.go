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

		require.NoError(t, nodes.Put(key2, node2))
		assert.Equal(t, node2, get(nodes, key2))
	}
}

// TestDBManager_Preimage tests read/write operations of preimages.
func TestDBManager_Governance(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	// TODO-Kaia-Database Implement this!
}

var (
	stateTrieTables = []TableID{TrieNodes, Codes, LegacyCodes, Preimages}
	migratingTables = []TableID{MigratingTrieNodes, MigratingCodes, MigratingLegacyCodes, MigratingPreimages}
)

func TestDatabaseManager_ReplaceAndTruncate(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	wait := func(done chan struct{}) {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("takes too long for a DB to be removed")
		}
	}
	dirKey := func(et DBEntryType) []byte {
		return append([]byte("databaseDirectory"), common.Int64ToByteBigEndian(uint64(et))...)
	}
	for i, dbm := range dbManagers {
		if dbm.IsSingle() {
			_, err := dbm.Truncate(migratingTables...)
			assert.Error(t, err, "single DB does not migrate")
			_, err = dbm.Replace(stateTrieTables, migratingTables)
			assert.Error(t, err, "single DB does not migrate")
			continue
		}
		if dbConfigs[i].DBType == MemoryDB {
			continue
		}
		misc := dbm.(*databaseManager).getDatabase(MiscDB)
		node := func(id TableID, key []byte) []byte { v, _ := dbm.Table(id).Get(key); return v }
		initialDirNames := getFilesInDir(t, dbm.GetDBConfig().Dir, "statetrie")
		require.Equal(t, 1, len(initialDirNames))

		// tables of other directories are refused
		_, err := dbm.Truncate(stateTrieTables...)
		assert.Error(t, err)
		_, err = dbm.Replace(migratingTables, stateTrieTables)
		assert.Error(t, err)
		_, err = dbm.Replace(stateTrieTables[:1], migratingTables[:1])
		assert.Error(t, err, "not all the tables of the directory")

		// the migration directory is opened on its first use
		require.NoError(t, dbm.Table(TrieNodes).Put(hash1[:], []byte{1}))
		require.NoError(t, dbm.Table(MigratingTrieNodes).Put(hash2[:], []byte{2}))
		assert.Equal(t, 2, len(getFilesInDir(t, dbm.GetDBConfig().Dir, "statetrie")))
		migrationDir, err := misc.Get(dirKey(StateTrieMigrationDB))
		require.NoError(t, err)

		// Truncate drops the migration directory
		done, err := dbm.Truncate(migratingTables...)
		require.NoError(t, err)
		wait(done)
		assert.Equal(t, initialDirNames, getFilesInDir(t, dbm.GetDBConfig().Dir, "statetrie"))
		assert.Nil(t, node(MigratingTrieNodes, hash2[:]))
		assert.Equal(t, []byte{1}, node(TrieNodes, hash1[:]))

		// Replace makes the migration directory the state trie directory
		require.NoError(t, dbm.Table(MigratingTrieNodes).Put(hash2[:], []byte{2}))
		migrationDir, err = misc.Get(dirKey(StateTrieMigrationDB))
		require.NoError(t, err)
		done, err = dbm.Replace(stateTrieTables, migratingTables)
		require.NoError(t, err)
		wait(done)
		assert.Equal(t, []string{string(migrationDir)}, getFilesInDir(t, dbm.GetDBConfig().Dir, "statetrie"))
		stateDir, err := misc.Get(dirKey(StateTrieDB))
		require.NoError(t, err)
		assert.Equal(t, migrationDir, stateDir)
		assert.Equal(t, []byte{2}, node(TrieNodes, hash2[:]))
		assert.Nil(t, node(TrieNodes, hash1[:]), "the old data is dropped")
		assert.Nil(t, node(MigratingTrieNodes, hash2[:]), "the migrating tables are empty")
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
	go dbm.(*databaseManager).removeOldDB(oldDBPath, endCheck)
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
