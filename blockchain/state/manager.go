// Copyright 2026 The Kaia Authors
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

package state

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/VictoriaMetrics/fastcache"
	"github.com/alecthomas/units"
	lru "github.com/hashicorp/golang-lru"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/mclock"
	"github.com/kaiachain/kaia/common/prque"
	"github.com/kaiachain/kaia/log"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/snapshot"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/statedb"
	"github.com/rcrowley/go-metrics"
)

var (
	trieDBNodesSizeBytesGauge = metrics.NewRegisteredGauge("klay/triedb/nodessizebytes", nil)
	trieDBPreimagesSizeGauge  = metrics.NewRegisteredGauge("klay/triedb/preimagessizebytes", nil)
)

// ManagerConfig is how a Manager keeps the states.
type ManagerConfig struct {
	ArchiveMode          bool   // every state is written to disk and none is dropped
	CacheSize            int    // MiB of trie nodes in memory before the matured ones are written to disk
	BlockInterval        uint   // the state of every BlockInterval-th block is written to disk
	TriesInMemory        uint64 // the number of recent states kept in memory
	LivePruning          bool   // the live pruning is enabled on a new database; once enabled, it stays enabled
	LivePruningRetention uint64 // blocks before the nodes a state made obsolete are deleted; zero keeps them
	TrieNodeCacheConfig  *statedb.TrieNodeCacheConfig
	TrieNodeCache        statedb.TrieNodeCache // an existing trie node cache to use instead of one made by TrieNodeCacheConfig
	SnapshotCacheSize    int                   // MB of snapshot entries cached in memory; zero opens no snapshot
	SnapshotAsyncGen     bool                  // the snapshot is generated in the background
}

// Manager keeps the states of one chain: the trie database and the snapshot,
// which states are written to disk, and when the states leaving memory are
// dropped and the nodes they made obsolete are pruned.
type Manager struct {
	db    database.Tables
	cfg   ManagerConfig
	sdb   stateDatabase
	snaps *snapshot.Tree

	triegc  *prque.Prque // the roots in memory, by block number
	chGC    chan gcRoot
	chPrune chan uint64

	chainLock sync.Locker    // held while a migration finishes, so that no block is written meanwhile
	quit      chan struct{}  // closed as the node stops
	wg        sync.WaitGroup // the running goroutines

	mu            sync.Mutex
	lastCommitted *types.Header   // the last block whose state was written to disk
	task          taskKind        // the running maintenance task; one runs at a time
	taskStop      chan struct{}   // closed to stop the running task
	mig           migrationStatus // the progress of the last migration
}

type gcRoot struct {
	root   common.Hash
	number uint64
}

func NewManager(db database.Tables, cfg ManagerConfig) *Manager {
	if cfg.TrieNodeCacheConfig == nil {
		cfg.TrieNodeCacheConfig = statedb.GetEmptyTrieNodeCacheConfig()
	}
	var sdb stateDatabase
	if cfg.TrieNodeCache != nil {
		sdb = newDatabaseWithExistingCache(db, cfg.TrieNodeCache)
	} else {
		sdb = newDatabaseWithNewCache(db, cfg.TrieNodeCacheConfig)
	}
	m := &Manager{
		db:      db,
		cfg:     cfg,
		sdb:     sdb,
		triegc:  prque.New(),
		chGC:    make(chan gcRoot, 2048), // downloader.maxResultsProcess
		chPrune: make(chan uint64, 2048), // downloader.maxResultsProcess
		quit:    make(chan struct{}),
	}
	return m
}

// TrieNodeCache returns the trie node cache of the state database.
func (m *Manager) TrieNodeCache() statedb.TrieNodeCache { return m.sdb.TrieDB().TrieNodeCache() }

// MemoryNodesSize returns the size of the trie nodes held in memory in front of
// the disk.
func (m *Manager) MemoryNodesSize() common.StorageSize {
	size, _, _ := m.sdb.TrieDB().Size()
	return size
}

// UpdateMetricNodes updates the metrics of the trie nodes in memory and the
// trie node cache.
func (m *Manager) UpdateMetricNodes() { m.sdb.TrieDB().UpdateMetricNodes() }

// NodeData returns the trie node or, failing that, the contract code of hash,
// for serving the node data requests. It cannot retrieve the trie nodes keyed
// with an ExtHash, nor the contract codes of the legacy scheme from disk.
func (m *Manager) NodeData(hash common.Hash) ([]byte, error) {
	entry, err := m.sdb.TrieDB().Node(hash.ExtendZero())
	if len(entry) == 0 || err != nil {
		// Read the contract code with prefix only to save unnecessary lookups.
		entry, err = m.sdb.ContractCodeWithPrefix(hash)
	}
	return entry, err
}

// ContractCode retrieves the contract code of hash from the cache or disk.
func (m *Manager) ContractCode(hash common.Hash) ([]byte, error) { return m.sdb.ContractCode(hash) }

// AccountIterator steps over the accounts of a state in the order of their
// hashes.
type AccountIterator interface {
	Next() bool
	Error() error
	Hash() common.Hash
	Account() []byte // the RLP encoded account
	Release()
}

// StorageIterator steps over the slots of a storage in the order of their
// hashes.
type StorageIterator interface {
	Next() bool
	Error() error
	Hash() common.Hash
	Slot() []byte
	Release()
}

var (
	errNoSnapshot = errors.New("no snapshot")

	// ErrEmptyPathSet is the error of TrieNodesByPath for a path set with no
	// path.
	ErrEmptyPathSet = errors.New("zero-item pathset requested")
)

// AccountIterator returns an iterator over the accounts of the state of root
// from origin, for serving account ranges.
func (m *Manager) AccountIterator(root, origin common.Hash) (AccountIterator, error) {
	if m.snaps == nil {
		return nil, errNoSnapshot
	}
	return m.snaps.AccountIterator(root, origin)
}

// StorageIterator returns an iterator over the slots of the storage of the
// account of accountHash in the state of root from origin, for serving storage
// ranges.
func (m *Manager) StorageIterator(root, accountHash, origin common.Hash) (StorageIterator, error) {
	if m.snaps == nil {
		return nil, errNoSnapshot
	}
	return m.snaps.StorageIterator(root, accountHash, origin)
}

// ProveAccountRange returns the Merkle proof of the accounts at origin and,
// unless it is zero, last in the state of root, for serving account ranges.
func (m *Manager) ProveAccountRange(root, origin, last common.Hash) ([][]byte, error) {
	tr, err := m.sdb.openTrie(root, nil)
	if err != nil {
		return nil, err
	}
	return tr.ProveRange(origin, last)
}

// ProveStorageRange returns the Merkle proof of the slots at origin and,
// unless it is zero, last in the storage of the account of accountHash in the
// state of root, for serving storage ranges.
func (m *Manager) ProveStorageRange(root, accountHash, origin, last common.Hash) ([][]byte, error) {
	accTrie, err := m.sdb.openTrie(root, nil)
	if err != nil {
		return nil, err
	}
	acc, err := accountByHash(accTrie, accountHash)
	if err != nil {
		return nil, err
	}
	pacc := account.GetProgramAccount(acc)
	if pacc == nil {
		return nil, fmt.Errorf("account %x has no storage", accountHash)
	}
	stTrie, err := m.sdb.openStorageTrie(common.Address{}, pacc.GetStorageRoot(), nil)
	if err != nil {
		return nil, err
	}
	return stTrie.ProveRange(origin, last)
}

// accountByHash returns the account at the hashed key hash of the account trie
// tr, or nil if there is none.
func accountByHash(tr statedb.StateTrie, hash common.Hash) (account.Account, error) {
	it := statedb.NewIterator(tr.NodeIterator(hash[:]))
	if !it.Next() || !bytes.Equal(it.Key, hash[:]) {
		return nil, it.Err
	}
	serializer := account.NewAccountSerializer()
	if err := rlp.DecodeBytes(it.Value, serializer); err != nil {
		return nil, err
	}
	return serializer.GetAccount(), nil
}

