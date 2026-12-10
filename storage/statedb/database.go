// Modifications Copyright 2024 The Kaia Authors
// Modifications Copyright 2018 The klaytn Authors
// Copyright 2015 The go-ethereum Authors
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
// This file is derived from trie/database.go (2018/06/04).
// Modified and improved for the klaytn development.
// Modified and improved for the Kaia development.

package statedb

import (
	"errors"
	"fmt"
	"io"
	"math/rand"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/erigontech/erigon-lib/kaiatrie"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/lru"
	"github.com/kaiachain/kaia/common/prque"
	"github.com/kaiachain/kaia/log"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/pbnjay/memory"
	"github.com/rcrowley/go-metrics"
)

var (
	logger = log.NewModuleLogger(log.StorageStateDB)

	// metrics for Cap state
	memcacheFlushTimeGauge  = metrics.NewRegisteredGauge("trie/memcache/flush/time", nil)
	memcacheFlushNodesGauge = metrics.NewRegisteredGauge("trie/memcache/flush/nodes", nil)
	memcacheFlushSizeGauge  = metrics.NewRegisteredGauge("trie/memcache/flush/size", nil)

	// metrics for GC
	memcacheGCTimeGauge  = metrics.NewRegisteredGauge("trie/memcache/gc/time", nil)
	memcacheGCNodesMeter = metrics.NewRegisteredMeter("trie/memcache/gc/nodes", nil)
	memcacheGCSizeMeter  = metrics.NewRegisteredMeter("trie/memcache/gc/size", nil)

	// metrics for commit state
	memcacheCommitTimeGauge  = metrics.NewRegisteredGauge("trie/memcache/commit/time", nil)
	memcacheCommitNodesMeter = metrics.NewRegisteredMeter("trie/memcache/commit/nodes", nil)
	memcacheCommitSizeMeter  = metrics.NewRegisteredMeter("trie/memcache/commit/size", nil)
	memcacheUncacheTimeGauge = metrics.NewRegisteredGauge("trie/memcache/uncache/time", nil)

	// metrics for state trie cache db
	memcacheCleanHitMeter          = metrics.NewRegisteredMeter("trie/memcache/clean/hit", nil)
	memcacheCleanMissMeter         = metrics.NewRegisteredMeter("trie/memcache/clean/miss", nil)
	memcacheCleanPrefetchMissMeter = metrics.NewRegisteredMeter("trie/memcache/clean/prefetch/miss", nil)
	memcacheCleanReadMeter         = metrics.NewRegisteredMeter("trie/memcache/clean/read", nil)
	memcacheCleanWriteMeter        = metrics.NewRegisteredMeter("trie/memcache/clean/write", nil)

	// metric of total node number
	memcacheNodesGauge = metrics.NewRegisteredGauge("trie/memcache/nodes", nil)
)

// commitResultChSizeLimit limits the size of channel used for commitResult.
const commitResultChSizeLimit = 100 * 10000

// autoScaling is for auto-scaling cache size. If cacheSize is set to this value,
// cache size is set scaling to physical memory
const autoScaling = -1

// Config is the configuration of a Database.
type Config struct {
	TrieNodeCacheConfig *TrieNodeCacheConfig // the cache of the trie nodes read from disk; nil for none
	Retention           RetentionConfig      // how the states committed by CommitState are kept
}

// Database is an intermediate write layer between the trie data structures and
// the disk database. The aim is to accumulate trie writes in-memory and only
// periodically flush a couple tries to disk, garbage collecting the remainder.
type Database struct {
	tables    map[database.TableID]table // Tables of the state, by tableIDs
	migration *migration                 // Shared by the Databases on the same disk database
	flat      *kaiatrie.DomainsManager   // Flat trie of the disk database, nil if it has none

	nodes  map[common.ExtHash]*cachedNode // Data and references relationships of a trie node
	oldest common.ExtHash                 // Oldest tracked node, flush-list head
	newest common.ExtHash                 // Newest tracked node, flush-list tail

	preimages    map[common.Hash][]byte // Preimages of nodes from the secure trie
	pruningMarks []pruningMark          // Trie node pruning marks from the pruning trie

	gctime  time.Duration      // Time spent on garbage collection since last commit
	gcnodes uint64             // Nodes garbage collected since last commit
	gcsize  common.StorageSize // Data storage garbage collected since last commit
	gcLock  sync.RWMutex       // Lock for preventing to garbage collect cachedNode without flushing

	flushtime  time.Duration      // Time spent on data flushing since last commit
	flushnodes uint64             // Nodes flushed since last commit
	flushsize  common.StorageSize // Data storage flushed since last commit

	nodesSize     common.StorageSize // Storage size of the nodes cache
	preimagesSize common.StorageSize // Storage size of the preimages cache

	lock sync.RWMutex

	trieNodeCache       trieNodeCache        // GC friendly memory cache of trie node RLPs
	trieNodeCacheConfig *TrieNodeCacheConfig // Configuration of trieNodeCache
	savingTrieNodeCache atomic.Bool          // Whether the trie node cache is being saved to file

	code codeCache // Contract codes read from disk and their sizes

	retention RetentionConfig     // How the states committed by CommitState are kept
	inMemory  *prque.Prque        // The roots of the states kept in memory, by block number
	chGC      chan committedState // The states committed to memory, to gcLoop
	chPrune   chan uint64         // The blocks whose state was written to disk, to pruneLoop
	quit      chan struct{}       // Stops the loops Start started; nil unless started
	wg        sync.WaitGroup      // The loops Start started

	commitMu sync.Mutex // Held while a state is committed, and while the migration starts
}

// rawFullNode represents only the useful data content of a full node, with the
// caches and flags stripped out to minimize its data database. This type honors
// the same RLP encoding as the original parent.
type rawFullNode [17]node

func (n rawFullNode) cache() (hashNode, bool)   { panic("this should never end up in a live trie") }
func (n rawFullNode) fstring(ind string) string { panic("this should never end up in a live trie") }
func (n rawFullNode) lenEncoded() uint16        { panic("this should never end up in a live trie") }

func (n rawFullNode) EncodeRLP(w io.Writer) error {
	var nodes [17]node

	for i, child := range n {
		if child != nil {
			nodes[i] = child
		} else {
			nodes[i] = nilValueNode
		}
	}
	return rlp.Encode(w, nodes)
}

// rawShortNode represents only the useful data content of a short node, with the
// caches and flags stripped out to minimize its data database. This type honors
// the same RLP encoding as the original parent.
type rawShortNode struct {
	Key []byte
	Val node
}

