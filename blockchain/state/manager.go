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
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/prque"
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
	db    database.DBManager
	cfg   ManagerConfig
	sdb   *Database
	snaps *snapshot.Tree

	triegc  *prque.Prque // the roots in memory, by block number
	chGC    chan gcRoot
	chPrune chan uint64

	lastCommitted  uint64                            // the last block whose state was written to disk
	headerByNumber func(number uint64) *types.Header // the header of a canonical block, set by Start

	mig migration

	quit chan struct{}
	wg   sync.WaitGroup
}

type gcRoot struct {
	root   common.Hash
	number uint64
}

func NewManager(db database.DBManager, cfg ManagerConfig) *Manager {
	if cfg.TrieNodeCacheConfig == nil {
		cfg.TrieNodeCacheConfig = statedb.GetEmptyTrieNodeCacheConfig()
	}
	sdb := NewDatabaseWithNewCache
	if cfg.TrieNodeCache != nil {
		sdb = func(db database.DBManager, _ *statedb.TrieNodeCacheConfig) *Database {
			return NewDatabaseWithExistingCache(db, cfg.TrieNodeCache)
		}
	}
	m := &Manager{
		db:      db,
		cfg:     cfg,
		sdb:     sdb(db, cfg.TrieNodeCacheConfig),
		triegc:  prque.New(),
		chGC:    make(chan gcRoot, 2048), // downloader.maxResultsProcess
		chPrune: make(chan uint64, 2048), // downloader.maxResultsProcess
		quit:    make(chan struct{}),
	}
	m.mig.db, m.mig.sdb, m.mig.quit, m.mig.wg = m.db, m.sdb, m.quit, &m.wg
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

// TrieNode retrieves the trie node of hash from memory or disk. It cannot
// retrieve the nodes keyed with an ExtHash.
func (m *Manager) TrieNode(hash common.Hash) ([]byte, error) {
	return m.sdb.TrieDB().Node(hash.ExtendZero())
}

// ContractCode retrieves the contract code of hash from the cache or disk.
func (m *Manager) ContractCode(hash common.Hash) ([]byte, error) { return m.sdb.ContractCode(hash) }

// ContractCodeWithPrefix retrieves the contract code of hash from the cache, or
// from disk with the current code scheme only.
func (m *Manager) ContractCodeWithPrefix(hash common.Hash) ([]byte, error) {
	return m.sdb.ContractCodeWithPrefix(hash)
}

// Preimage retrieves the preimage of a hash from the disk.
func (m *Manager) Preimage(hash common.Hash) []byte { return m.sdb.Preimage(hash) }

// OpenRawTrie opens the Merkle account trie of root, keyed by the hashed keys,
// even if the flat trie is used.
func (m *Manager) OpenRawTrie(root common.Hash) (*statedb.Trie, error) {
	return m.sdb.OpenRawTrie(root)
}

// OpenRawStorageTrie opens the Merkle storage trie of root, keyed by the hashed
// keys, even if the flat trie is used.
func (m *Manager) OpenRawStorageTrie(root common.ExtHash) (*statedb.Trie, error) {
	return m.sdb.OpenRawStorageTrie(root)
}

// OpenSecureTrie opens the Merkle account trie of root, which hashes the keys,
// even if the flat trie is used.
func (m *Manager) OpenSecureTrie(root common.Hash) (*statedb.SecureTrie, error) {
	return m.sdb.OpenSecureTrie(root)
}

// OpenSecureStorageTrie opens the Merkle storage trie of root, which hashes the
// keys, even if the flat trie is used.
func (m *Manager) OpenSecureStorageTrie(root common.ExtHash) (*statedb.SecureTrie, error) {
	return m.sdb.OpenSecureStorageTrie(root)
}

func (m *Manager) Snapshots() *snapshot.Tree { return m.snaps }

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
	if layer := snapshot.NewDB(m.db).ReadRecoveryNumber(); layer != nil && *layer > head.Number.Uint64() {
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
func (m *Manager) Start(headerByNumber func(number uint64) *types.Header, chainLock sync.Locker) {
	m.headerByNumber = headerByNumber
	m.mig.headerByNumber, m.mig.chainLock = headerByNumber, chainLock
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
	sdb.LockGCCachedNode()
	defer sdb.UnlockGCCachedNode()

	number := header.Number.Uint64()
	root, err := sdb.Commit(true)
	if err != nil {
		return err
	}
	trieDB := m.sdb.TrieDB()
	trieDB.UpdateMetricNodes()

	if m.cfg.ArchiveMode {
		if err := trieDB.Commit(root, false, number); err != nil {
			return err
		}
		m.mig.startPrepared(number, root)
		m.lastCommitted = number

		if m.LivePruning() {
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

		if m.mig.startPrepared(number, root) {
			// flush referenced trie nodes out to new stateTrieDB
			if err := trieDB.Cap(0); err != nil {
				logger.Error("Error from trieDB.Cap by state migration", "err", err)
			}
		}
		m.lastCommitted = number

		if m.LivePruning() {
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
	return m.mig.prepared || number%uint64(m.cfg.BlockInterval) == 0
}

func (m *Manager) SetLastCommitted(number uint64) { m.lastCommitted = number }

// WritePreimages writes the preimages collected by sdb, the state of header,
// to disk.
func (m *Manager) WritePreimages(header *types.Header, sdb *StateDB) {
	m.sdb.TrieDB().WritePreimages(header.Number.Uint64(), sdb.Preimages())
}

// LivePruning reports whether the nodes a state made obsolete are deleted.
// SetUpPruning writes the live pruning flag to the database if the config
// enables the live pruning and the chain at head has not advanced yet. The live
// pruning runs according to the flag in the database, regardless of the config,
// unless the retention is zero.
func (m *Manager) SetUpPruning(head uint64) error {
	if m.cfg.LivePruning && !m.sdb.TrieDB().ReadPruningEnabled() {
		if head > 0 {
			return errors.New("cannot enable live pruning after chain has advanced")
		}
		logger.Info("Writing live pruning flag to database")
		m.sdb.TrieDB().WritePruningEnabled()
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

func (m *Manager) LivePruning() bool {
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

// StateAt returns the state of header. With live pruning, the trie marks the
// nodes a change makes obsolete, which are written only if the state is
// committed.
func (m *Manager) StateAt(header *types.Header) (*StateDB, error) {
	var opts *statedb.TrieOpts
	if m.LivePruning() {
		opts = &statedb.TrieOpts{PruningBlockNumber: header.Number.Uint64()}
	}
	return New(header.Root, m.sdb, m.snaps, opts)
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

// IsolatedStateAt opens the state of root on a new state database that shares
// only the trie node cache, so that what is written to the state stays out of
// the live state database.
func (m *Manager) IsolatedStateAt(root common.Hash) (*StateDB, error) {
	return New(root, m.sdb.isolated(), nil, nil)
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
	next, err := New(root, sdb.db, nil, nil)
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

// PrefetchStateAt returns a throwaway state of header whose reads warm the
// trie node cache.
func (m *Manager) PrefetchStateAt(header *types.Header) (*StateDB, error) {
	var snaps *snapshot.Tree
	if m.cfg.TrieNodeCacheConfig.UseSnapshotForPrefetch {
		snaps = m.snaps
	}
	return New(header.Root, m.sdb, snaps, &statedb.TrieOpts{Prefetching: true})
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
	return snapshot.NewDB(m.db).ReadRoot()
}

// SetSnapshotRecovery records that the chain was rewound below the snapshot
// disk layer of block number, so the snapshot recovers instead of being
// rebuilt.
func (m *Manager) SetSnapshotRecovery(number uint64) {
	if number != 0 {
		snapshot.NewDB(m.db).WriteRecoveryNumber(number)
	}
}