// TrieNodesByPath returns the trie nodes at the paths of pathsets in the state
// of root, for serving trie node requests. A path set is the path of a node in
// the account trie, or the hash of an account and paths in its storage trie.
// limit reports whether to stop at bytes of nodes and loads, the trie hash
// expansions that count the database reads. It returns no node if the state of
// root is not available.
func (m *Manager) TrieNodesByPath(root common.Hash, pathsets [][][]byte, limit func(bytes uint64, loads int) bool) ([][]byte, error) {
	accTrie, err := m.sdb.openTrie(root, nil)
	if err != nil {
		// We don't have the requested state available, bail out
		return nil, nil
	}
	// The account of a storage path set is read from the snapshot if it has the
	// state of root, or else from the account trie.
	var snap snapshot.Snapshot
	if m.snaps != nil {
		snap = m.snaps.Snapshot(root)
	}
	readAccount := func(hash common.Hash) (account.Account, error) {
		if snap != nil {
			return snap.Account(hash)
		}
		return accountByHash(accTrie, hash)
	}
	// Retrieve trie nodes until the limit is reached
	var (
		nodes [][]byte
		bytes uint64
		loads int // Trie hash expansions to count database reads
	)
	for _, pathset := range pathsets {
		switch len(pathset) {
		case 0:
			// Ensure we penalize invalid requests
			return nil, ErrEmptyPathSet

		case 1:
			// If we're only retrieving an account trie node, fetch it directly
			blob, resolved, err := accTrie.TryGetNode(pathset[0])
			loads += resolved // always account database reads, even for failures
			if err != nil {
				break
			}
			nodes = append(nodes, blob)
			bytes += uint64(len(blob))

		default:
			// Storage slots requested, open the storage trie and retrieve from there
			acc, err := readAccount(common.BytesToHash(pathset[0]))
			loads++ // always account database reads, even for failures
			if err != nil || acc == nil {
				break
			}
			pacc := account.GetProgramAccount(acc)
			if pacc == nil {
				break
			}
			stTrie, err := m.sdb.openStorageTrie(common.Address{}, pacc.GetStorageRoot(), nil)
			loads++ // always account database reads, even for failures
			if err != nil {
				break
			}
			for _, path := range pathset[1:] {
				blob, resolved, err := stTrie.TryGetNode(path)
				loads += resolved // always account database reads, even for failures
				if err != nil {
					break
				}
				nodes = append(nodes, blob)
				bytes += uint64(len(blob))

				// Sanity check limits to avoid DoS on the store trie loads
				if limit(bytes, loads) {
					break
				}
			}
		}
		// Abort request processing if we've exceeded our limits
		if limit(bytes, loads) {
			break
		}
	}
	return nodes, nil
}

// DisableSnapshots stops maintaining the snapshot, for the snap sync to write
// its data in place, and reports whether there is a snapshot.
func (m *Manager) DisableSnapshots() bool {
	if m.snaps == nil {
		return false
	}
	m.snaps.Disable()
	return true
}

// ModifiedAccounts returns the addresses of the accounts that differ between
// the states of start and end.
func (m *Manager) ModifiedAccounts(start, end common.Hash) ([]common.Address, error) {
	oldTrie, err := m.sdb.openTrie(start, nil)
	if err != nil {
		return nil, err
	}
	newTrie, err := m.sdb.openTrie(end, nil)
	if err != nil {
		return nil, err
	}
	iter, err := newTrie.DiffIterator(oldTrie)
	if err != nil {
		return nil, err
	}

	var dirty []common.Address
	for iter.Next() {
		key := newTrie.GetKey(iter.Key)
		if key == nil {
			return nil, fmt.Errorf("no preimage found for hash %x", iter.Key)
		}
		dirty = append(dirty, common.BytesToAddress(key))
	}
	return dirty, nil
}

// ModifiedStorageNodes calls visit with the hash of each node of the storage
// trie of the contract at addr in the state of end that is not in the state of
// start.
func (m *Manager) ModifiedStorageNodes(addr common.Address, start, end common.Hash, visit func(hash common.Hash)) error {
	startRoot, err := contractStorageRoot(start, m.sdb, addr)
	if err != nil {
		return err
	}
	endRoot, err := contractStorageRoot(end, m.sdb, addr)
	if err != nil {
		return err
	}
	oldTrie, err := m.sdb.openStorageTrie(addr, startRoot, nil)
	if err != nil {
		return err
	}
	newTrie, err := m.sdb.openStorageTrie(addr, endRoot, nil)
	if err != nil {
		return err
	}
	iter, err := newTrie.DiffIterator(oldTrie)
	if err != nil {
		return err
	}
	for iter.Next() {
		visit(common.BytesToHash(iter.Key))
	}
	return nil
}

// ForEachTrieNode calls fn with each node of the state trie of root, of the
// storage tries and of the codes it refers to, read apart from the live trie
// database. typ is "state", "state_leaf", "storage", "storage_leaf" or "code",
// and path is the hex path of the node in its trie. It returns the error of
// opening the state of root, and the error that ended the walk early.
func (m *Manager) ForEachTrieNode(root common.Hash, fn func(typ string, hash, parent common.Hash, path []byte)) (openErr, walkErr error) {
	it, err := newNodeIterator(m.sdb.isolated(), root)
	if err != nil {
		return err, nil
	}
	for it.Next() {
		fn(it.Type, it.Hash, it.Parent, it.Path)
	}
	return nil, it.Error
}

// SubTrieRoots returns the hashes of the children of the root node of the
// state trie of root, to walk the trie in parallel from each.
func (m *Manager) SubTrieRoots(root common.Hash) ([]common.Hash, error) {
	children, err := m.sdb.TrieDB().NodeChildren(root.ExtendZero())
	if err != nil {
		return nil, err
	}
	roots := make([]common.Hash, len(children))
	for i, child := range children {
		roots[i] = child.Unextend()
	}
	return roots, nil
}

// OpenFlatTrie makes the states of dbm use the flat trie. Call it right after
// opening dbm, before any state of it is read.
func OpenFlatTrie(dbm database.DBManager) error {
	return statedb.OpenFlatTrie(dbm)
}

// UsesFlatTrie reports whether the states use the flat trie.
func (m *Manager) UsesFlatTrie() bool {
	return m.sdb.TrieDB().FlatTrie() != nil
}

// Preimage returns the preimage of hash written to disk, or nil if there is
// none.
func (m *Manager) Preimage(hash common.Hash) []byte {
	return m.sdb.TrieDB().ReadPreimage(hash)
}

// VerifySnapshot checks the snapshot of the state of root against its trie,
// opening the snapshot written to disk for the state of head without
// regenerating it.
func (m *Manager) VerifySnapshot(head, root common.Hash) error {
	snaps, err := snapshot.New(m.db, m.sdb.TrieDB(), m.cfg.SnapshotCacheSize, head, false, false, false)
	if err != nil {
		logger.Error("Failed to open snapshot tree", "err", err)
		return err
	}
	return snaps.Verify(root)
}

// OpenSnapshots loads the snapshot of the head state, regenerating it if
// loading fails, unless the snapshot is disabled.
func (m *Manager) OpenSnapshots(head *types.Header) {
	if m.cfg.SnapshotCacheSize <= 0 {
		return
	}
	// If the chain was rewound past the snapshot persistent layer (causing a
	// recovery block number to be persisted to disk), check if we're still in
	// recovery mode and in that case, don't invalidate the snapshot on a head
	// mismatch.
	var recover bool
	if layer := snapshot.ReadRecoveryNumber(m.db); layer != nil && *layer > head.Number.Uint64() {
		logger.Warn("Enabling snapshot recovery", "chainhead", head.Number.Uint64(), "diskbase", *layer)
		recover = true
	}
	m.snaps, _ = snapshot.New(m.db, m.sdb.TrieDB(), m.cfg.SnapshotCacheSize, head.Root, m.cfg.SnapshotAsyncGen, true, recover)
}

// RebuildSnapshots drops the snapshot and regenerates it for root in the
// background.
func (m *Manager) RebuildSnapshots(root common.Hash) {
	if m.snaps != nil {
		m.snaps.Rebuild(root)
	}
}

