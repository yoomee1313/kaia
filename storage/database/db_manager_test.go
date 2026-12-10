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

// TestDBManager_TrieNodesTable tests read and write operations of the trie nodes table.
func TestDBManager_TrieNodesTable(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	var (
		key1  = hash1[:]               // a legacy 32-byte key
		key2  = hash2.Extend().Bytes() // an extended key
		node1 = hash1[:]
		node2 = hash2[:]
	)
	for _, dbm := range dbManagers {
		nodes := dbm.Table(TrieNodes)
		get := func(db *Table, key []byte) []byte { v, _ := db.Get(key); return v }
		has := func(key []byte) bool { ok, _ := nodes.Has(key); return ok }

		assert.Nil(t, get(nodes, key1))
		assert.False(t, has(key1))

		batch := NewTablesBatch(nodes)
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

// TestMigrationTables tests that every table of the state trie directory has a
// table with the same keys in the state trie migration directory, which replaces
// it.
func TestMigrationTables(t *testing.T) {
	keysIn := func(dir DBEntryType) (keys [][2]string) {
		for _, row := range tables {
			if row.dir == dir {
				keys = append(keys, [2]string{row.prefix, row.suffix})
			}
		}
		return keys
	}
	assert.ElementsMatch(t, keysIn(StateTrieDB), keysIn(StateTrieMigrationDB))
}

func TestDatabaseManager_ReplaceAndDropDir(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	dirKey := func(et DBEntryType) []byte {
		return append([]byte("databaseDirectory"), common.Int64ToByteBigEndian(uint64(et))...)
	}
	for i, dbm := range dbManagers {
		dirs := dbm.(Dirs)
		if dbm.GetDBConfig().SingleDB {
			assert.Error(t, dirs.DropDir(StateTrieMigrationDB), "single DB does not migrate")
			assert.Error(t, dirs.ReplaceDir(StateTrieDB, StateTrieMigrationDB), "single DB does not migrate")
			continue
		}
		if dbConfigs[i].DBType == MemoryDB {
			continue
		}
		misc := dbm.(*databaseManager).getDatabase(MiscDB)
		node := func(id TableID, key []byte) []byte { v, _ := dbm.Table(id).Get(key); return v }
		stateDirs := func() []string { return getFilesInDir(t, dbm.GetDBConfig().Dir, "statetrie") }
		// a read of the migrating tables may have opened the migration directory
		require.NoError(t, dirs.DropDir(StateTrieMigrationDB))
		waitOldDBRemoved(t, dbm)
		initialDirNames := stateDirs()
		require.Equal(t, 1, len(initialDirNames))

		// other directories are refused
		assert.Error(t, dirs.DropDir(StateTrieDB))
		assert.Error(t, dirs.DropDir(BodyDB))
		assert.Error(t, dirs.ReplaceDir(StateTrieMigrationDB, StateTrieDB))
		assert.Error(t, dirs.ReplaceDir(StateTrieDB, StateTrieMigrationDB), "no migration directory yet")

		// the migration directory is opened on its first use
		require.NoError(t, dbm.Table(TrieNodes).Put(hash1[:], []byte{1}))
		require.NoError(t, dbm.Table(MigratingTrieNodes).Put(hash2[:], []byte{2}))
		assert.Equal(t, 2, len(stateDirs()))

		// DropDir drops the migration directory
		require.NoError(t, dirs.DropDir(StateTrieMigrationDB))
		waitOldDBRemoved(t, dbm)
		assert.Equal(t, initialDirNames, stateDirs())
		assert.Nil(t, node(MigratingTrieNodes, hash2[:]))
		assert.Equal(t, []byte{1}, node(TrieNodes, hash1[:]))

		// ReplaceDir makes the migration directory the state trie directory
		require.NoError(t, dbm.Table(MigratingTrieNodes).Put(hash2[:], []byte{2}))
		migrationDir, err := misc.Get(dirKey(StateTrieMigrationDB))
		require.NoError(t, err)
		require.NoError(t, dirs.ReplaceDir(StateTrieDB, StateTrieMigrationDB))
		waitOldDBRemoved(t, dbm)
		assert.Equal(t, []string{string(migrationDir)}, stateDirs())
		stateDir, err := misc.Get(dirKey(StateTrieDB))
		require.NoError(t, err)
		assert.Equal(t, migrationDir, stateDir)
		assert.Equal(t, []byte{2}, node(TrieNodes, hash2[:]))
		assert.Nil(t, node(TrieNodes, hash1[:]), "the old data is dropped")
		assert.Nil(t, node(MigratingTrieNodes, hash2[:]), "the migrating tables are empty")
	}
}

// waitOldDBRemoved waits until dbm has removed the database dropped last.
func waitOldDBRemoved(t *testing.T, dbm DBManager) {
	require.Eventually(t, func() bool { return dbm.(*databaseManager).getMigrationOldDBPath() == "" },
		5*time.Second, 5*time.Millisecond, "takes too long for a DB to be removed")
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

// The old database is removed in the background, so the DB manager can be closed
// before it finishes. It must not crash the process in that case.
func TestDatabaseManager_RemoveOldDBAfterClose(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	dir := t.TempDir()
	dbm := NewDBManager(&DBConfig{Dir: dir, DBType: LevelDB, NumStateTrieShards: 4})

	oldDBPath := filepath.Join(dir, "statetrie_old")
	assert.NoError(t, os.MkdirAll(oldDBPath, 0o755))

	dbm.Close()
	dbm.(*databaseManager).removeOldDB(oldDBPath)
	assert.NoDirExists(t, oldDBPath)
}

// TestDatabaseManager_RemoveOldDBOnOpen tests that an old database left on disk
// is removed when the database is opened again, unless it is in use.
func TestDatabaseManager_RemoveOldDBOnOpen(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	cfg := &DBConfig{Dir: t.TempDir(), DBType: LevelDB, NumStateTrieShards: 1}
	reopenWithOldDB := func(path string) DBManager {
		dbm := NewDBManager(cfg)
		dbm.(*databaseManager).setMigrationOldDBPath(path)
		dbm.Close()
		return NewDBManager(cfg)
	}

	left := filepath.Join(cfg.Dir, "statetrie_old")
	require.NoError(t, os.MkdirAll(left, 0o755))
	dbm := reopenWithOldDB(left)
	waitOldDBRemoved(t, dbm)
	assert.NoDirExists(t, left)
	require.NoError(t, dbm.Table(TrieNodes).Put(hash1[:], []byte{1}))
	dbm.Close()

	dbm = reopenWithOldDB(filepath.Join(cfg.Dir, "statetrie"))
	defer dbm.Close()
	waitOldDBRemoved(t, dbm)
	assert.DirExists(t, filepath.Join(cfg.Dir, "statetrie"), "the directory in use was removed")
	v, err := dbm.Table(TrieNodes).Get(hash1[:])
	require.NoError(t, err)
	assert.Equal(t, []byte{1}, v)
}
