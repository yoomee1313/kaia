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
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	childHash     = common.HexToHash("1341655") // 20190805 in hexadecimal
	parentHash    = common.HexToHash("1343A3F") // 20199999 in hexadecimal
	childExtHash  = childHash.ExtendZero()
	parentExtHash = parentHash.ExtendZero()
)

// TestDatabase_OwnTables tests that a trie database opens only the tables of the
// state, and that the ones on the same disk database share its migration.
func TestDatabase_OwnTables(t *testing.T) {
	diskDB := database.NewMemoryDBManager()
	db := NewDatabase(diskDB, nil)
	assert.NotNil(t, db.table(database.TrieNodes))
	assert.Panics(t, func() { db.table(database.Headers) }, "a table of the chain data")
	assert.Same(t, db.migration, NewDatabase(diskDB, nil).migration)
	assert.Same(t, db.migration, db.Isolated().migration)
}

func TestDatabase_Reference(t *testing.T) {
	memDB := database.NewMemoryDBManager()
	db := NewDatabase(memDB, &Config{TrieNodeCacheConfig: &TrieNodeCacheConfig{CacheType: CacheTypeLocal, LocalCacheSizeMiB: 128}})

	assert.Equal(t, 1, len(db.nodes)) // {} : {}

	db.referenceChild(childExtHash, parentExtHash)
	assert.Equal(t, 1, len(db.nodes)) // {} : {}

	child := &cachedNode{}
	parent := &cachedNode{}
	db.nodes[childExtHash] = child
	db.nodes[parentExtHash] = parent

	// Call Reference after updating db.nodes
	db.referenceChild(childExtHash, parentExtHash)
	assert.Equal(t, 3, len(db.nodes))
	assert.Equal(t, uint64(1), child.parents)
	assert.Equal(t, uint64(1), parent.children[childExtHash])

	// Just calling Reference does not have effect
	db.referenceChild(childExtHash, parentExtHash)
	assert.Equal(t, 3, len(db.nodes))
	assert.Equal(t, uint64(1), child.parents)
	assert.Equal(t, uint64(1), parent.children[childExtHash])
}

func TestDatabase_DeReference(t *testing.T) {
	memDB := database.NewMemoryDBManager()
	db := NewDatabase(memDB, &Config{TrieNodeCacheConfig: &TrieNodeCacheConfig{CacheType: CacheTypeLocal, LocalCacheSizeMiB: 128}})
	assert.Equal(t, 1, len(db.nodes)) // {} : {}

	db.dereferenceRoot(parentHash)
	assert.Equal(t, 1, len(db.nodes)) // {} : {}
	assert.Equal(t, uint64(0), db.gcnodes)
	assert.Equal(t, common.StorageSize(0), db.gcsize)

	child := &cachedNode{}
	parent := &cachedNode{}
	db.nodes[childExtHash] = child
	db.nodes[parentExtHash] = parent

	db.referenceChild(childExtHash, parentExtHash)
	assert.Equal(t, 3, len(db.nodes))
	assert.Equal(t, uint64(1), child.parents)
	assert.Equal(t, uint64(1), parent.children[childExtHash])
	assert.Equal(t, uint64(0), db.gcnodes)
	assert.Equal(t, common.StorageSize(0), db.gcsize)

	db.dereferenceRoot(parentHash)
	assert.Equal(t, 1, len(db.nodes))
	assert.Equal(t, uint64(0), child.parents)
	assert.Equal(t, uint64(0), parent.children[childExtHash])
	assert.Equal(t, uint64(2), db.gcnodes)
	assert.Equal(t, common.StorageSize(64), db.gcsize)
}