// Start starts dropping the states leaving memory, pruning, and saving the
// trie node cache if configured.
func (m *Manager) Start(chainLock sync.Locker) {
	m.chainLock = chainLock
	m.gcLoop()
	m.pruneLoop()

	if cfg := m.cfg.TrieNodeCacheConfig; cfg.DumpPeriodically() {
		logger.Info("LocalCache is used for trie node cache, start saving cache to file periodically",
			"dir", cfg.FastCacheFileDir, "period", cfg.FastCacheSavePeriod)
		trieDB := m.sdb.TrieDB()
		m.wg.Go(func() {
			trieDB.SaveCachePeriodically(cfg, m.quit)
		})
	}
}

// Stop stops the loops, journals the snapshot of head, and writes the state of
// recent and the one the snapshot is based on to disk. recent is nil if it was
// not found.
func (m *Manager) Stop(head, recent *types.Header) error {
	close(m.quit)
	m.wg.Wait()

	// Ensure that the entirety of the state snapshot is journalled to disk.
	var snapBase common.Hash
	if m.snaps != nil {
		var err error
		if snapBase, err = m.snaps.Journal(head.Root); err != nil {
			logger.Error("Failed to journal state snapshot", "err", err)
		}
		m.snaps.Release()
	}
	triedb := m.sdb.TrieDB()
	if !m.cfg.ArchiveMode {
		if recent == nil {
			return errors.New("recent block not found")
		}
		number := head.Number.Uint64()
		logger.Info("Writing cached state to disk", "block", recent.Number, "hash", recent.Hash(), "root", recent.Root)
		if err := triedb.Commit(recent.Root, true, number); err != nil {
			logger.Error("Failed to commit recent state trie", "err", err)
		}
		if snapBase != (common.Hash{}) {
			logger.Info("Writing snapshot state to disk", "root", snapBase)
			if err := triedb.Commit(snapBase, true, number); err != nil {
				logger.Error("Failed to commit recent state trie", "err", err)
			}
		}
		for !m.triegc.Empty() {
			triedb.Dereference(m.triegc.PopItem().(common.Hash))
		}
		if size, _, _ := triedb.Size(); size != 0 {
			logger.Error("Dangling trie nodes after full cleanup")
		}
	}
	if triedb.TrieNodeCache() != nil {
		_ = triedb.TrieNodeCache().Close()
	}
	return nil
}

// Commit commits the state of header. An archive node writes it to disk; other
// nodes keep it in memory and write it every BlockInterval blocks, when the
// chain requires it, or as memory runs out.
func (m *Manager) Commit(header *types.Header, sdb *StateDB, mustCommit bool) error {
	sdb.db.rLockGCCachedNode()
	defer sdb.db.rUnlockGCCachedNode()

	number := header.Number.Uint64()
	root, err := sdb.Commit(true)
	if err != nil {
		return err
	}
	m.updateSnapshots(sdb, root)
	trieDB := m.sdb.TrieDB()
	trieDB.UpdateMetricNodes()

	if m.cfg.ArchiveMode {
		if err := trieDB.Commit(root, false, number); err != nil {
			return err
		}
		m.startPreparedMigration(number, root)
		m.SetLastCommitted(header)

		if m.livePruning() {
			m.chPrune <- number
		}
		return nil
	}

	trieDB.ReferenceRoot(root) // metadata reference to keep trie alive

	// If we exceeded our memory allowance, flush matured singleton nodes to disk
	var (
		nodesSize, _, preimagesSize = trieDB.Size()
		nodesSizeLimit              = common.StorageSize(m.cfg.CacheSize) * 1024 * 1024
	)
	trieDBNodesSizeBytesGauge.Update(int64(nodesSize))
	trieDBPreimagesSizeGauge.Update(int64(preimagesSize))

	if nodesSize > nodesSizeLimit || preimagesSize > 4*1024*1024 {
		// NOTE-Kaia Not to change the original behavior, error is not returned.
		// Error should be returned if it is thought to be safe in the future.
		if err := trieDB.Cap(nodesSizeLimit - database.IdealBatchSize); err != nil {
			logger.Error("Error from trieDB.Cap", "err", err, "limit", nodesSizeLimit-database.IdealBatchSize)
		}
	}

	if mustCommit || m.commitRequiredAt(number) {
		if err := trieDB.Commit(header.Root, true, number); err != nil {
			return err
		}
		logger.Trace("Committed the state trie into the disk", "blocknum", number)

		if m.startPreparedMigration(number, root) {
			// flush referenced trie nodes out to new stateTrieDB
			if err := trieDB.Cap(0); err != nil {
				logger.Error("Error from trieDB.Cap by state migration", "err", err)
			}
		}
		m.SetLastCommitted(header)

		if m.livePruning() {
			m.chPrune <- number
		}

		if dm := trieDB.FlatTrie(); dm != nil {
			if err := dm.CommitWrites(); err != nil {
				return err
			}
			logger.Info("Committed domains manager changes into the disk", "blocknum", number)
		}
	}

	m.chGC <- gcRoot{root, number}
	return nil
}

func (m *Manager) commitRequiredAt(number uint64) bool {
	return m.migrationPrepared() || number%uint64(m.cfg.BlockInterval) == 0
}

// updateSnapshots adds the changes sdb committed as root to the snapshot as a
// new layer, keeping 128 layers in memory.
func (m *Manager) updateSnapshots(sdb *StateDB, root common.Hash) {
	if sdb.snap == nil {
		return
	}
	if EnabledExpensive {
		defer func(start time.Time) { sdb.SnapshotCommits += time.Since(start) }(time.Now())
	}
	// Only update if there's a state transition
	if parent := sdb.snap.Root(); parent != root {
		if err := m.snaps.Update(root, parent, sdb.snapDestructs, sdb.snapAccounts, sdb.snapStorage); err != nil {
			logger.Warn("Failed to update snapshot tree", "from", parent, "to", root, "err", err)
		}

		// Keep 128 diff layers in the memory, persistent layer is 129th.
		// - head layer is paired with HEAD state
		// - head-1 layer is paired with HEAD-1 state
		// - head-127 layer(bottom-most diff layer) is paired with HEAD-127 state
		if err := m.snaps.Cap(root, 128); err != nil {
			logger.Warn("Failed to cap snapshot tree", "root", root, "layers", 128, "err", err)
		}
	}
	sdb.snap, sdb.snapDestructs, sdb.snapAccounts, sdb.snapStorage = nil, nil, nil, nil
}

func (m *Manager) SetLastCommitted(header *types.Header) {
	m.mu.Lock()
	m.lastCommitted = header
	m.mu.Unlock()
}

// WritePreimages writes the preimages collected by sdb, the state of header,
// to disk.
func (m *Manager) WritePreimages(header *types.Header, sdb *StateDB) {
	m.sdb.TrieDB().WritePreimages(header.Number.Uint64(), sdb.preimages)
}

// EnablePruning writes the live pruning flag to the database if the chain at
// head has not advanced yet. Once written, the flag stays.
func (m *Manager) EnablePruning(head uint64) error {
	if m.sdb.TrieDB().ReadPruningEnabled() {
		return nil
	}
	if head > 0 {
		return errors.New("cannot enable live pruning after chain has advanced")
	}
	logger.Info("Writing live pruning flag to database")
	m.sdb.TrieDB().WritePruningEnabled()
	return nil
}

// SetUpPruning enables the live pruning if the config enables it. The live
// pruning runs according to the flag in the database, regardless of the config,
// unless the retention is zero.
func (m *Manager) SetUpPruning(head uint64) error {
	if m.cfg.LivePruning {
		if err := m.EnablePruning(head); err != nil {
			return err
		}
	}

	if m.sdb.TrieDB().ReadPruningEnabled() && m.cfg.LivePruningRetention != 0 {
		logger.Info("Live pruning is enabled", "retention", m.cfg.LivePruningRetention)
	} else if !m.sdb.TrieDB().ReadPruningEnabled() {
		logger.Info("Live pruning is disabled because flag not stored in database")
	} else if m.cfg.LivePruningRetention == 0 {
		logger.Info("Live pruning is disabled because retention is set to zero")
	}
	return nil
}

// livePruning reports whether the nodes a state made obsolete are deleted.
func (m *Manager) livePruning() bool {
	return m.sdb.TrieDB().ReadPruningEnabled() && m.cfg.LivePruningRetention != 0
}