func (n rawShortNode) cache() (hashNode, bool)   { panic("this should never end up in a live trie") }
func (n rawShortNode) fstring(ind string) string { panic("this should never end up in a live trie") }
func (n rawShortNode) lenEncoded() uint16        { panic("this should never end up in a live trie") }

// cachedNode is all the information we know about a single cached trie node
// in the memory database write layer.
type cachedNode struct {
	node node   // Cached collapsed trie node
	size uint16 // Byte size of the useful cached data

	parents  uint64                    // Number of live nodes referencing this one
	children map[common.ExtHash]uint64 // External children referenced by this node

	flushPrev common.ExtHash // Previous node in the flush-list
	flushNext common.ExtHash // Next node in the flush-list
}

// rlp returns the raw rlp encoded blob of the cached trie node, regenerating it
// from the collapsed node.
func (n *cachedNode) rlp() []byte {
	return nodeToBytes(n.node)
}

// obj returns the expanded trie node, regenerating it from the collapsed node.
func (n *cachedNode) obj(hash common.ExtHash) node {
	return expandNode(hash[:], n.node)
}

// childs returns all the tracked children of this node, both the implicit ones
// from inside the node as well as the explicit ones from outside the node.
func (n *cachedNode) childs() []common.ExtHash {
	children := make([]common.ExtHash, 0, 16)
	for child := range n.children {
		children = append(children, child)
	}
	gatherChildren(n.node, &children)
	return children
}

// gatherChildren traverses the node hierarchy of a collapsed database node and
// retrieves all the hashnode children.
func gatherChildren(n node, children *[]common.ExtHash) {
	switch n := n.(type) {
	case *rawShortNode:
		gatherChildren(n.Val, children)

	case rawFullNode:
		for i := range 16 {
			gatherChildren(n[i], children)
		}
	case hashNode:
		*children = append(*children, common.BytesToExtHash(n))

	case valueNode, nil:

	default:
		panic(fmt.Sprintf("unknown node type: %T", n))
	}
}

// simplifyNode traverses the hierarchy of an expanded memory node and discards
// all the internal caches, returning a node that only contains the raw data.
func simplifyNode(n node) node {
	switch n := n.(type) {
	case *shortNode:
		// Short nodes discard the flags and cascade
		return &rawShortNode{Key: n.Key, Val: simplifyNode(n.Val)}

	case *fullNode:
		// Full nodes discard the flags and cascade
		node := rawFullNode(n.Children)
		for i := range len(node) {
			if node[i] != nil {
				node[i] = simplifyNode(node[i])
			}
		}
		return node

	case valueNode, hashNode:
		return n

	default:
		panic(fmt.Sprintf("unknown node type: %T", n))
	}
}

// expandNode traverses the node hierarchy of a collapsed database node and converts
// all fields and keys into expanded memory form.
func expandNode(hash hashNode, n node) node {
	switch n := n.(type) {
	case *rawShortNode:
		// Short nodes need key and child expansion
		return &shortNode{
			Key: compactToHex(n.Key),
			Val: expandNode(nil, n.Val),
			flags: nodeFlag{
				hash: hash,
			},
		}

	case rawFullNode:
		// Full nodes need child expansion
		node := &fullNode{
			flags: nodeFlag{
				hash: hash,
			},
		}
		for i := range len(node.Children) {
			if n[i] != nil {
				node.Children[i] = expandNode(nil, n[i])
			}
		}
		return node

	case valueNode, hashNode:
		return n

	default:
		panic(fmt.Sprintf("unknown node type: %T", n))
	}
}

// NewDatabase creates a new trie database to store ephemeral trie content before
// its written out to disk or garbage collected. It also acts as a read cache for
// nodes loaded from disk, if config has a trie node cache. A nil config is for a
// database that is not started. The flat trie, if any, must be open already.
func NewDatabase(diskDB database.DBManager, config *Config) *Database {
	if config == nil {
		config = &Config{}
	}
	var cache trieNodeCache
	if config.TrieNodeCacheConfig != nil {
		var err error
		if cache, err = newTrieNodeCache(config.TrieNodeCacheConfig); err != nil {
			logger.Error("Invalid trie node cache config", "err", err, "config", config.TrieNodeCacheConfig)
		}
	}

	return &Database{
		tables:              openTables(diskDB),
		migration:           migrationOf(diskDB),
		flat:                flatTrie(diskDB),
		nodes:               map[common.ExtHash]*cachedNode{{}: {}},
		preimages:           make(map[common.Hash][]byte),
		trieNodeCache:       cache,
		trieNodeCacheConfig: config.TrieNodeCacheConfig,
		retention:           config.Retention,
	}
}

func getTrieNodeCacheSizeMiB() int {
	totalPhysicalMemMiB := float64(memory.TotalMemory() / 1024 / 1024)

	if totalPhysicalMemMiB < 10*1024 {
		return 0
	} else if totalPhysicalMemMiB < 20*1024 {
		return 1 * 1024 // allocate 1G for small memory (<20G)
	} else if totalPhysicalMemMiB < 30*1024 {
		return 6 * 1024 // allocate 6G for medium memory (<30G)
	} else {
		return 10 * 1024 // allocate 10G for large memory (>30G)
	}
}

// Isolated returns a new trie database on the tables and the trie node cache of
// db, with no trie node in memory. The tries committed to its memory stay out of
// db, but what it writes to disk, as by Commit and WriteCode, and the flat trie
// are shared with db.
func (db *Database) Isolated() *Database {
	return &Database{
		tables:        db.tables,
		migration:     db.migration,
		flat:          db.flat,
		nodes:         map[common.ExtHash]*cachedNode{{}: {}},
		preimages:     make(map[common.Hash][]byte),
		trieNodeCache: db.trieNodeCache,
	}
}

// nodeChildren retrieves the children of the given hash trie
func (db *Database) nodeChildren(hash common.ExtHash) ([]common.ExtHash, error) {
	childrenHash := make([]common.ExtHash, 0, 16)

	if common.EmptyExtHash(hash) {
		return childrenHash, errZeroHashNode
	}

	n, _ := db.node(hash)
	if n == nil {
		return childrenHash, nil
	}

	children := make([]node, 0, 16)

	switch n := (n).(type) {
	case *shortNode:
		children = []node{n.Val}
	case *fullNode:
		for i := range 17 {
			if n.Children[i] != nil {
				children = append(children, n.Children[i])
			}
		}
	}

	for _, child := range children {
		n, ok := child.(hashNode)
		if ok {
			hash := common.BytesToExtHash(n)
			childrenHash = append(childrenHash, hash)
		}
	}

	return childrenHash, nil
}