func TestDatabase_Size(t *testing.T) {
	memDB := database.NewMemoryDBManager()
	db := NewDatabase(memDB, &Config{TrieNodeCacheConfig: &TrieNodeCacheConfig{CacheType: CacheTypeLocal, LocalCacheSizeMiB: 128}})

	totalMemorySize, _, preimagesSize := db.Size()
	assert.Equal(t, common.StorageSize(0), totalMemorySize)
	assert.Equal(t, common.StorageSize(0), preimagesSize)

	child := &cachedNode{}
	parent := &cachedNode{}
	db.nodes[childExtHash] = child
	db.nodes[parentExtHash] = parent

	db.referenceChild(childExtHash, parentExtHash)

	totalMemorySize, _, preimagesSize = db.Size()
	assert.Equal(t, common.StorageSize(128), totalMemorySize)
	assert.Equal(t, common.StorageSize(0), preimagesSize)

	db.preimagesSize += 100
	totalMemorySize, _, preimagesSize = db.Size()
	assert.Equal(t, common.StorageSize(128), totalMemorySize)
	assert.Equal(t, common.StorageSize(100), preimagesSize)
}

func TestCache(t *testing.T) {
	memDB := database.NewMemoryDBManager()
	db := NewDatabase(memDB, &Config{TrieNodeCacheConfig: &TrieNodeCacheConfig{CacheType: CacheTypeLocal, LocalCacheSizeMiB: 10}})

	for range 100 {
		key, value := common.MakeRandomBytes(256), common.MakeRandomBytes(63*1024) // fastcache can store entrie under 64KB
		db.trieNodeCache.Set(key, value)

		assert.Equal(t, value, db.trieNodeCache.Get(key))
	}
}

// TestDatabase_SaveCachePeriodically tests that the periodic saving goes on
// after a turn that falls while the cache is being saved.
func TestDatabase_SaveCachePeriodically(t *testing.T) {
	file := filepath.Join(t.TempDir(), "fastcache")
	cfg := &TrieNodeCacheConfig{
		CacheType: CacheTypeLocal, LocalCacheSizeMiB: 10,
		FastCacheFileDir: file, FastCacheSavePeriod: 20 * time.Millisecond,
	}
	db := NewDatabase(database.NewMemoryDBManager(), &Config{TrieNodeCacheConfig: cfg})
	assert.NoError(t, db.beginSavingTrieNodeCache())

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() { db.saveCachePeriodically(cfg, stop) })
	defer wg.Wait()
	defer close(stop)

	time.Sleep(5 * cfg.FastCacheSavePeriod)
	assert.NoDirExists(t, file, "saved while being saved")

	db.savingTrieNodeCache.Store(false)
	assert.Eventually(t, func() bool {
		_, err := os.Stat(file)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, "the periodic saving stopped")
}

// TestDatabase_SetUpPruning tests that the live pruning is enabled only on a
// chain that has not advanced, and stays enabled regardless of the config.
func TestDatabase_SetUpPruning(t *testing.T) {
	db := database.NewMemoryDBManager()
	newDB := func(cfg RetentionConfig) *Database {
		return NewDatabase(db, &Config{Retention: cfg})
	}

	trieDB := newDB(RetentionConfig{LivePruning: true, LivePruningRetention: 1})
	assert.Error(t, trieDB.setUpPruning(1))
	assert.False(t, trieDB.LivePruning())

	assert.NoError(t, trieDB.setUpPruning(0))
	assert.True(t, trieDB.LivePruning())

	trieDB = newDB(RetentionConfig{LivePruningRetention: 1})
	assert.NoError(t, trieDB.setUpPruning(1))
	assert.True(t, trieDB.LivePruning())

	trieDB = newDB(RetentionConfig{})
	assert.NoError(t, trieDB.setUpPruning(1))
	assert.False(t, trieDB.LivePruning(), "zero retention")
}

// commitTestState commits the state of block number to db.
func commitTestState(t *testing.T, db *Database, parent common.Hash, number uint64, must bool) (common.Hash, bool) {
	var opts *TrieOpts
	if db.LivePruning() {
		opts = &TrieOpts{PruningBlockNumber: number}
	}
	tr, err := newSecureTrie(parent, db, opts)
	require.NoError(t, err)
	require.NoError(t, tr.TryUpdate([]byte("key"), bytes.Repeat([]byte{byte(number)}, 40)))
	root, written, err := db.CommitState(tr, nil, nil, nil, number, must)
	require.NoError(t, err)
	return root, written
}