// gcLoop drops from memory the states older than TriesInMemory blocks.
func (m *Manager) gcLoop() {
	trieDB := m.sdb.TrieDB()

	m.wg.Go(func() {
		for {
			select {
			case block := <-m.chGC:
				m.triegc.Push(block.root, -int64(block.number))
				logger.Trace("Push GC block", "blkNum", block.number, "hash", block.root.String())

				blkNum := block.number
				if blkNum <= m.cfg.TriesInMemory {
					continue
				}

				// Garbage collect anything below our required write retention
				chosen := blkNum - m.cfg.TriesInMemory
				cnt := 0
				for !m.triegc.Empty() {
					root, number := m.triegc.Pop()
					if uint64(-number) > chosen {
						m.triegc.Push(root, number)
						break
					}
					trieDB.Dereference(root.(common.Hash))
					cnt++
				}
				logger.Debug("GC cached node", "currentBlk", blkNum, "chosenBlk", chosen, "deferenceCnt", cnt)
			case <-m.quit:
				return
			}
		}
	})
}

// pruneLoop deletes the nodes in the pruning marks older than
// LivePruningRetention blocks.
func (m *Manager) pruneLoop() {
	// ReadPruningMarks(1, limit) is very slow because it iterates over the most of MiscDB.
	// ReadPruningMarks(start, limit) is much faster because it only iterates a small range.
	startNum := uint64(1)

	m.wg.Go(func() {
		for {
			select {
			case num := <-m.chPrune:
				if num <= m.cfg.LivePruningRetention {
					continue
				}
				limit := num - m.cfg.LivePruningRetention // Prune [1, latest - retention]

				startTime := time.Now()
				marks := m.sdb.TrieDB().ReadPruningMarks(startNum, limit+1)
				m.sdb.TrieDB().PruneTrieNodes(marks)
				m.sdb.TrieDB().DeletePruningMarks(marks)
				m.sdb.TrieDB().WriteLastPrunedBlockNumber(limit)

				logger.Info("Pruned trie nodes", "number", num, "start", startNum, "limit", limit,
					"count", len(marks), "elapsed", time.Since(startTime))

				startNum = limit + 1
			case <-m.quit:
				return
			}
		}
	})
}

// SaveTrieNodeCacheToDisk saves the trie node cache to its file in the
// background.
func (m *Manager) SaveTrieNodeCacheToDisk() error {
	if err := m.sdb.TrieDB().CanSaveTrieNodeCacheToFile(); err != nil {
		return err
	}
	go m.sdb.TrieDB().SaveTrieNodeCacheToFile(m.cfg.TrieNodeCacheConfig.FastCacheFileDir, runtime.NumCPU()/2)
	return nil
}

// GenesisStateAt returns the state to write the genesis block on, on top of
// the state of base.
func (m *Manager) GenesisStateAt(base common.Hash) (*StateDB, error) {
	return openState(base, m.sdb, nil, &statedb.TrieOpts{BaseBlockNumber: 0, CommitGenesis: true})
}

// FlushState writes the trie of the state of root, committed to memory, and
// the preimages collected so far to disk at once, apart from the schedule of
// the chain, as for blocks made outside the chain. number is the block of the
// state.
func (m *Manager) FlushState(root common.Hash, number uint64) error {
	return m.sdb.Commit(root, false, number)
}

// stateUse is what a state is opened for, which decides where it reads from
// and what it marks.
type stateUse int

const (
	forRead     stateUse = iota // read, from the snapshot if there is one
	forProcess                  // process the next block, marking obsolete nodes with live pruning
	forPrefetch                 // warm the trie node cache and be thrown away
	forReplay                   // re-execute blocks apart from the live state database
)

// open returns the state of header for use.
func (m *Manager) open(header *types.Header, use stateUse) (*StateDB, error) {
	root := header.Root
	switch use {
	case forProcess:
		if m.livePruning() {
			return openState(root, m.sdb, m.snaps, &statedb.TrieOpts{PruningBlockNumber: header.Number.Uint64()})
		}
	case forPrefetch:
		var snaps *snapshot.Tree
		if m.cfg.TrieNodeCacheConfig.UseSnapshotForPrefetch {
			snaps = m.snaps
		}
		return openState(root, m.sdb, snaps, &statedb.TrieOpts{Prefetching: true})
	case forReplay:
		return openState(root, m.sdb.isolated(), nil, nil)
	}
	return openState(root, m.sdb, m.snaps, nil)
}

// StateAt returns the state of header.
func (m *Manager) StateAt(header *types.Header) (*StateDB, error) {
	return m.open(header, forRead)
}

// PrunableStateAt returns the state of header for processing the next block.
// With live pruning, the trie marks the nodes a change makes obsolete, which
// are written only if the state is committed.
func (m *Manager) PrunableStateAt(header *types.Header) (*StateDB, error) {
	return m.open(header, forProcess)
}

// PrefetchStateAt returns a throwaway state of header whose reads warm the
// trie node cache.
func (m *Manager) PrefetchStateAt(header *types.Header) (*StateDB, error) {
	return m.open(header, forPrefetch)
}

// IsolatedStateAt returns the state of header on a new state database that
// shares only the trie node cache, so that what is written to the state stays
// out of the live state database.
func (m *Manager) IsolatedStateAt(header *types.Header) (*StateDB, error) {
	return m.open(header, forReplay)
}

// errNotPersisted is the error of PersistentStateAt for a state whose root node
// is not on disk.
var errNotPersisted = errors.New("the node does not exist in cached node")

// PersistentStateAt returns the state of header if its root node is on disk.
func (m *Manager) PersistentStateAt(header *types.Header) (*StateDB, error) {
	if !m.sdb.TrieDB().DoesExistNodeInPersistent(header.Root.ExtendZero()) {
		return nil, errNotPersisted
	}
	return openState(header.Root, m.sdb, m.snaps, nil)
}

// PinnedStateAt returns the state of header, keeping its trie nodes in memory
// until the returned function releases them.
func (m *Manager) PinnedStateAt(header *types.Header) (*StateDB, func(), error) {
	sdb, err := m.StateAt(header)
	if err != nil {
		return nil, nil, err
	}
	trieDB, root := m.sdb.TrieDB(), header.Root
	trieDB.ReferenceRoot(root)
	return sdb, func() { trieDB.Dereference(root) }, nil
}

// AfterBlock writes the changes of sdb to its state database in memory and
// keeps the new state there until ReleaseState, releasing prev, the state sdb
// was opened at, unless prev is the zero hash. It fails if prev is given and
// the new state is not the state of block.
func (m *Manager) AfterBlock(sdb *StateDB, block *types.Block, prev common.Hash) (*StateDB, common.Hash, error) {
	root, err := sdb.Commit(true)
	if err != nil {
		return nil, common.Hash{}, err
	}
	next, err := openState(root, sdb.db, nil, nil)
	if err != nil {
		return nil, common.Hash{}, fmt.Errorf("state reset after block %d failed: %v", block.NumberU64(), err)
	}
	trieDB := sdb.db.TrieDB()
	trieDB.ReferenceRoot(root)
	if !common.EmptyHash(prev) {
		trieDB.Dereference(prev)
		if block.Header().Root != root {
			err = fmt.Errorf("mismatching state root block expected %x reexecuted %x", block.Header().Root, root)
			// Logging here because something went wrong when the state roots disagree even if the execution was successful.
			logger.Error("incorrectly regenerated historical state", "block", block.NumberU64(), "err", err)
			return nil, common.Hash{}, fmt.Errorf("incorrectly regenerated historical state for block %d: %v", block.NumberU64(), err)
		}
	}
	return next, root, nil
}

// ReleaseState drops a reference to the state of root kept in memory by the
// state database of sdb, such as the one AfterBlock or PinnedStateAt keeps.
func (m *Manager) ReleaseState(sdb *StateDB, root common.Hash) {
	sdb.db.TrieDB().Dereference(root)
}

// CheckMerkleState returns the error of opening the Merkle account trie of
// root, which fast sync writes even if the flat trie is used.
func (m *Manager) CheckMerkleState(root common.Hash) error {
	return m.sdb.TrieDB().CheckMerkleState(root)
}

// HasState reports whether the state trie of root is available.
func (m *Manager) HasState(root common.Hash) bool {
	_, err := m.sdb.openTrie(root, nil)
	return err == nil
}