// insert inserts a collapsed trie node into the memory database.
// The blob size must be specified to allow proper size tracking.
// All nodes inserted by this function will be reference tracked
// and in theory should only used for **trie nodes** insertion.
func (db *Database) insert(hash common.ExtHash, lenEncoded uint16, node node) {
	// If the node's already cached, skip
	if _, ok := db.nodes[hash]; ok {
		return
	}
	// Create the cached entry for this node
	entry := &cachedNode{
		node:      simplifyNode(node),
		size:      lenEncoded,
		flushPrev: db.newest,
	}
	for _, child := range entry.childs() {
		if c := db.nodes[child]; c != nil {
			c.parents++
		}
	}
	db.nodes[hash] = entry

	// Update the flush-list endpoints
	if common.EmptyExtHash(db.oldest) {
		db.oldest, db.newest = hash, hash
	} else {
		if _, ok := db.nodes[db.newest]; !ok {
			missingNewest := db.newest
			db.newest = db.getLastNodeHashInFlushList()
			db.nodes[db.newest].flushNext = common.ExtHash{}
			logger.Error("Found a newest node for missingNewest", "oldNewest", missingNewest, "newNewest", db.newest)
		}
		db.nodes[db.newest].flushNext, db.newest = hash, hash
	}
	db.nodesSize += common.StorageSize(common.HashLength + entry.size)
}

// insertPreimage writes a new trie node pre-image to the memory database if it's
// yet unknown. The method will make a copy of the slice.
//
// Note, this method assumes that the database's lock is held!
func (db *Database) insertPreimage(hash common.Hash, preimage []byte) {
	if _, ok := db.preimages[hash]; ok {
		return
	}
	db.preimages[hash] = common.CopyBytes(preimage)
	db.preimagesSize += common.StorageSize(common.HashLength + len(preimage))
}

// insertPruningMark writes a new pruning mark to the memory database.
// Note, this method assumes that the database's lock is held!
func (db *Database) insertPruningMark(hash common.ExtHash, blockNum uint64) {
	db.pruningMarks = append(db.pruningMarks, pruningMark{
		Number: blockNum,
		Hash:   hash,
	})
}

// getCachedNode finds an encoded node in the trie node cache if enabled.
func (db *Database) getCachedNode(hash common.ExtHash) []byte {
	if db.trieNodeCache != nil {
		if enc := db.trieNodeCache.Get(hash[:]); enc != nil {
			memcacheCleanHitMeter.Mark(1)
			memcacheCleanReadMeter.Mark(int64(len(enc)))
			return enc
		}
	}
	return nil
}

// DoesExistNodeInPersistent returns if the node exists on the persistent database or its cache.
func (db *Database) DoesExistNodeInPersistent(root common.Hash) bool {
	hash := root.ExtendZero()
	// Retrieve the node from DB cache if available
	if enc := db.getCachedNode(hash); enc != nil {
		return true
	}

	// Content unavailable in DB cache, attempt to retrieve from disk
	enc, err := db.ReadTrieNode(hash)
	if err == nil && len(enc) > 0 {
		return true
	}

	return false
}

// setCachedNode stores an encoded node to the trie node cache if enabled.
func (db *Database) setCachedNode(hash common.ExtHash, enc []byte) {
	if db.trieNodeCache != nil {
		db.trieNodeCache.Set(hash[:], enc)
		memcacheCleanWriteMeter.Mark(int64(len(enc)))
	}
}

func recordTrieCacheMiss() {
	memcacheCleanMissMeter.Mark(1)
}

// node retrieves a cached trie node from memory, or returns nil if node can be
// found in the memory cache.
func (db *Database) node(hash common.ExtHash) (n node, fromDB bool) {
	// Retrieve the node from the trie node cache if available
	if enc := db.getCachedNode(hash); enc != nil {
		if dec, err := decodeNode(hash[:], enc); err == nil {
			return dec, false
		} else {
			logger.Error("node from cached trie node fails to be decoded!", "err", err)
		}
	}

	// Retrieve the node from the state cache if available
	db.lock.RLock()
	node := db.nodes[hash]
	db.lock.RUnlock()
	if node != nil {
		return node.obj(hash), false
	}

	// Content unavailable in memory, attempt to retrieve from disk
	enc, err := db.ReadTrieNode(hash)
	if err != nil || len(enc) == 0 {
		return nil, true
	}
	db.setCachedNode(hash, enc)
	recordTrieCacheMiss()
	return mustDecodeNode(hash[:], enc), true
}

// nodeBlob retrieves an encoded cached trie node from memory. If it cannot be found
// cached, the method queries the persistent database for the content.
func (db *Database) nodeBlob(hash common.ExtHash) ([]byte, error) {
	return db.nodeBlobFrom(db.table(database.TrieNodes), hash)
}

// nodeFromOld is nodeBlob reading only the current table, which has all the
// nodes, during the state trie migration.
func (db *Database) nodeFromOld(hash common.ExtHash) ([]byte, error) {
	return db.nodeBlobFrom(db.table(database.TrieNodes).(*migratedTable).cur, hash)
}

// nodeBlobFrom retrieves an encoded trie node from memory or, failing that,
// from t.
func (db *Database) nodeBlobFrom(t table, hash common.ExtHash) ([]byte, error) {
	if common.EmptyExtHash(hash) {
		return nil, errZeroHashNode
	}
	// Retrieve the node from the trie node cache if available
	if enc := db.getCachedNode(hash); enc != nil {
		return enc, nil
	}

	// Retrieve the node from cache if available
	db.lock.RLock()
	node := db.nodes[hash]
	db.lock.RUnlock()

	if node != nil {
		return node.rlp(), nil
	}
	// Content unavailable in memory, attempt to retrieve from disk
	enc, err := readTrieNode(t, hash)
	if err == nil && len(enc) > 0 {
		db.setCachedNode(hash, enc)
		recordTrieCacheMiss()
	}
	return enc, err
}

// preimage retrieves a cached trie node pre-image from memory. If it cannot be
// found cached, the method queries the persistent database for the content.
func (db *Database) preimage(hash common.Hash) []byte {
	// Retrieve the node from cache if available
	db.lock.RLock()
	preimage := db.preimages[hash]
	db.lock.RUnlock()

	if preimage != nil {
		return preimage
	}
	// Content unavailable in memory, attempt to retrieve from disk
	return db.ReadPreimage(hash)
}

