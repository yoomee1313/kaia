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
	"fmt"
	"os"
	"testing"
	"time"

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

	schemaHash1 = common.HexToHash("1341655") // 20190805 in hexadecimal
	schemaHash2 = common.HexToHash("1343A3F") // 20199999 in hexadecimal
	schemaHash3 = common.HexToHash("BC614E")  // 12345678 in hexadecimal
	schemaHash4 = common.HexToHash("5397FB1") // 87654321 in hexadecimal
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

// TestDBManager_TrieNode tests read and write operations of state trie nodes.
func TestDBManager_TrieNode(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	var (
		key1  = schemaHash1.ExtendZero()
		key2  = schemaHash2.Extend()
		node1 = schemaHash1[:]
		node2 = schemaHash2[:]
	)
	for _, dbm := range schemaDBs {
		cachedNode, _ := readTrieNode(dbm, key1)
		assert.Nil(t, cachedNode)
		hasStateTrieNode, _ := hasTrieNode(dbm, key1)
		assert.False(t, hasStateTrieNode)

		batch := NewBatch(dbm)
		putTrieNodeToBatch(dbm, batch, key1, node2)
		if _, err := database.WriteBatches(batch); err != nil {
			t.Fatal("Failed writing batch", "err", err)
		}

		cachedNode, _ = readTrieNode(dbm, key1)
		assert.Equal(t, node2, cachedNode)

		putTrieNodeToBatch(dbm, batch, key1, node1)
		if _, err := database.WriteBatches(batch); err != nil {
			t.Fatal("Failed writing batch", "err", err)
		}

		cachedNode, _ = readTrieNode(dbm, key1)
		assert.Equal(t, node1, cachedNode)

		hasStateTrieNode, _ = hasTrieNode(dbm, key1)
		assert.True(t, hasStateTrieNode)

		if dbm.GetDBConfig().SingleDB {
			continue
		}
		err := NewDatabase(dbm).CreateMigrationDBAndSetStatus(123)
		assert.NoError(t, err)

		cachedNode, _ = readTrieNode(dbm, key1)
		oldCachedNode, _ := readTrieNodeFromOld(dbm, key1)
		assert.Equal(t, node1, cachedNode)
		assert.Equal(t, node1, oldCachedNode)

		hasStateTrieNode, _ = hasTrieNode(dbm, key1)
		hasOldStateTrieNode, _ := hasTrieNodeFromOld(dbm, key1)
		assert.True(t, hasStateTrieNode)
		assert.True(t, hasOldStateTrieNode)

		batch = NewBatch(dbm)
		putTrieNodeToBatch(dbm, batch, key2, node2)
		if _, err := database.WriteBatches(batch); err != nil {
			t.Fatal("Failed writing batch", "err", err)
		}

		cachedNode, _ = readTrieNode(dbm, key2)
		oldCachedNode, _ = readTrieNodeFromOld(dbm, key2)
		assert.Equal(t, node2, cachedNode)
		assert.Equal(t, node2, oldCachedNode)

		hasStateTrieNode, _ = hasTrieNode(dbm, key2)
		hasOldStateTrieNode, _ = hasTrieNodeFromOld(dbm, key2)
		assert.True(t, hasStateTrieNode)
		assert.True(t, hasOldStateTrieNode)

		NewDatabase(dbm).FinishStateMigration(true)
	}
}

func TestDBManager_PruningMarks(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		if dbm.Table(database.MiscDB).Type() == database.BadgerDB {
			continue // badgerDB doesn't support NewIterator, so cannot test ReadPruningMarks.
		}

		assert.False(t, readPruningEnabled(dbm))
		writePruningEnabled(dbm)
		assert.True(t, readPruningEnabled(dbm))
		deletePruningEnabled(dbm)
		assert.False(t, readPruningEnabled(dbm))

		var (
			node1 = schemaHash1.Extend()
			node2 = schemaHash2.Extend()
			node3 = schemaHash3.Extend()
			node4 = schemaHash4.Extend()
			value = []byte("value")
		)

		writeTrieNode(dbm, node1, value)
		writeTrieNode(dbm, node2, value)
		writeTrieNode(dbm, node3, value)
		writeTrieNode(dbm, node4, value)
		writePruningMarks(dbm, []PruningMark{
			{Number: 100, Hash: node1}, {Number: 200, Hash: node2}, {Number: 300, Hash: node3}, {Number: 400, Hash: node4},
		})

		marks := readPruningMarks(dbm, 300, 0)
		assert.Equal(t, []PruningMark{{Number: 300, Hash: node3}, {Number: 400, Hash: node4}}, marks)
		marks = readPruningMarks(dbm, 0, 300)
		assert.Equal(t, []PruningMark{{Number: 100, Hash: node1}, {Number: 200, Hash: node2}}, marks)

		pruneTrieNodes(dbm, marks) // delete node1, node2
		has := func(hash common.ExtHash) bool { ok, _ := hasTrieNode(dbm, hash); return ok }
		assert.False(t, has(node1))
		assert.False(t, has(node2))
		assert.True(t, has(node3))
		assert.True(t, has(node4))

		deletePruningMarks(dbm, marks)
		marks = readPruningMarks(dbm, 0, 0)
		assert.Equal(t, []PruningMark{{Number: 300, Hash: node3}, {Number: 400, Hash: node4}}, marks)
	}
}

func TestDBManager_WriteCode(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for i, dbm := range schemaDBs {
		if dbm.GetDBConfig().SingleDB || schemaDBConfigs[i].DBType == database.MemoryDB {
			continue
		}
		db := NewDatabase(dbm)

		// write code before statedb migration
		hash1, data1 := schemaGenRandomData()
		db.WriteCode(hash1, data1)

		ret1 := db.ReadCode(hash1)
		assert.Equal(t, data1, ret1)

		// start migration
		assert.NoError(t, db.CreateMigrationDBAndSetStatus(uint64(i+100)))

		// write code while statedb migration
		hash2, data2 := schemaGenRandomData()
		db.WriteCode(hash2, data2)

		ret1 = db.ReadCode(hash1)
		assert.Equal(t, data1, ret1)
		ret2 := db.ReadCode(hash2)
		assert.Equal(t, data2, ret2)

		// finished migration
		errCh := db.FinishStateMigration(true)
		select {
		case <-errCh:
		case <-time.NewTicker(1 * time.Second).C:
			t.Fatalf("takes too much time to delete original db")
		}

		// write code after statedb migration
		hash3, data3 := schemaGenRandomData()
		db.WriteCode(hash3, data3)

		ret1 = db.ReadCode(hash1)
		assert.Nil(t, ret1) // returns nil after removing original db
		ret2 = db.ReadCode(hash2)
		assert.Equal(t, data2, ret2)
		ret3 := db.ReadCode(hash3)
		assert.Equal(t, data3, ret3)
	}
}