// TestDatabase_CommitState tests which states are written to disk, which stay
// in memory and which are written when the database stops.
func TestDatabase_CommitState(t *testing.T) {
	const numBlocks = 10
	tcs := map[string]struct {
		cfg       RetentionConfig
		must      uint64          // the block whose state must be written
		written   map[uint64]bool // the states written by CommitState
		atStop    []uint64        // the states written by Stop
		oldestMem uint64          // the oldest state in memory before Stop
	}{
		"full": {
			cfg:       RetentionConfig{CacheSize: 512, BlockInterval: 4, TriesInMemory: 3},
			must:      6,
			written:   map[uint64]bool{4: true, 6: true, 8: true},
			atStop:    []uint64{9, 10},
			oldestMem: 8,
		},
		"archive": {
			cfg:       RetentionConfig{ArchiveMode: true, CacheSize: 512, BlockInterval: 4, TriesInMemory: 3},
			written:   map[uint64]bool{1: true, 2: true, 3: true, 4: true, 5: true, 6: true, 7: true, 8: true, 9: true, 10: true},
			oldestMem: numBlocks + 1,
		},
	}
	for name, tc := range tcs {
		t.Run(name, func(t *testing.T) {
			db := NewDatabase(database.NewMemoryDBManager(), &Config{Retention: tc.cfg})
			require.NoError(t, db.Start(0))

			roots := make([]common.Hash, numBlocks+1)
			for num := uint64(1); num <= numBlocks; num++ {
				root, written := commitTestState(t, db, roots[num-1], num, num == tc.must)
				assert.Equal(t, tc.written[num], written, num)
				roots[num] = root
			}

			onDisk := func(num uint64) bool { return db.DoesExistNodeInPersistent(roots[num]) }
			inMemory := func(num uint64) bool {
				db.lock.RLock()
				defer db.lock.RUnlock()
				_, ok := db.nodes[roots[num].ExtendZero()]
				return ok
			}
			// A state written to disk leaves the memory at once.
			assert.Eventually(t, func() bool {
				for num := uint64(1); num <= numBlocks; num++ {
					if inMemory(num) != (num >= tc.oldestMem && !tc.written[num]) {
						return false
					}
				}
				return true
			}, 5*time.Second, 5*time.Millisecond, "the states in memory")
			for num := uint64(1); num <= numBlocks; num++ {
				assert.Equal(t, tc.written[num], onDisk(num), num)
			}

			db.Stop(numBlocks, roots[10], common.Hash{}, roots[9])
			for num := uint64(1); num <= numBlocks; num++ {
				assert.Equal(t, tc.written[num] || slices.Contains(tc.atStop, num), onDisk(num), num)
			}
			size, _, _ := db.Size()
			assert.Zero(t, size)
		})
	}
}

// TestDatabase_CommitState_LivePruning tests that the nodes a state made
// obsolete are deleted from disk after the retention.
func TestDatabase_CommitState_LivePruning(t *testing.T) {
	db := NewDatabase(database.NewMemoryDBManager(), &Config{Retention: RetentionConfig{
		CacheSize: 512, BlockInterval: 1, TriesInMemory: 128, LivePruning: true, LivePruningRetention: 3,
	}})
	require.NoError(t, db.Start(0))
	assert.True(t, db.LivePruning())

	roots := make([]common.Hash, 11)
	for num := uint64(1); num <= 10; num++ {
		roots[num], _ = commitTestState(t, db, roots[num-1], num, false)
	}
	assert.Eventually(t, func() bool {
		last, err := db.ReadLastPrunedBlockNumber()
		return err == nil && last == 7
	}, 5*time.Second, 5*time.Millisecond)
	assert.Empty(t, db.readPruningMarks(1, 8))
	assert.NotEmpty(t, db.readPruningMarks(8, 0))
	db.Stop(10, roots[10])

	// The state of a block is made obsolete by the next block.
	for num := uint64(1); num <= 10; num++ {
		assert.Equal(t, num >= 7, db.DoesExistNodeInPersistent(roots[num]), num)
	}
}