// cachedNodes retrieves the hashes of all the nodes cached within the memory database.
// This method is extremely expensive and should only be used to validate internal
// states in test code.
func (db *Database) cachedNodes() []common.ExtHash {
	db.lock.RLock()
	defer db.lock.RUnlock()

	hashes := make([]common.ExtHash, 0, len(db.nodes))
	for hash := range db.nodes {
		if !common.EmptyExtHash(hash) { // Special case for "root" references/nodes
			hashes = append(hashes, hash)
		}
	}
	return hashes
}

// Keep keeps the state of root, committed to memory, in memory until the
// returned function releases it. Releasing it again does nothing.
func (db *Database) Keep(root common.Hash) (release func()) {
	db.referenceRoot(root)
	var once sync.Once
	return func() { once.Do(func() { db.dereferenceRoot(root) }) }
}

// referenceRoot adds a new reference for a state root.
// This function is used to add reference for a state root node,
// which is an external node, all internal trie nodes
// are referenced together by database itself.
// Use referenceRoot to reference a state root, otherwise use referenceChild.
func (db *Database) referenceRoot(root common.Hash) {
	db.lock.Lock()
	defer db.lock.Unlock()

	db.reference(root.ExtendZero(), common.ExtHash{})
}

// referenceChild adds a new reference from a parent node to a child node.
// This function is used to add reference between internal trie node
// and external node(e.g. storage trie root), all internal trie nodes
// are referenced together by database itself.
// Use referenceRoot to reference a state root, otherwise use referenceChild.
func (db *Database) referenceChild(child common.ExtHash, parent common.ExtHash) {
	db.lock.Lock()
	defer db.lock.Unlock()

	db.reference(child, parent)
}

// reference is the private locked version of referenceChild.
func (db *Database) reference(child common.ExtHash, parent common.ExtHash) {
	// If the node does not exist, it's a node pulled from disk, skip
	node, ok := db.nodes[child]
	if !ok {
		return
	}
	// If the reference already exists, only duplicate for roots
	if db.nodes[parent].children == nil {
		db.nodes[parent].children = make(map[common.ExtHash]uint64)
	} else if _, ok = db.nodes[parent].children[child]; ok && !common.EmptyExtHash(parent) {
		return
	}
	node.parents++
	db.nodes[parent].children[child]++
}

// dereferenceRoot removes an existing reference from a state root node.
func (db *Database) dereferenceRoot(root common.Hash) {
	// Sanity check to ensure that the meta-root is not removed
	if common.EmptyHash(root) {
		logger.Error("Attempted to dereference the trie cache meta root")
		return
	}

	db.gcLock.Lock()
	defer db.gcLock.Unlock()

	db.lock.Lock()
	defer db.lock.Unlock()

	nodes, storage, start := len(db.nodes), db.nodesSize, time.Now()
	db.dereference(root.ExtendZero(), common.ExtHash{})

	db.gcnodes += uint64(nodes - len(db.nodes))
	db.gcsize += storage - db.nodesSize
	db.gctime += time.Since(start)

	memcacheGCTimeGauge.Update(int64(time.Since(start)))
	memcacheGCSizeMeter.Mark(int64(storage - db.nodesSize))
	memcacheGCNodesMeter.Mark(int64(nodes - len(db.nodes)))

	logger.Debug("Dereferenced trie from memory database", "nodes", nodes-len(db.nodes), "size", storage-db.nodesSize, "time", time.Since(start),
		"gcnodes", db.gcnodes, "gcsize", db.gcsize, "gctime", db.gctime, "livenodes", len(db.nodes), "livesize", db.nodesSize)
}

// dereference is the private locked version of dereferenceRoot.
func (db *Database) dereference(child common.ExtHash, parent common.ExtHash) {
	// Dereference the parent-child
	node := db.nodes[parent]

	if node.children != nil && node.children[child] > 0 {
		node.children[child]--
		if node.children[child] == 0 {
			delete(node.children, child)
		}
	}
	// If the node does not exist, it's a previously committed node.
	node, ok := db.nodes[child]
	if !ok {
		return
	}
	// If there are no more references to the child, delete it and cascade
	if node.parents > 0 {
		// This is a special cornercase where a node loaded from disk (i.e. not in the
		// memcache any more) gets reinjected as a new node (short node split into full,
		// then reverted into short), causing a cached node to have no parents. That is
		// no problem in itself, but don't make maxint parents out of it.
		node.parents--
	}
	if node.parents == 0 {
		// Remove the node from the flush-list
		db.removeNodeInFlushList(child)
		// Dereference all children and delete the node
		for _, hash := range node.childs() {
			db.dereference(hash, child)
		}
		delete(db.nodes, child)
		db.nodesSize -= common.StorageSize(common.HashLength + int(node.size))
	}
}