// CheckRewind returns an error if the state of head may be pruned, so that the
// chain cannot rewind to it.
func (m *Manager) CheckRewind(head uint64) error {
	// With the live pruning enabled, an attempt to SetHead into a state-pruned block number
	// may result in an infinite loop, trying to find the existing block (probably the genesis block).
	// If the target `head` is below the surviving block numbers, SetHead early exits with an error.
	if lastPruned, err := m.sdb.TrieDB().ReadLastPrunedBlockNumber(); err == nil && head <= lastPruned {
		return fmt.Errorf("[SetHead] Cannot rewind to a state-pruned block number. lastPrunedBlock=%d targetHead=%d",
			lastPruned, head)
	}
	return nil
}

// Rewind returns the first block from head down whose state is available and
// which is not above the block of root beyond, if beyond is given, and the
// number of the block of beyond, or zero if it was not passed.
func (m *Manager) Rewind(head *types.Header, beyond common.Hash, blockHeader func(hash common.Hash, number uint64) *types.Header, genesis *types.Header) (*types.Header, uint64, error) {
	var beyondNumber uint64
	passed := beyond == (common.Hash{})
	h := head
	for {
		// If a root threshold was requested but not yet crossed, check
		if !passed && h.Root == beyond {
			passed, beyondNumber = true, h.Number.Uint64()
		}
		if _, err := m.StateAt(h); err != nil {
			// Rewound state missing, rolled back to the parent block, reset to genesis
			logger.Trace("Block state missing, rewinding further", "number", h.Number, "hash", h.Hash())
			if parent := blockHeader(h.ParentHash, h.Number.Uint64()-1); parent != nil {
				h = parent
				continue
			}
			logger.Error("Missing block in the middle, aiming genesis", "number", h.Number.Uint64()-1, "hash", h.ParentHash)
			h = genesis
		}
		if passed || h.Number.Uint64() == 0 {
			logger.Debug("Rewound to block with state", "number", h.Number, "hash", h.Hash().String())
			break
		}
		// if the block has state, then rewind first
		logger.Debug("Skipping block with threshold state", "number", h.Number, "hash", h.Hash().String(), "root", h.Root.String())
		h = blockHeader(h.ParentHash, h.Number.Uint64()-1) // Keep rewinding
	}
	if h.Number.Uint64() == 0 {
		if _, err := m.StateAt(h); err != nil {
			return nil, 0, errors.New("rewound to block number 0, but repair failed")
		}
	}
	return h, beyondNumber, nil
}

// SnapshotDiskRoot returns the root of the snapshot disk layer, which a chain
// whose head state is missing must rewind past, or the zero hash if the
// snapshot is disabled.
func (m *Manager) SnapshotDiskRoot() common.Hash {
	if m.cfg.SnapshotCacheSize <= 0 {
		return common.Hash{}
	}
	return snapshot.ReadRoot(m.db)
}

// SetSnapshotRecovery records that the chain was rewound below the snapshot
// disk layer of block number, so the snapshot recovers instead of being
// rebuilt.
func (m *Manager) SetSnapshotRecovery(number uint64) {
	if number != 0 {
		snapshot.WriteRecoveryNumber(m.db, number)
	}
}

const (
	DefaultWarmUpMinLoad        = 90
	DefaultWarmUpReportInterval = time.Second * 10
)

var errNotInWarmUp = errors.New("not in warm up")

var errQuitBySignal = errors.New("quit by signal")

// taskKind is the kind of maintenance task Manager runs.
type taskKind int

const (
	noTask                taskKind = iota
	preparedMigrationTask          // a migration that starts at the next state written to disk
	migrationTask
	warmUpTask
)

// migrationStatus is the progress of the last state trie migration.
type migrationStatus struct {
	read, committed, pending int
	progress                 float64
	err                      error
}

func migrationCommit(s *statedb.TrieSync, batch database.TablesBatch) (int, error) {
	written, err := s.Commit(batch)
	if written == 0 || err != nil {
		return written, err
	}

	if batch.ValueSize() > database.IdealBatchSize {
		if err := batch.Write(); err != nil {
			return 0, fmt.Errorf("DB write error: %v", err)
		}
		batch.Reset()
	}

	return written, nil
}

func concurrentRead(db stateDatabase, quitCh chan struct{}, hashCh chan common.Hash, resultCh chan statedb.SyncResult) {
	for {
		select {
		case <-quitCh:
			return
		case hash := <-hashCh:
			data, err := db.TrieDB().NodeFromOld(hash.ExtendZero())
			if err != nil {
				data, err = db.ContractCode(hash)
			}
			result := statedb.SyncResult{Hash: hash, Data: data}
			if err != nil {
				result = statedb.SyncResult{Hash: hash, Err: err}
			}
			select {
			case resultCh <- result:
			case <-quitCh:
				return
			}
		}
	}
}

// migrationStats tracks and reports on state migration.
type migrationStats struct {
	read, committed, totalRead, totalCommitted, pending int
	progress                                            float64
	initialStartTime                                    time.Time
	startTime                                           mclock.AbsTime
	readElapsed                                         time.Duration
	processElapsed                                      time.Duration
	writeElapsed                                        time.Duration
}

func (st *migrationStats) stateMigrationReport(force bool, pending int, progress float64) {
	var (
		now     = mclock.Now()
		elapsed = time.Duration(now) - time.Duration(st.startTime)
	)

	if force || elapsed >= log.StatsReportLimit {
		st.totalRead += st.read
		st.totalCommitted += st.committed
		st.pending, st.progress = pending, progress

		progressStr := strconv.FormatFloat(st.progress, 'f', 4, 64)
		progressStr = strings.TrimRight(progressStr, "0")
		progressStr = strings.TrimRight(progressStr, ".") + "%"

		logger.Info("State migration progress",
			"progress", progressStr,
			"totalRead", st.totalRead, "totalCommitted", st.totalCommitted, "pending", st.pending,
			"read", st.read, "readElapsed", st.readElapsed, "processElapsed", st.processElapsed,
			"written", st.committed, "writeElapsed", st.writeElapsed,
			"elapsed", common.PrettyDuration(elapsed),
			"totalElapsed", time.Since(st.initialStartTime))

		st.read, st.committed = 0, 0
		st.startTime = now
	}
}

// beginTask makes kind the running task and returns the channel that stops it,
// unless a task already runs.
func (m *Manager) beginTask(kind taskKind) (chan struct{}, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch m.task {
	case noTask:
	case warmUpTask:
		return nil, errors.New("already warming up")
	default:
		return nil, errors.New("migration already started")
	}
	m.task, m.taskStop = kind, make(chan struct{})
	return m.taskStop, nil
}

// stopTask stops the running task if it is of kind, and reports whether it did.
func (m *Manager) stopTask(kind taskKind) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.task != kind {
		return false
	}
	select {
	case <-m.taskStop:
		return false
	default:
		close(m.taskStop)
		return true
	}
}

// endTask ends the running task, so that another can begin.
func (m *Manager) endTask() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.task, m.taskStop = noTask, nil
}

// ResumeMigration continues the migration the node was stopped in, at the
// block headerByNumber returns for its number.
func (m *Manager) ResumeMigration(headerByNumber func(number uint64) *types.Header) {
	number, ok := m.sdb.TrieDB().MigrationStatus()
	if !ok {
		m.db.RemoveLeftovers()
		return
	}
	header := headerByNumber(number)
	if header == nil {
		logger.Error("failed to get migration block number", "blockNumber", number)
		return
	}
	logger.Warn("State migration : Restarted", "blockNumber", number, "root", header.Root.String())

	stop, err := m.beginTask(migrationTask)
	if err != nil {
		logger.Error("Failed to restart state migration", "err", err)
		return
	}
	m.runMigration(header.Root, stop)
}

// PrepareMigration makes the migration start at the next state written to disk.
func (m *Manager) PrepareMigration(head uint64) error {
	if m.sdb.TrieDB().ReadPruningEnabled() {
		return errors.New("state migration not supported with live pruning enabled")
	}

	if m.sdb.TrieDB().InMigration() {
		return errors.New("migration already started")
	}
	if _, err := m.beginTask(preparedMigrationTask); err != nil {
		return err
	}

	logger.Info("State migration is prepared", "expectedMigrationStartingBlockNumber", head+1)
	return nil
}