// TestDatabase_CommitState_NotStarted tests that a database that does not keep
// the states of a chain refuses them.
func TestDatabase_CommitState_NotStarted(t *testing.T) {
	db := NewDatabase(database.NewMemoryDBManager(), nil)
	tr, err := newSecureTrie(common.Hash{}, db, nil)
	require.NoError(t, err)
	_, _, err = db.CommitState(tr, nil, nil, nil, 1, true)
	assert.Error(t, err)
}

// TestZeroHashNode checks returning values of `(db *Database) nodeBlob` function.
// The function should return (nil, errZeroHashNode) for default common.Hash{} value.
func TestZeroHashNode(t *testing.T) {
	zeroHash := common.ExtHash{}

	db := database.NewMemoryDBManager()
	sdb := NewDatabase(db, nil)
	node, err := sdb.nodeBlob(zeroHash)
	if err != nil {
		assert.Equal(t, errZeroHashNode, err)
	}
	if node != nil {
		t.Fatalf("node should return nil value for zero hash")
	}
}

type failingTable struct {
	table
	err error
}

func (t *failingTable) NewBatch() database.Batch { return &failingBatch{t.table.NewBatch(), t} }

type failingBatch struct {
	database.Batch
	t *failingTable
}

func (b *failingBatch) Write() error {
	if b.t.err != nil {
		return b.t.err
	}
	return b.Batch.Write()
}

// A state that could not be written to disk stays readable until it is dropped
// from memory like the others.
func TestDatabase_CommitState_DiskError(t *testing.T) {
	db := NewDatabase(database.NewMemoryDBManager(), &Config{Retention: RetentionConfig{CacheSize: 64, BlockInterval: 1000, TriesInMemory: 2}})
	nodes := &failingTable{table: db.tables[database.TrieNodes]}
	db.tables[database.TrieNodes] = nodes
	require.NoError(t, db.Start(0))

	root := types.EmptyRootHash
	for number := uint64(1); number <= 6; number++ {
		tr, err := db.OpenAccountTrie(root, nil)
		require.NoError(t, err)
		for i := range 100 {
			require.NoError(t, tr.TryUpdate([]byte{byte(i)}, bytes.Repeat([]byte{byte(number)}, 40)))
		}
		root = tr.Hash()

		nodes.err = nil
		if number == 2 {
			nodes.err = errors.New("disk full")
		}
		_, _, err = db.CommitState(tr, nil, nil, nil, number, number == 2)
		require.ErrorIs(t, err, nodes.err)
	}
	db.Stop(6, root)
	size, _, _ := db.Size()
	assert.Zero(t, size)
	assert.NoError(t, db.Isolated().CheckMerkleState(root))
}

// Stop drops the states that are still queued for gcLoop as well.
func TestDatabase_Stop_QueuedStates(t *testing.T) {
	for range 20 {
		db := NewDatabase(database.NewMemoryDBManager(), &Config{Retention: RetentionConfig{BlockInterval: 1000, TriesInMemory: 1000}})
		require.NoError(t, db.Start(0))
		tr, err := db.OpenAccountTrie(types.EmptyRootHash, nil)
		require.NoError(t, err)
		require.NoError(t, tr.TryUpdate([]byte("key"), bytes.Repeat([]byte{1}, 40)))
		root, err := db.CommitTries(tr, nil, nil)
		require.NoError(t, err)
		for number := range uint64(500) {
			db.referenceRoot(root)
			db.chGC <- committedState{number, root}
		}
		db.Stop(500, types.EmptyRootHash)
		size, _, _ := db.Size()
		require.Zero(t, size)
	}
}