// cap iteratively flushes old but still referenced trie nodes until the total
// memory usage goes below the given threshold.
func (db *Database) cap(limit common.StorageSize) error {
	defer db.holdWrites()()

	// Create a database batch to flush persistent data out. It is important that
	// outside code doesn't see an inconsistent state (referenced data removed from
	// memory cache during commit but not yet in persistent database). This is ensured
	// by only uncaching existing data when the database write finalizes.
	db.lock.RLock()

	nodes, nodeSize, start := len(db.nodes), db.nodesSize, time.Now()
	preimagesSize := db.preimagesSize

	// db.nodesSize only contains the useful data in the cache, but when reporting
	// the total memory consumption, the maintenance metadata is also needed to be
	// counted. For every useful node, we track 2 extra hashes as the flushlist.
	size := db.nodesSize + common.StorageSize((len(db.nodes)-1)*2*common.HashLength)

	// If the preimage cache got large enough, push to disk. If it's still small
	// leave for later to deduplicate writes.
	flushPreimages := db.preimagesSize > 4*1024*1024
	numPreimages := 0
	if flushPreimages {
		writePreimages(db.table(database.Preimages), 0, db.preimages)
		numPreimages = len(db.preimages)
	}
	writePruningMarks(db.table(database.PruningMarks), db.pruningMarks)
	numPruningMarks := len(db.pruningMarks)

	// Keep committing nodes from the flush-list until we're below allowance
	oldest := db.oldest
	batch := db.table(database.TrieNodes).NewBatch()
	defer batch.Release()
	for size > limit && !common.EmptyExtHash(oldest) {
		// Fetch the oldest referenced node and push into the batch
		node := db.nodes[oldest]
		enc := node.rlp()
		writeTrieNode(batch, oldest, enc)
		if _, err := database.WriteBatchesOverThreshold(batch); err != nil {
			db.lock.RUnlock()
			return err
		}

		db.setCachedNode(oldest, enc)
		// Iterate to the next flush item, or abort if the size cap was achieved. Size
		// is the total size, including both the useful cached data (hash -> blob), as
		// well as the flushlist metadata (2*hash). When flushing items from the cache,
		// we need to reduce both.
		size -= common.StorageSize(3*common.HashLength + int(node.size))
		oldest = node.flushNext
	}
	// Flush out any remainder data from the last batch
	if _, err := database.WriteBatches(batch); err != nil {
		logger.Error("Failed to write flush list to disk", "err", err)
		db.lock.RUnlock()
		return err
	}

	db.lock.RUnlock()

	// Write successful, clear out the flushed data
	db.lock.Lock()
	defer db.lock.Unlock()

	if flushPreimages {
		db.preimages = make(map[common.Hash][]byte)
		db.preimagesSize = 0
	}
	db.pruningMarks = []pruningMark{}

	for db.oldest != oldest {
		node := db.nodes[db.oldest]
		delete(db.nodes, db.oldest)
		db.oldest = node.flushNext

		db.nodesSize -= common.StorageSize(common.HashLength + int(node.size))
	}
	if !common.EmptyExtHash(db.oldest) {
		db.nodes[db.oldest].flushPrev = common.ExtHash{}
	} else {
		db.newest = common.ExtHash{}
	}
	db.flushnodes += uint64(nodes - len(db.nodes))
	db.flushsize += nodeSize - db.nodesSize
	db.flushtime += time.Since(start)

	memcacheFlushTimeGauge.Update(int64(time.Since(start)))
	memcacheFlushSizeGauge.Update(int64(nodeSize - db.nodesSize))
	memcacheFlushNodesGauge.Update(int64(nodes - len(db.nodes)))

	logger.Info("Persisted nodes from memory database by Cap", "nodes", nodes-len(db.nodes),
		"size", nodeSize-db.nodesSize, "preimagesSize", preimagesSize-db.preimagesSize, "time", time.Since(start),
		"flushnodes", db.flushnodes, "flushsize", db.flushsize, "flushtime", db.flushtime, "livenodes", len(db.nodes),
		"livesize", db.nodesSize, "preimages", numPreimages, "pruningMarks", numPruningMarks)
	return nil
}

// commitResult contains the result from concurrent commit calls.
// key and val are nil if the commitResult indicates the end of
// concurrentCommit goroutine.
type commitResult struct {
	hash common.ExtHash
	val  []byte
}

func (db *Database) writeBatchNodes(node common.ExtHash) error {
	rootNode, ok := db.nodes[node]
	if !ok {
		return nil
	}

	// To limit the size of commitResult channel, we use commitResultChSizeLimit here.
	var resultCh chan commitResult
	if len(db.nodes) > commitResultChSizeLimit {
		resultCh = make(chan commitResult, commitResultChSizeLimit)
	} else {
		resultCh = make(chan commitResult, len(db.nodes))
	}
	numGoRoutines := len(rootNode.childs())
	for i, child := range rootNode.childs() {
		go db.concurrentCommit(child, resultCh, i)
	}

	batch := db.table(database.TrieNodes).NewBatch()
	defer batch.Release()
	for numGoRoutines > 0 {
		result := <-resultCh
		if common.EmptyExtHash(result.hash) && result.val == nil {
			numGoRoutines--
			continue
		}

		writeTrieNode(batch, result.hash, result.val)
		if _, err := database.WriteBatchesOverThreshold(batch); err != nil {
			return err
		}
	}

	enc := rootNode.rlp()
	writeTrieNode(batch, node, enc)
	if err := batch.Write(); err != nil {
		logger.Error("Failed to write trie to disk", "err", err)
		return err
	}
	db.setCachedNode(node, enc)

	return nil
}

func (db *Database) concurrentCommit(hash common.ExtHash, resultCh chan<- commitResult, childIndex int) {
	logger.Trace("concurrentCommit start", "childIndex", childIndex)
	defer logger.Trace("concurrentCommit end", "childIndex", childIndex)
	db.commit(hash, resultCh)
	resultCh <- commitResult{common.ExtHash{}, nil}
}

// Commit iterates over all the children of a particular node, writes them out
// to disk, forcefully tearing down all references in both directions.
// The root must be a state root.
//
// As a side effect, all pre-images accumulated up to this point are also written.
func (db *Database) Commit(root common.Hash, report bool, blockNum uint64) error {
	defer db.holdWrites()()
	hash := root.ExtendZero()
	// Create a database batch to flush persistent data out. It is important that
	// outside code doesn't see an inconsistent state (referenced data removed from
	// memory cache during commit but not yet in persistent database). This is ensured
	// by only uncaching existing data when the database write finalizes.
	db.lock.RLock()

	commitStart := time.Now()
	writePreimages(db.table(database.Preimages), 0, db.preimages)
	writePruningMarks(db.table(database.PruningMarks), db.pruningMarks)
	numPreimages := len(db.preimages)
	numPruningMarks := len(db.pruningMarks)

	// Move the trie itself into the batch, flushing if enough data is accumulated
	numNodes, nodesSize := len(db.nodes), db.nodesSize
	if err := db.writeBatchNodes(hash); err != nil {
		db.lock.RUnlock()
		return err
	}

	db.lock.RUnlock()

	// Write successful, clear out the flushed data
	db.lock.Lock()
	defer db.lock.Unlock()

	db.preimages = make(map[common.Hash][]byte)
	db.preimagesSize = 0
	db.pruningMarks = []pruningMark{}

	uncacheStart := time.Now()
	db.uncache(hash)
	commitEnd := time.Now()

	memcacheUncacheTimeGauge.Update(int64(commitEnd.Sub(uncacheStart)))
	memcacheCommitTimeGauge.Update(int64(commitEnd.Sub(commitStart)))
	memcacheCommitSizeMeter.Mark(int64(nodesSize - db.nodesSize))
	memcacheCommitNodesMeter.Mark(int64(numNodes - len(db.nodes)))

	localLogger := logger.Info
	if !report {
		localLogger = logger.Debug
	}
	localLogger("Persisted trie from memory database", "blockNum", blockNum,
		"updated nodes", numNodes-len(db.nodes), "updated nodes size", nodesSize-db.nodesSize,
		"time", commitEnd.Sub(commitStart), "gcnodes", db.gcnodes, "gcsize", db.gcsize, "gctime", db.gctime,
		"livenodes", len(db.nodes), "livesize", db.nodesSize, "preimages", numPreimages, "pruningMarks", numPruningMarks)

	// Reset the garbage collection statistics
	db.gcnodes, db.gcsize, db.gctime = 0, 0, 0
	db.flushnodes, db.flushsize, db.flushtime = 0, 0, 0
	return nil
}