// migrationPrepared reports whether the migration starts at the next state
// written to disk.
func (m *Manager) migrationPrepared() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.task == preparedMigrationTask
}

// startPreparedMigration starts the prepared migration at the state of number,
// and reports whether it did.
func (m *Manager) startPreparedMigration(number uint64, root common.Hash) bool {
	m.mu.Lock()
	prepared, stop := m.task == preparedMigrationTask, m.taskStop
	if prepared {
		m.task = migrationTask
	}
	m.mu.Unlock()
	if !prepared {
		return false
	}
	logger.Info("State migration is started", "block", number, "root", root)

	if err := m.sdb.TrieDB().StartMigration(number); err != nil {
		logger.Error("Failed to start state migration", "err", err)
		m.endTask()
		return true
	}
	m.runMigration(root, stop)
	return true
}

// runMigration runs the migration of root in the background, until stop is
// closed.
func (m *Manager) runMigration(root common.Hash, stop <-chan struct{}) {
	m.mu.Lock()
	m.mig.err = nil
	m.mu.Unlock()
	m.wg.Go(func() { m.migrateState(root, stop) })
}

// migrateState is the core implementation of state trie migration.
// This migrates a trie from StateTrieDB to StateTrieMigrationDB.
// Reading StateTrieDB happens in parallel and writing StateTrieMigrationDB happens in batch write.
//
// Before this function is called, StateTrieMigrationDB should be set.
// After the migration finish, the original StateTrieDB is removed and StateTrieMigrationDB becomes a new StateTrieDB.
func (m *Manager) migrateState(rootHash common.Hash, stop <-chan struct{}) (returnErr error) {
	defer func() {
		// If migration stops by quit signal, it doesn't finish migration and it will restart again.
		if returnErr != errQuitBySignal {
			// lock to prevent from a conflict of state DB close and state DB write
			m.chainLock.Lock()
			m.sdb.TrieDB().FinishMigration(returnErr == nil)
			m.chainLock.Unlock()
		}
		m.mu.Lock()
		m.mig.err = returnErr
		m.mu.Unlock()
		m.endTask()
	}()

	start := time.Now()

	srcState := m.sdb
	dstState := newDatabase(m.db)

	// NOTE: lruCache is mandatory when state migration and block processing are executed simultaneously
	lruCache, _ := lru.New(int(2 * units.Giga / common.HashLength)) // 2GB for 62,500,000 common.Hash key values
	trieSync := NewStateSync(rootHash, dstState.TrieDB(), nil, lruCache, nil)
	var queue []common.Hash

	quitCh := make(chan struct{})
	defer close(quitCh)

	// Prepare concurrent read goroutines
	threads := runtime.NumCPU()
	hashCh := make(chan common.Hash, threads)
	resultCh := make(chan statedb.SyncResult, threads)

	for range threads {
		go concurrentRead(srcState, quitCh, hashCh, resultCh)
	}

	stateTrieBatch := dstState.TrieDB().NewBatch()
	defer stateTrieBatch.Release()
	stats := migrationStats{initialStartTime: start, startTime: mclock.Now()}

	// Migration main loop
	for trieSync.Pending() > 0 {
		nodes, _, codes := trieSync.Missing(1024)
		queue = append(queue[:0], append(nodes, codes...)...)
		results := make([]statedb.SyncResult, len(queue))

		// Read the trie nodes
		startRead := time.Now()
		go func() {
			for _, hash := range queue {
				select {
				case hashCh <- hash:
				case <-quitCh:
					return
				}
			}
		}()

		for i := 0; i < len(queue); i++ {
			result := <-resultCh
			if result.Err != nil {
				logger.Error("State migration is failed by resultCh",
					"result.hash", result.Hash.String(), "result.Err", result.Err)
				return fmt.Errorf("failed to retrieve node data for %x: %v", result.Hash, result.Err)
			}
			results[i] = result
		}
		stats.read += len(queue)
		stats.readElapsed += time.Since(startRead)

		// Process trie nodes
		startProcess := time.Now()
		for index, result := range results {
			if err := trieSync.Process(result); err != nil {
				logger.Error("State migration is failed by process error", "err", err)
				return fmt.Errorf("failed to process result #%d: %v", index, err)
			}
		}
		stats.processElapsed += time.Since(startProcess)

		// Commit trie nodes
		startWrite := time.Now()
		written, err := migrationCommit(trieSync, stateTrieBatch)
		if err != nil {
			logger.Error("State migration is failed by commit error", "err", err)
			return fmt.Errorf("failed to commit data #%d: %v", written, err)
		}
		stats.committed += written
		stats.writeElapsed += time.Since(startWrite)

		// Report progress
		stats.stateMigrationReport(false, trieSync.Pending(), trieSync.CalcProgressPercentage())

		select {
		case <-m.quit:
			logger.Info("State migration stopped by quit signal; should continue on node restart")
			return errQuitBySignal
		default:
		}

		m.setMigrationProgress(&stats, trieSync.Pending())
		select {
		case <-stop:
			logger.Info("State migration terminated by request")
			return errors.New("stop state migration")
		default:
		}
	}

	// Flush trie nodes which is not written yet.
	if err := stateTrieBatch.Write(); err != nil {
		logger.Error("State migration is failed by commit error", "err", err)
		return fmt.Errorf("DB write error: %v", err)
	}

	stats.stateMigrationReport(true, trieSync.Pending(), trieSync.CalcProgressPercentage())
	m.setMigrationProgress(&stats, trieSync.Pending())

	// Clear memory of trieSync
	trieSync = nil

	elapsed := time.Since(start)
	speed := float64(stats.totalCommitted) / elapsed.Seconds()
	logger.Info("State migration : Copy is done",
		"totalRead", stats.totalRead, "totalCommitted", stats.totalCommitted,
		"totalElapsed", elapsed, "committed per second", speed)

	startCheck := time.Now()
	if err := checkStateConsistencyParallel(srcState, dstState, rootHash, m.quit); err != nil {
		logger.Error("State migration : copied stateDB is invalid", "err", err)
		return err
	}
	checkElapsed := time.Since(startCheck)
	logger.Info("State migration is completed", "copyElapsed", elapsed, "checkElapsed", checkElapsed)
	return nil
}

var (
	errIterator   = errors.New("iterator error")
	errStopByQuit = errors.New("stopByQuit")
)

// checkStateConsistencyParallel checks the consistency of all state/storage trie of given two state databases in parallel.
func checkStateConsistencyParallel(oldDB stateDatabase, newDB stateDatabase, root common.Hash, quitCh chan struct{}) error {
	// Check if the tries can be called
	_, err := oldDB.openTrie(root, nil)
	if err != nil {
		return fmt.Errorf("can not open oldDB trie: %w", err)
	}
	_, err = newDB.openTrie(root, nil)
	if err != nil {
		return fmt.Errorf("can not open newDB trie: %w", err)
	}
	// get children hash
	children, err := oldDB.TrieDB().NodeChildren(root.ExtendZero()) // does not work with Live Pruning
	if err != nil {
		logger.Error("cannot start CheckStateConsistencyParallel", "err", err)
		return fmt.Errorf("cannot get children before consistency check: %w", err)
	}

	logger.Info("CheckStateConsistencyParallel is started", "root", root.String(), "len(children)", len(children))

	iteratorQuitCh := make(chan struct{})
	resultHashCh := make(chan struct{}, 10000)
	resultErrCh := make(chan error)

	// checks the consistency for each child in parallel
	for _, child := range children {
		go concurrentIterator(oldDB, newDB, child, iteratorQuitCh, resultHashCh, resultErrCh)
	}

	var resultErr error
	cnt := 0
	logged := time.Now()
	for finishCnt := 0; finishCnt < len(children); {
		select {
		case <-resultHashCh:
			cnt++
			if time.Since(logged) > log.StatsReportLimit {
				logged = time.Now()
				logger.Info("CheckStateConsistencyParallel progress", "cnt", cnt)
			}
		case err := <-resultErrCh:
			if err != nil {
				logger.Warn("CheckStateConsistencyParallel got an error", "err", err)
				close(iteratorQuitCh)
				return err
			}

			finishCnt++
			logger.Debug("CheckStateConsistencyParallel is being finished", "finishCnt", finishCnt, "err", err)
		case <-quitCh:
			close(iteratorQuitCh)
			return nil
		}
	}
	logger.Info("CheckStateConsistencyParallel is done", "cnt", cnt, "err", resultErr)

	return resultErr
}

