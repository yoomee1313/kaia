// Modifications Copyright 2024 The Kaia Authors
// Modifications Copyright 2018 The klaytn Authors
// Copyright 2017 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.
//
// This file is derived from core/state/database.go (2018/06/04).
// Modified and improved for the klaytn development.
// Modified and improved for the Kaia development.

package state

import (
	"errors"
	"fmt"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/lru"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/statedb"
)

const (
	// Number of codehash->size associations to keep
	codeSizeCacheSize = 100000

	// Cache size granted for caching clean code.
	codeCacheSize = 64 * 1024 * 1024

	// Number of shards in cache
	shardsCodeSizeCache = 4096
)

// stateDatabase wraps access to tries and contract code.
type stateDatabase interface {
	// openTrie opens the main account trie.
	openTrie(root common.Hash, opts *statedb.TrieOpts) (statedb.StateTrie, error)

	// openStorageTrie opens the storage trie of an account.
	openStorageTrie(addr common.Address, root common.ExtHash, opts *statedb.TrieOpts) (statedb.StateTrie, error)

	// copyTrie returns an independent copy of the given trie.
	copyTrie(statedb.StateTrie) statedb.StateTrie

	// ContractCode retrieves a particular contract's code.
	ContractCode(codeHash common.Hash) ([]byte, error)

	// deleteCode deletes a particular contract's code.
	deleteCode(codeHash common.Hash)

	// ContractCodeWithPrefix retrieves a particular contract's code with the new db scheme.
	ContractCodeWithPrefix(codeHash common.Hash) ([]byte, error)

	// contractCodeSize retrieves a particular contracts code's size.
	contractCodeSize(codeHash common.Hash) (int, error)

	// TrieDB retrieves the low level trie database used for data storage.
	TrieDB() *statedb.Database

	// isolated returns a new state database that shares only the trie node cache.
	isolated() stateDatabase

	// Commit writes the state trie of root in memory, and the preimages, to disk.
	Commit(root common.Hash, report bool, blockNum uint64) error

	// Size returns the sizes of the trie nodes and the preimages in memory.
	Size() (common.StorageSize, common.StorageSize, common.StorageSize)

	// rLockGCCachedNode locks the GC lock of CachedNode.
	rLockGCCachedNode()

	// rUnlockGCCachedNode unlocks the GC lock of CachedNode.
	rUnlockGCCachedNode()
}

// newDatabase creates a backing store for state. The returned database is safe for
// concurrent use, but does not retain any recent trie nodes in memory. To keep some
// historical state in memory, use the newDatabaseWithNewCache constructor.
func newDatabase(db database.Tables) stateDatabase {
	return newDatabaseWithNewCache(db, statedb.GetEmptyTrieNodeCacheConfig())
}

func getCodeSizeCache() common.Cache {
	var cacheConfig common.CacheConfiger
	switch common.DefaultCacheType {
	case common.LRUShardCacheType:
		cacheConfig = common.LRUShardConfig{CacheSize: codeSizeCacheSize, NumShards: shardsCodeSizeCache}
	case common.LRUCacheType:
		cacheConfig = common.LRUConfig{CacheSize: codeSizeCacheSize}
	case common.FIFOCacheType:
		cacheConfig = common.FIFOCacheConfig{CacheSize: codeSizeCacheSize}
	default:
		cacheConfig = common.FIFOCacheConfig{CacheSize: codeSizeCacheSize}
	}

	return common.NewCache(cacheConfig)
}

// newDatabaseWithNewCache creates a backing store for state. The returned database
// is safe for concurrent use and retains a lot of collapsed RLP trie nodes in a
// large memory cache.
func newDatabaseWithNewCache(db database.Tables, cacheConfig *statedb.TrieNodeCacheConfig) stateDatabase {
	return &cachingDB{
		db:            statedb.NewDatabaseWithNewCache(db, cacheConfig),
		codeSizeCache: getCodeSizeCache(),
		codeCache:     lru.NewSizeConstrainedCache[common.Hash, []byte](codeCacheSize),
	}
}

// newDatabaseWithExistingCache creates a backing store for state with given cache. The returned database
// is safe for concurrent use and retains a lot of collapsed RLP trie nodes in a
// large memory cache.
func newDatabaseWithExistingCache(db database.Tables, cache statedb.TrieNodeCache) stateDatabase {
	return &cachingDB{
		db:            statedb.NewDatabaseWithExistingCache(db, cache),
		codeSizeCache: getCodeSizeCache(),
		codeCache:     lru.NewSizeConstrainedCache[common.Hash, []byte](codeCacheSize),
	}
}