// commit iteratively encodes nodes from parents to child nodes.
func (db *Database) commit(hash common.ExtHash, resultCh chan<- commitResult) {
	node, ok := db.nodes[hash]
	if !ok {
		return
	}
	for _, child := range node.childs() {
		db.commit(child, resultCh)
	}
	enc := node.rlp()
	resultCh <- commitResult{hash, enc}

	db.setCachedNode(hash, enc)
}

// uncache is the post-processing step of a commit operation where the already
// persisted trie is removed from the cache. The reason behind the two-phase
// commit is to ensure consistent data availability while moving from memory
// to disk.
func (db *Database) uncache(hash common.ExtHash) {
	// If the node does not exists, we're done on this path
	node, ok := db.nodes[hash]
	if !ok {
		return
	}
	// Node still exists, remove it from the flush-list
	db.removeNodeInFlushList(hash)
	// Uncache the node's subtries and remove the node itself too
	for _, child := range node.childs() {
		db.uncache(child)
	}
	delete(db.nodes, hash)
	db.nodesSize -= common.StorageSize(common.HashLength + int(node.size))
}

// Size returns the current database size of the memory cache in front of the
// persistent database layer.
func (db *Database) Size() (common.StorageSize, common.StorageSize, common.StorageSize) {
	db.lock.RLock()
	defer db.lock.RUnlock()

	// db.nodesSize only contains the useful data in the cache, but when reporting
	// the total memory consumption, the maintenance metadata is also needed to be
	// counted. For every useful node, we track 2 extra hashes as the flushlist.
	flushlistSize := common.StorageSize((len(db.nodes) - 1) * 2 * common.HashLength)
	return db.nodesSize + flushlistSize, db.nodesSize, db.preimagesSize
}

func (db *Database) removeNodeInFlushList(hash common.ExtHash) {
	node, ok := db.nodes[hash]
	if !ok {
		return
	}

	if hash == db.oldest && hash == db.newest {
		db.oldest = common.ExtHash{}
		db.newest = common.ExtHash{}
	} else if hash == db.oldest {
		db.oldest = node.flushNext
		db.nodes[node.flushNext].flushPrev = common.ExtHash{}
	} else if hash == db.newest {
		db.newest = node.flushPrev
		db.nodes[node.flushPrev].flushNext = common.ExtHash{}
	} else {
		db.nodes[node.flushPrev].flushNext = node.flushNext
		db.nodes[node.flushNext].flushPrev = node.flushPrev
	}
}

func (db *Database) getLastNodeHashInFlushList() common.ExtHash {
	var lastNodeHash common.ExtHash
	nodeHash := db.oldest
	for {
		if _, ok := db.nodes[nodeHash]; ok {
			lastNodeHash = nodeHash
		} else {
			logger.Debug("not found next noode in map of flush list")
			break
		}

		if !common.EmptyExtHash(db.nodes[nodeHash].flushNext) {
			nodeHash = db.nodes[nodeHash].flushNext
		} else {
			logger.Debug("found last noode in map of flush list")
			break
		}
	}
	return lastNodeHash
}

// updateMetricNodes updates the size of Database.nodes
func (db *Database) updateMetricNodes() {
	memcacheNodesGauge.Update(int64(len(db.nodes)))
	if db.trieNodeCache != nil {
		db.trieNodeCache.UpdateStats()
	}
}

var (
	errDisabledTrieNodeCache         = errors.New("trie node cache is disabled, nothing to save to file")
	errSavingTrieNodeCacheInProgress = errors.New("saving trie node cache has been triggered already")
)

// beginSavingTrieNodeCache lets the caller save the trie node cache with
// saveTrieNodeCacheToFile, unless there is none or it is being saved.
func (db *Database) beginSavingTrieNodeCache() error {
	if db.trieNodeCache == nil {
		return errDisabledTrieNodeCache
	}
	if !db.savingTrieNodeCache.CompareAndSwap(false, true) {
		return errSavingTrieNodeCacheInProgress
	}
	return nil
}

// SaveTrieNodeCacheToDisk saves the trie node cache to its file in the
// background.
func (db *Database) SaveTrieNodeCacheToDisk() error {
	if err := db.beginSavingTrieNodeCache(); err != nil {
		return err
	}
	go db.saveTrieNodeCacheToFile(db.trieNodeCacheConfig.FastCacheFileDir, runtime.NumCPU()/2)
	return nil
}

// saveTrieNodeCacheToFile saves the current cached trie nodes to file to reuse when the node restarts.
// The caller has begun the saving with beginSavingTrieNodeCache.
func (db *Database) saveTrieNodeCacheToFile(filePath string, concurrency int) {
	defer db.savingTrieNodeCache.Store(false)
	start := time.Now()
	logger.Info("start saving cache to file",
		"filePath", filePath, "concurrency", concurrency)
	if err := db.trieNodeCache.SaveToFile(filePath, concurrency); err != nil {
		logger.Error("failed to save cache to file",
			"filePath", filePath, "elapsed", time.Since(start), "err", err)
	} else {
		logger.Info("successfully saved cache to file",
			"filePath", filePath, "elapsed", time.Since(start))
	}
}

// saveCachePeriodically atomically saves fast cache data to the given dir with the specified interval.
func (db *Database) saveCachePeriodically(c *TrieNodeCacheConfig, stopCh <-chan struct{}) {
	randomVal := 0.5 + rand.Float64()/2.0 // 0.5 <= randomVal < 1.0
	startTime := time.Duration(int(randomVal * float64(c.FastCacheSavePeriod)))
	logger.Info("first periodic cache saving will be triggered", "after", startTime)

	timer := time.NewTimer(startTime)
	defer timer.Stop()

	for {
		select {
		case <-timer.C:
			if err := db.beginSavingTrieNodeCache(); err != nil {
				logger.Warn("failed to trigger periodic cache saving", "err", err)
			} else {
				db.saveTrieNodeCacheToFile(c.FastCacheFileDir, 1)
			}
			timer.Reset(c.FastCacheSavePeriod)
		case <-stopCh:
			return
		}
	}
}