// concurrentIterator checks the consistency of all state/storage trie of given two state database
// and pass the result via the channel. The 'root' here can be a subtrie root.
// Does not work with Live Pruning.
func concurrentIterator(oldDB stateDatabase, newDB stateDatabase, root common.ExtHash, quit chan struct{}, resultCh chan struct{}, finishCh chan error) (resultErr error) {
	defer func() {
		finishCh <- resultErr
	}()

	// Create and iterate a state trie rooted in a sub-node
	oldIt, err := newNodeIterator(oldDB, root.Unextend())
	if err != nil {
		return fmt.Errorf("can not open oldDB trie: %w", err)
	}

	newIt, err := newNodeIterator(newDB, root.Unextend())
	if err != nil {
		return fmt.Errorf("can not open newDB trie: %w", err)
	}

	for oldIt.Next() {
		if !newIt.Next() {
			return fmt.Errorf("newDB iterator finished earlier : oldIt.Hash(%v) oldIt.Parent(%v) newIt.Error(%v)",
				oldIt.Hash.String(), oldIt.Parent.String(), newIt.Error)
		}

		if oldIt.Hash != newIt.Hash {
			return fmt.Errorf("mismatched hash oldIt.Hash : oldIt.Hash(%v) newIt.Hash(%v)", oldIt.Hash.String(), newIt.Hash.String())
		}

		if oldIt.Parent != newIt.Parent {
			return fmt.Errorf("mismatched parent hash : oldIt.Parent(%v) newIt.Parent(%v)", oldIt.Parent.String(), newIt.Parent.String())
		}

		if !bytes.Equal(oldIt.Path, newIt.Path) {
			return fmt.Errorf("mismatched path : oldIt.path(%v) newIt.path(%v)",
				statedb.HexPathToString(oldIt.Path), statedb.HexPathToString(newIt.Path))
		}

		if oldIt.Code != nil {
			if newIt.Code != nil {
				if !bytes.Equal(oldIt.Code, newIt.Code) {
					return fmt.Errorf("mismatched code : oldIt.Code(%v) newIt.Code(%v)", string(oldIt.Code), string(newIt.Code))
				}
			} else {
				return fmt.Errorf("mismatched code : oldIt.Code(%v) newIt.Code(nil)", string(oldIt.Code))
			}
		} else {
			if newIt.Code != nil {
				return fmt.Errorf("mismatched code : oldIt.Code(nil) newIt.Code(%v)", string(newIt.Code))
			}
		}

		resultCh <- struct{}{}

		if quit != nil {
			select {
			case <-quit:
				logger.Warn("CheckStateConsistency is stop")
				return errStopByQuit
			default:
			}
		}
	}

	if newIt.Next() {
		return fmt.Errorf("oldDB iterator finished earlier  : newIt.Hash(%v) newIt.Parent(%v) oldIt.Error(%v)",
			newIt.Hash, newIt.Parent, oldIt.Error)
	}

	if oldIt.Error != nil || newIt.Error != nil {
		return fmt.Errorf("%w : oldIt.Error(%v), newIt.Error(%v)", errIterator, oldIt.Error, newIt.Error)
	}

	return nil
}

// setMigrationProgress records stats, with pending trie nodes left, as the
// progress of the running migration.
func (m *Manager) setMigrationProgress(stats *migrationStats, pending int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mig.read, m.mig.committed, m.mig.pending, m.mig.progress = stats.totalRead, stats.totalCommitted, pending, stats.progress
}

// StopMigration stops the running migration.
func (m *Manager) StopMigration() error {
	if !m.sdb.TrieDB().InMigration() {
		return errors.New("not in migration")
	}

	if !m.stopTask(migrationTask) {
		return errors.New("state migration is not running")
	}
	return nil
}

// MigrationStatus returns if it is in migration, the block number of in migration,
// number of committed blocks and number of pending blocks
func (m *Manager) MigrationStatus() (bool, uint64, int, int, int, float64, error) {
	number, inMigration := m.sdb.TrieDB().MigrationStatus()
	m.mu.Lock()
	defer m.mu.Unlock()
	return inMigration, number, m.mig.read, m.mig.committed, m.mig.pending, m.mig.progress, m.mig.err
}

// trieWarmUp runs state.Iterator, generated from the given state or storage trie node hash,
// until it reaches end. If it reaches end, it will send a nil error to errCh to indicate that
// it has been finished.
func (m *Manager) trieWarmUp(next func() bool, stop <-chan struct{}, resultCh chan int, errCh chan error) {
	var (
		reportTicker = time.NewTicker(DefaultWarmUpReportInterval)
		nReads       = 0
	)

	defer func() {
		resultCh <- nReads
		errCh <- nil
		reportTicker.Stop()
	}()

	for next() {
		select {
		case <-stop:
			return
		case <-m.quit:
			return
		case <-reportTicker.C:
			resultCh <- nReads
			nReads = 1
		default:
			nReads++
		}
	}
}

// warmUpTrieCache receives errors from each warm-up goroutine.
// If it receives a nil error, it means a child goroutine is successfully terminated.
// It also periodically checks and logs warm-up progress.
func (m *Manager) warmUpTrieCache(mainTrieDB *statedb.Database, minLoad uint, nChildren int,
	resultCh chan int, errCh chan error,
) {
	defer m.endTask()

	cache := mainTrieDB.TrieNodeCache()
	mainTrieCacheLimit := mainTrieDB.GetTrieNodeLocalCacheByteLimit()
	if minLoad == 0 {
		minLoad = DefaultWarmUpMinLoad
	}

	var (
		resultErr   error
		started     = time.Now()
		logged      = time.Now()
		context     []interface{}
		progress    uint64
		trieReadCnt int
		loaded      bool
	)

	updateContext := func() {
		switch c := cache.(type) {
		case *statedb.FastCache:
			stats := c.UpdateStats().(fastcache.Stats)
			progress = stats.BytesSize * 100 / mainTrieCacheLimit
			context = []interface{}{
				"warmUpCnt", trieReadCnt,
				"cacheLimit", units.Base2Bytes(mainTrieCacheLimit).String(),
				"cachedSize", units.Base2Bytes(stats.BytesSize).String(),
				"progress", progress,
				"elapsed", time.Since(started),
			}
		default:
			context = []interface{}{
				"warmUpCnt", trieReadCnt,
				"cacheLimit", units.Base2Bytes(mainTrieCacheLimit).String(),
			}
		}
	}

	for childCnt := 0; childCnt < nChildren; {
		select {
		case nReadNodes := <-resultCh:
			trieReadCnt += nReadNodes

			if loaded || time.Since(logged) < log.StatsReportLimit {
				continue
			}
			logged = time.Now()
			updateContext()
			if progress > uint64(minLoad) { // more than 90%
				logger.Info("Warm up is completed", context...)
				loaded = true
				m.stopTask(warmUpTask) // the children stop; wait for them to finish
				continue
			}
			logger.Info("Warm up progress", context...)
		case err := <-errCh:
			// if errCh returns nil, it means success.
			if err != nil {
				resultErr = err
				logger.Warn("Warm up got an error", "err", err)
			}

			logger.Debug("Warm up a child trie is finished", "childCnt", childCnt, "err", err)
			childCnt++
		}
	}

	if !loaded {
		updateContext()
		context = append(context, "resultErr", resultErr)
		logger.Info("Warm up is completed", context...)
	}
}