type cachingDB struct {
	db            *statedb.Database
	codeSizeCache common.Cache
	codeCache     *lru.SizeConstrainedCache[common.Hash, []byte]
}

// openTrie opens the main account trie at a specific root hash.
func (db *cachingDB) openTrie(root common.Hash, opts *statedb.TrieOpts) (statedb.StateTrie, error) {
	if dm := db.db.FlatTrie(); dm != nil {
		return statedb.NewFlatAccountTrie(dm, root, opts)
	} else {
		return statedb.NewSecureTrie(root, db.db, opts)
	}
}

// openStorageTrie opens the storage trie of an account.
func (db *cachingDB) openStorageTrie(addr common.Address, root common.ExtHash, opts *statedb.TrieOpts) (statedb.StateTrie, error) {
	if dm := db.db.FlatTrie(); dm != nil {
		return statedb.NewFlatStorageTrie(dm, addr, root.Unextend(), opts)
	} else {
		return statedb.NewSecureStorageTrie(root, db.db, opts)
	}
}

// copyTrie returns an independent copy of the given trie.
func (db *cachingDB) copyTrie(t statedb.StateTrie) statedb.StateTrie {
	switch t := t.(type) {
	case *statedb.SecureTrie:
		return t.Copy()
	case *statedb.FlatAccountTrie:
		return t
	case *statedb.FlatStorageTrie:
		return t
	default:
		panic(fmt.Errorf("unknown trie type %T", t))
	}
}

// ContractCode retrieves a particular contract's code.
func (db *cachingDB) ContractCode(codeHash common.Hash) ([]byte, error) {
	if code, _ := db.codeCache.Get(codeHash); len(code) > 0 {
		return code, nil
	}
	code := db.db.ReadCode(codeHash)
	if len(code) > 0 {
		db.codeCache.Add(codeHash, code)
		db.codeSizeCache.Add(codeHash, len(code))
		return code, nil
	}
	return nil, errors.New("not found")
}

// deleteCode deletes a particular contract's code.
func (db *cachingDB) deleteCode(codeHash common.Hash) {
	db.codeCache.DeleteCode(codeHash)
	db.db.DeleteCode(codeHash)
}

// ContractCodeWithPrefix retrieves a particular contract's code. If the
// code can't be found in the cache, then check the existence with **new**
// db scheme.
func (db *cachingDB) ContractCodeWithPrefix(codeHash common.Hash) ([]byte, error) {
	if code, _ := db.codeCache.Get(codeHash); len(code) > 0 {
		return code, nil
	}
	code := db.db.ReadCodeWithPrefix(codeHash)
	if len(code) > 0 {
		db.codeCache.Add(codeHash, code)
		db.codeSizeCache.Add(codeHash, len(code))
		return code, nil
	}
	return nil, errors.New("not found")
}

// contractCodeSize retrieves a particular contracts code's size.
func (db *cachingDB) contractCodeSize(codeHash common.Hash) (int, error) {
	if cached, ok := db.codeSizeCache.Get(codeHash); ok {
		return cached.(int), nil
	}
	code, err := db.ContractCode(codeHash)
	return len(code), err
}

// TrieDB retrieves the low level trie database used for data storage.
func (db *cachingDB) TrieDB() *statedb.Database {
	return db.db
}

// isolated returns a new state database on the same disk database that shares
// only the trie node cache, so that what is written to it stays out of this one.
func (db *cachingDB) isolated() stateDatabase {
	return newDatabaseWithExistingCache(db.db.DiskDB(), db.db.TrieNodeCache())
}

// Commit writes the state trie of root in memory, and the preimages collected so
// far, to disk. blockNum is the block of the state.
func (db *cachingDB) Commit(root common.Hash, report bool, blockNum uint64) error {
	return db.db.Commit(root, report, blockNum)
}

// Size returns the sizes of the trie nodes in memory with and without their
// flush list, and of the preimages in memory.
func (db *cachingDB) Size() (common.StorageSize, common.StorageSize, common.StorageSize) {
	return db.db.Size()
}

// rLockGCCachedNode locks the GC lock of CachedNode.
func (db *cachingDB) rLockGCCachedNode() {
	db.db.RLockGCCachedNode()
}

// rUnlockGCCachedNode unlocks the GC lock of CachedNode.
func (db *cachingDB) rUnlockGCCachedNode() {
	db.db.RUnlockGCCachedNode()
}