const (
	// Number of codehash->size associations to keep
	codeSizeCacheSize = 100000

	// Cache size granted for caching clean code.
	codeCacheSize = 64 * 1024 * 1024

	// Number of shards in cache
	shardsCodeSizeCache = 4096
)

// codeCache caches the contract codes read from disk and their sizes. It is
// made on first use, so that a Database that reads no code makes none.
type codeCache struct {
	once  sync.Once
	codes *lru.SizeConstrainedCache[common.Hash, []byte]
	sizes common.Cache
}

func (c *codeCache) get() *codeCache {
	c.once.Do(func() {
		c.codes = lru.NewSizeConstrainedCache[common.Hash, []byte](codeCacheSize)
		c.sizes = getCodeSizeCache()
	})
	return c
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

// ContractCode retrieves a particular contract's code.
func (db *Database) ContractCode(codeHash common.Hash) ([]byte, error) {
	return db.contractCode(codeHash, db.readCode)
}

// contractCodeWithPrefix retrieves a particular contract's code. If the
// code can't be found in the cache, then check the existence with **new**
// db scheme.
func (db *Database) contractCodeWithPrefix(codeHash common.Hash) ([]byte, error) {
	return db.contractCode(codeHash, db.readCodeWithPrefix)
}

// contractCode retrieves a contract's code from the cache or, failing that,
// with read.
func (db *Database) contractCode(codeHash common.Hash, read func(common.Hash) []byte) ([]byte, error) {
	c := db.code.get()
	if code, _ := c.codes.Get(codeHash); len(code) > 0 {
		return code, nil
	}
	code := read(codeHash)
	if len(code) > 0 {
		c.codes.Add(codeHash, code)
		c.sizes.Add(codeHash, len(code))
		return code, nil
	}
	return nil, errors.New("not found")
}

// NodeData returns the trie node or, failing that, the contract code of hash,
// for serving the node data requests. It cannot retrieve the trie nodes keyed
// with an ExtHash, nor the contract codes of the legacy scheme from disk.
func (db *Database) NodeData(hash common.Hash) ([]byte, error) {
	entry, err := db.nodeBlob(hash.ExtendZero())
	if len(entry) == 0 || err != nil {
		// Read the contract code with prefix only to save unnecessary lookups.
		entry, err = db.contractCodeWithPrefix(hash)
	}
	return entry, err
}

// ContractCodeSize retrieves a particular contracts code's size.
func (db *Database) ContractCodeSize(codeHash common.Hash) (int, error) {
	if cached, ok := db.code.get().sizes.Get(codeHash); ok {
		return cached.(int), nil
	}
	code, err := db.ContractCode(codeHash)
	return len(code), err
}

var (
	trieDBNodesSizeBytesGauge = metrics.NewRegisteredGauge("klay/triedb/nodessizebytes", nil)
	trieDBPreimagesSizeGauge  = metrics.NewRegisteredGauge("klay/triedb/preimagessizebytes", nil)
)

// RetentionConfig is how the states committed to memory are kept: when they
// are written to disk, and when the trie nodes they made obsolete are deleted.
type RetentionConfig struct {
	ArchiveMode          bool   // every state is written to disk at once and none is kept in memory
	CacheSize            int    // MiB of trie nodes in memory before the matured ones are written to disk
	BlockInterval        uint   // the state of every BlockInterval-th block is written to disk
	TriesInMemory        uint64 // the number of recent states kept in memory
	LivePruning          bool   // the live pruning is enabled on a new database; once enabled, it stays enabled
	LivePruningRetention uint64 // blocks before the nodes a state made obsolete are deleted; zero keeps them
}

// committedState is the state of a block.
type committedState struct {
	number uint64
	root   common.Hash
}

// Start sets up the live pruning for the chain at block head and starts
// keeping the states committed by CommitState as Config.Retention sets: dropping
// the states leaving memory and deleting the trie nodes they made obsolete. It
// also starts saving the trie node cache to its file periodically if
// configured. Only the trie database of the chain is started, not the ones
// Isolated returns. It does nothing if already started.
func (db *Database) Start(head uint64) error {
	if db.quit != nil {
		return nil
	}
	if err := db.setUpPruning(head); err != nil {
		return err
	}
	db.inMemory = prque.New()
	db.chGC = make(chan committedState, 2048) // downloader.maxResultsProcess
	db.chPrune = make(chan uint64, 2048)      // downloader.maxResultsProcess
	db.quit = make(chan struct{})
	db.wg.Go(db.gcLoop)
	db.wg.Go(db.pruneLoop)

	if c := db.trieNodeCacheConfig; c != nil && c.DumpPeriodically() {
		logger.Info("LocalCache is used for trie node cache, start saving cache to file periodically",
			"dir", c.FastCacheFileDir, "period", c.FastCacheSavePeriod)
		db.wg.Go(func() { db.saveCachePeriodically(c, db.quit) })
	}
	return nil
}

// Stop stops the loops Start started. It then writes the states of roots to
// disk, skipping the zero hash, and drops every state kept in memory; with no
// roots, or in the archive mode, where every state is on disk already, it
// writes and drops nothing. number is the head block. It does nothing if not
// started.
func (db *Database) Stop(number uint64, roots ...common.Hash) {
	if db.quit == nil {
		return
	}
	close(db.quit)
	db.wg.Wait()
	db.quit = nil
	if len(roots) > 0 && !db.retention.ArchiveMode {
		for _, root := range roots {
			if root == (common.Hash{}) {
				continue
			}
			logger.Info("Writing cached state to disk", "block", number, "root", root)
			if err := db.Commit(root, true, number); err != nil {
				logger.Error("Failed to commit recent state trie", "err", err)
			}
		}
		for !db.inMemory.Empty() {
			db.dereferenceRoot(db.inMemory.PopItem().(common.Hash))
		}
		for len(db.chGC) > 0 {
			db.dereferenceRoot((<-db.chGC).root)
		}
		if size, _, _ := db.Size(); size != 0 {
			logger.Error("Dangling trie nodes after full cleanup")
		}
	}
}

// Close closes the trie node cache.
func (db *Database) Close() {
	if db.trieNodeCache != nil {
		_ = db.trieNodeCache.Close()
	}
}

// CommitTries writes the new contract codes of a state to disk, commits its
// storage tries and then its account trie to memory, and returns the root of
// the state.
func (db *Database) CommitTries(account StateTrie, storages []StateTrie, codes map[common.Hash][]byte) (common.Hash, error) {
	db.gcLock.RLock()
	defer db.gcLock.RUnlock()
	return db.commitTries(account, storages, codes)
}

// commitTries does the work of CommitTries. The caller holds gcLock, so that no
// trie node the tries refer to is collected meanwhile.
func (db *Database) commitTries(account StateTrie, storages []StateTrie, codes map[common.Hash][]byte) (common.Hash, error) {
	for hash, code := range codes {
		db.writeCode(hash, code)
	}
	for _, tr := range storages {
		if _, err := tr.Commit(nil); err != nil {
			return common.Hash{}, err
		}
	}
	return account.Commit(nil)
}

// CommitState commits the state of block number as CommitTries does, writes the
// preimages to disk, and keeps the state. An archive database writes the tries
// to disk; otherwise they are kept in memory and written to disk if must, every
// BlockInterval blocks, or as memory runs out, and dropped from memory after
// TriesInMemory blocks. It returns the root of the state and whether the state
// was written to disk. The database must be started.
func (db *Database) CommitState(account StateTrie, storages []StateTrie, codes, preimages map[common.Hash][]byte, number uint64, must bool) (common.Hash, bool, error) {
	if db.quit == nil {
		return common.Hash{}, false, errors.New("statedb: CommitState before Start")
	}
	db.gcLock.RLock()
	defer db.gcLock.RUnlock()

	root, err := db.commitTries(account, storages, codes)
	if err != nil {
		return common.Hash{}, false, err
	}
	db.writePreimages(number, preimages)
	written, err := db.keepState(root, number, must)
	return root, written, err
}

// keepState keeps the state of root, committed to memory as the state of block
// number, as CommitState does.
func (db *Database) keepState(root common.Hash, number uint64, must bool) (bool, error) {
	db.commitMu.Lock()
	defer db.commitMu.Unlock()
	db.updateMetricNodes()

	if db.retention.ArchiveMode {
		if err := db.Commit(root, false, number); err != nil {
			return false, err
		}
	} else {
		db.referenceRoot(root) // metadata reference to keep trie alive

		// If we exceeded our memory allowance, flush matured singleton nodes to disk
		var (
			nodesSize, _, preimagesSize = db.Size()
			nodesSizeLimit              = common.StorageSize(db.retention.CacheSize) * 1024 * 1024
		)
		trieDBNodesSizeBytesGauge.Update(int64(nodesSize))
		trieDBPreimagesSizeGauge.Update(int64(preimagesSize))

		if nodesSize > nodesSizeLimit || preimagesSize > 4*1024*1024 {
			// NOTE-Kaia Not to change the original behavior, error is not returned.
			// Error should be returned if it is thought to be safe in the future.
			if err := db.cap(nodesSizeLimit - database.IdealBatchSize); err != nil {
				logger.Error("Error from trieDB.Cap", "err", err, "limit", nodesSizeLimit-database.IdealBatchSize)
			}
		}

		written := must || number%uint64(db.retention.BlockInterval) == 0
		var err error
		if written {
			err = db.writeState(root, number)
		}

		db.chGC <- committedState{number, root}
		if err != nil || !written {
			return false, err
		}
	}
	if db.LivePruning() {
		db.chPrune <- number
	}
	return true, nil
}

// EnablePruning writes the live pruning flag to the database if the chain at
// head has not advanced yet. Once written, the flag stays.
func (db *Database) EnablePruning(head uint64) error {
	if db.readPruningEnabled() {
		return nil
	}
	if head > 0 {
		return errors.New("cannot enable live pruning after chain has advanced")
	}
	logger.Info("Writing live pruning flag to database")
	db.writePruningEnabled()
	return nil
}

// setUpPruning enables the live pruning if the retention enables it, and logs
// whether it runs.
func (db *Database) setUpPruning(head uint64) error {
	if db.retention.LivePruning {
		if err := db.EnablePruning(head); err != nil {
			return err
		}
	}

	switch {
	case db.LivePruning():
		logger.Info("Live pruning is enabled", "retention", db.retention.LivePruningRetention)
	case !db.readPruningEnabled():
		logger.Info("Live pruning is disabled because flag not stored in database")
	default:
		logger.Info("Live pruning is disabled because retention is set to zero")
	}
	return nil
}

// LivePruning reports whether the trie nodes the states written to disk made
// obsolete are deleted.
func (db *Database) LivePruning() bool {
	return db.readPruningEnabled() && db.retention.LivePruningRetention != 0
}

// gcLoop drops from memory the states older than TriesInMemory blocks.
func (db *Database) gcLoop() {
	for {
		select {
		case block := <-db.chGC:
			db.inMemory.Push(block.root, -int64(block.number))
			logger.Trace("Push GC block", "blkNum", block.number, "hash", block.root.String())

			blkNum := block.number
			if blkNum <= db.retention.TriesInMemory {
				continue
			}

			// Garbage collect anything below our required write retention
			chosen := blkNum - db.retention.TriesInMemory
			cnt := 0
			for !db.inMemory.Empty() {
				root, number := db.inMemory.Pop()
				if uint64(-number) > chosen {
					db.inMemory.Push(root, number)
					break
				}
				db.dereferenceRoot(root.(common.Hash))
				cnt++
			}
			logger.Debug("GC cached node", "currentBlk", blkNum, "chosenBlk", chosen, "deferenceCnt", cnt)
		case <-db.quit:
			return
		}
	}
}

// pruneLoop deletes the nodes in the pruning marks older than
// LivePruningRetention blocks.
func (db *Database) pruneLoop() {
	// readPruningMarks(1, limit) is very slow because it iterates over the most of MiscDB.
	// readPruningMarks(start, limit) is much faster because it only iterates a small range.
	startNum := uint64(1)

	for {
		select {
		case num := <-db.chPrune:
			if num <= db.retention.LivePruningRetention {
				continue
			}
			limit := num - db.retention.LivePruningRetention // Prune [1, latest - retention]

			startTime := time.Now()
			marks := db.readPruningMarks(startNum, limit+1)
			db.pruneTrieNodes(marks)
			db.deletePruningMarks(marks)
			db.WriteLastPrunedBlockNumber(limit)

			logger.Info("Pruned trie nodes", "number", num, "start", startNum, "limit", limit,
				"count", len(marks), "elapsed", time.Since(startTime))

			startNum = limit + 1
		case <-db.quit:
			return
		}
	}
}