// StartWarmUp retrieves all state/storage tries of the latest state root and caches the tries.
func (m *Manager) StartWarmUp(minLoad uint) error {
	block, db, mainTrieDB, err := m.prepareWarmUp()
	if err != nil {
		return err
	}
	// retrieve children nodes of state trie root node
	children, err := db.TrieDB().NodeChildren(block.Root.ExtendZero())
	if err != nil {
		return err
	}
	// run goroutine for each child node
	resultCh := make(chan int, len(children))
	errCh := make(chan error)
	stop, err := m.beginTask(warmUpTask)
	if err != nil {
		return err
	}
	started := 0
	for idx, child := range children {
		childHash := child.Unextend()
		it, err := newNodeIterator(db, childHash)
		if err != nil {
			logger.Warn("[WarmUp] Failed to get state",
				"rootHash", children, "childIdx", idx, "childHash", childHash.Hex())
			continue
		}
		m.wg.Go(func() { m.trieWarmUp(it.Next, stop, resultCh, errCh) })
		started++
	}
	// run a warm-up checker routine
	m.wg.Go(func() { m.warmUpTrieCache(mainTrieDB, minLoad, started, resultCh, errCh) })
	logger.Info("State trie warm-up is started", "blockNum", block.Number.Uint64(),
		"root", block.Root.String(), "len(children)", len(children))
	return nil
}

// StopWarmUp stops the warming up process.
func (m *Manager) StopWarmUp() error {
	if !m.stopTask(warmUpTask) {
		return errNotInWarmUp
	}
	return nil
}

// StartCollectingTrieStats collects state or storage trie statistics.
func (m *Manager) StartCollectingTrieStats(contractAddr common.Address) error {
	block, err := m.lastCommittedHeader()
	if err != nil {
		return err
	}

	mainTrieDB := m.sdb.TrieDB()
	cache := mainTrieDB.TrieNodeCache()
	if cache == nil {
		return fmt.Errorf("target cache is nil")
	}
	db := m.sdb.isolated()

	startNode := block.Root.ExtendZero()
	// If the contractAddr is given, start collecting stats from the root of storage trie
	if !common.EmptyAddress(contractAddr) {
		var err error
		startNode, err = contractStorageRoot(block.Root, db, contractAddr)
		if err != nil {
			logger.Error("Failed to get the contract storage root",
				"contractAddr", contractAddr.String(), "rootHash", block.Root.String(),
				"err", err)
			return err
		}
	}

	children, err := db.TrieDB().NodeChildren(startNode)
	if err != nil {
		logger.Error("Failed to retrieve the children of start node", "err", err)
		return err
	}

	logger.Info("Started collecting trie statistics",
		"blockNum", block.Number.Uint64(), "root", block.Root.String(), "len(children)", len(children))
	go collectTrieStats(db, startNode)

	return nil
}

// collectChildrenStats wraps CollectChildrenStats, in order to send finish signal to resultCh.
func collectChildrenStats(db stateDatabase, child common.ExtHash, resultCh chan<- statedb.NodeInfo) {
	db.TrieDB().CollectChildrenStats(child, 2, resultCh)
	resultCh <- statedb.NodeInfo{Finished: true}
}

// collectTrieStats is the main function of collecting trie statistics.
// It spawns goroutines for the upper-most children and iterates each sub-trie.
func collectTrieStats(db stateDatabase, startNode common.ExtHash) {
	children, err := db.TrieDB().NodeChildren(startNode)
	if err != nil {
		logger.Error("Failed to retrieve the children of start node", "err", err)
	}

	// collecting statistics by running individual goroutines for each child
	resultCh := make(chan statedb.NodeInfo, 10000)
	for _, child := range children {
		go collectChildrenStats(db, child, resultCh)
	}

	numGoRoutines := len(children)
	ticker := time.NewTicker(1 * time.Minute)

	numNodes, numLeafNodes, maxDepth := 0, 0, 0
	depthCounter := make(map[int]int)
	begin := time.Now()
	for {
		select {
		case result := <-resultCh:
			if result.Finished {
				numGoRoutines--
				if numGoRoutines == 0 {
					logger.Info("Finished collecting trie statistics", "elapsed", time.Since(begin),
						"numNodes", numNodes, "numLeafNodes", numLeafNodes, "maxDepth", maxDepth)
					printDepthStats(depthCounter)
					return
				}
				continue
			}
			numNodes++
			// if a leaf node, collect the depth data
			if result.Depth != 0 {
				numLeafNodes++
				depthCounter[result.Depth]++
				if result.Depth > maxDepth {
					maxDepth = result.Depth
				}
			}
		case <-ticker.C:
			// leave a periodic log
			logger.Info("Collecting trie statistics is in progress...", "elapsed", time.Since(begin),
				"numGoRoutines", numGoRoutines, "numNodes", numNodes, "numLeafNodes", numLeafNodes, "maxDepth", maxDepth)
			printDepthStats(depthCounter)
		}
	}
}

// printDepthStats leaves logs containing the depth and the number of nodes in the depth.
func printDepthStats(depthCounter map[int]int) {
	// max depth 20 is set by heuristically
	for depth := 2; depth < 20; depth++ {
		if depthCounter[depth] == 0 {
			continue
		}
		logger.Info("number of leaf nodes in a depth",
			"depth", depth, "numNodes", depthCounter[depth])
	}
}

func contractStorageRoot(root common.Hash, db stateDatabase, contractAddr common.Address) (common.ExtHash, error) {
	stateDB, err := openState(root, db, nil, nil)
	if err != nil {
		return common.ExtHash{}, fmt.Errorf("failed to get StateDB - %w", err)
	}
	return stateDB.GetContractStorageRoot(contractAddr)
}

// lastCommittedHeader returns the header of the last block whose state was
// written to disk.
func (m *Manager) lastCommittedHeader() (*types.Header, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastCommitted == nil {
		return nil, errors.New("no state written to disk yet")
	}
	return m.lastCommitted, nil
}

// prepareWarmUp creates and returns resources needed for state warm-up.
func (m *Manager) prepareWarmUp() (*types.Header, stateDatabase, *statedb.Database, error) {
	block, err := m.lastCommittedHeader()
	if err != nil {
		return nil, nil, nil, err
	}

	mainTrieDB := m.sdb.TrieDB()
	cache := mainTrieDB.TrieNodeCache()
	if cache == nil {
		return nil, nil, nil, fmt.Errorf("target cache is nil")
	}
	db := m.sdb.isolated()
	return block, db, mainTrieDB, nil
}

func prepareContractWarmUp(root common.Hash, db stateDatabase, contractAddr common.Address) (common.ExtHash, statedb.StateTrie, error) {
	stateDB, err := openState(root, db, nil, nil)
	if err != nil {
		return common.ExtHash{}, nil, fmt.Errorf("failed to get StateDB, err: %w", err)
	}
	storageTrieRoot, err := stateDB.GetContractStorageRoot(contractAddr)
	if err != nil {
		return common.ExtHash{}, nil, err
	}
	storageTrie, err := db.openStorageTrie(contractAddr, storageTrieRoot, nil)
	if err != nil {
		return common.ExtHash{}, nil, err
	}
	return storageTrieRoot, storageTrie, nil
}

// StartContractWarmUp retrieves a storage trie of the latest state root and caches the trie
// corresponding to the given contract address.
func (m *Manager) StartContractWarmUp(contractAddr common.Address, minLoad uint) error {
	block, db, mainTrieDB, err := m.prepareWarmUp()
	if err != nil {
		return err
	}
	// prepare contract storage trie specific resources - storageTrieRoot and storageTrie
	storageTrieRoot, storageTrie, err := prepareContractWarmUp(block.Root, db, contractAddr)
	if err != nil {
		return fmt.Errorf("failed to prepare contract warm-up, err: %w", err)
	}
	// retrieve children nodes of contract storage trie root node
	children, err := db.TrieDB().NodeChildren(storageTrieRoot)
	if err != nil {
		return err
	}
	// run goroutine for each child node
	resultCh := make(chan int, len(children))
	errCh := make(chan error)
	stop, err := m.beginTask(warmUpTask)
	if err != nil {
		return err
	}
	for _, child := range children {
		it := statedb.NewIterator(storageTrie.NodeIterator(child[:]))
		m.wg.Go(func() { m.trieWarmUp(it.Next, stop, resultCh, errCh) })
	}
	// run a warm-up checker routine
	m.wg.Go(func() { m.warmUpTrieCache(mainTrieDB, minLoad, len(children), resultCh, errCh) })
	logger.Info("Contract storage trie warm-up is started",
		"blockNum", block.Number.Uint64(), "root", block.Root.String(), "contractAddr", contractAddr.String(),
		"contractStorageRoot", storageTrieRoot.String(), "len(children)", len(children))
	return nil
}
