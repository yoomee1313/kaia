// Modifications Copyright 2024 The Kaia Authors
// Copyright 2020 The klaytn Authors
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

package state

import (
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
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/mclock"
	"github.com/kaiachain/kaia/log"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/statedb"
)

const (
	DefaultWarmUpMinLoad        = 90
	DefaultWarmUpReportInterval = time.Second * 10
)

var (
	errQuitBySignal = errors.New("quit by signal")
	errNotInWarmUp  = errors.New("not in warm up")

	stopWarmUpErr           = errors.New("warm-up terminate by StopWarmUp")
	blockChainStopWarmUpErr = errors.New("warm-up terminate as blockchain stopped")
)

// migration is the state of the state trie migration and the warm-up. The
// migration copies the trie of a block to a new state trie table that then
// replaces the old one.
type migration struct {
	db             database.DBManager                // the database whose state trie table is migrated
	sdb            *Database                         // the state database read during the migration
	chainLock      sync.Locker                       // held while the migration finishes, so that no block is written meanwhile
	headerByNumber func(number uint64) *types.Header // the header of a canonical block
	quit           chan struct{}                     // closed when the Manager stops
	wg             *sync.WaitGroup                   // waits for the running migration when the Manager stops

	prepared bool   // the migration starts at the next state written to disk
	hook     func() // called as the migration starts, for tests

	mu     sync.Mutex
	stopCh chan struct{} // closed to stop the running migration, nil if none runs

	readCnt, committedCnt, pendingCnt int
	progress                          float64
	err                               error

	quitWarmUp chan struct{}
}

// SetMigrationHook sets a function called as a migration starts, for tests.
func (m *Manager) SetMigrationHook(f func()) { m.mig.hook = f }

func migrationCommit(s *statedb.TrieSync, batch database.Batch) (int, error) {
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

func concurrentRead(db *Database, quitCh chan struct{}, hashCh chan common.Hash, resultCh chan statedb.SyncResult) {
	for {
		select {
		case <-quitCh:
			return
		case hash := <-hashCh:
			data, err := db.TrieDB().NodeFromOld(hash.ExtendZero())
			if err != nil {
				data, err = db.ContractCode(hash)
			}
			if err != nil {
				resultCh <- statedb.SyncResult{Hash: hash, Err: err}
				continue
			}
			resultCh <- statedb.SyncResult{Hash: hash, Data: data}
		}
	}
}

// migrateState is the core implementation of state trie migration.
// This migrates a trie from StateTrieDB to StateTrieMigrationDB.
// Reading StateTrieDB happens in parallel and writing StateTrieMigrationDB happens in batch write.
//
// Before this function is called, StateTrieMigrationDB should be set.
// After the migration finish, the original StateTrieDB is removed and StateTrieMigrationDB becomes a new StateTrieDB.
func (m *migration) migrate(rootHash common.Hash, stop chan struct{}) (returnErr error) {
	m.readCnt, m.committedCnt, m.pendingCnt, m.progress = 0, 0, 0, 0
	m.err = nil
	defer func() {
		m.err = returnErr
		// If migration stops by quit signal, it doesn't finish migration and it will restart again.
		if returnErr != errQuitBySignal {
			// lock to prevent from a conflict of state DB close and state DB write
			m.chainLock.Lock()
			m.sdb.TrieDB().FinishStateMigration(returnErr == nil)
			m.chainLock.Unlock()
		}
	}()

	start := time.Now()

	srcState := m.sdb
	dstState := NewDatabase(m.db)

	// NOTE: lruCache is mandatory when state migration and block processing are executed simultaneously
	lruCache, _ := lru.New(int(2 * units.Giga / common.HashLength)) // 2GB for 62,500,000 common.Hash key values
	trieSync := NewStateSync(rootHash, dstState.TrieDB().DiskDB(), nil, lruCache, nil)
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

	if m.hook != nil {
		m.hook()
	}

	// Migration main loop
	for trieSync.Pending() > 0 {
		nodes, _, codes := trieSync.Missing(1024)
		queue = append(queue[:0], append(nodes, codes...)...)
		results := make([]statedb.SyncResult, len(queue))

		// Read the trie nodes
		startRead := time.Now()
		go func() {
			for _, hash := range queue {
				hashCh <- hash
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
		case <-stop:
			logger.Info("State migration terminated by request")
			return errors.New("stop state migration")
		case <-m.quit:
			logger.Info("State migration stopped by quit signal; should continue on node restart")
			return errQuitBySignal
		default:
		}

		m.readCnt, m.committedCnt, m.pendingCnt, m.progress = stats.totalRead, stats.totalCommitted, trieSync.Pending(), stats.progress
	}

	// Flush trie nodes which is not written yet.
	if err := stateTrieBatch.Write(); err != nil {
		logger.Error("State migration is failed by commit error", "err", err)
		return fmt.Errorf("DB write error: %v", err)
	}

	stats.stateMigrationReport(true, trieSync.Pending(), trieSync.CalcProgressPercentage())
	m.readCnt, m.committedCnt, m.pendingCnt, m.progress = stats.totalRead, stats.totalCommitted, trieSync.Pending(), stats.progress

	// Clear memory of trieSync
	trieSync = nil

	elapsed := time.Since(start)
	speed := float64(stats.totalCommitted) / elapsed.Seconds()
	logger.Info("State migration : Copy is done",
		"totalRead", stats.totalRead, "totalCommitted", stats.totalCommitted,
		"totalElapsed", elapsed, "committed per second", speed)

	startCheck := time.Now()
	if err := CheckStateConsistencyParallel(srcState, dstState, rootHash, m.quit); err != nil {
		logger.Error("State migration : copied stateDB is invalid", "err", err)
		return err
	}
	checkElapsed := time.Since(startCheck)
	logger.Info("State migration is completed", "copyElapsed", elapsed, "checkElapsed", checkElapsed)
	return nil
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

// resume continues the migration the node was stopped in.
func (m *migration) resume() {
	if trieDB := m.sdb.TrieDB(); trieDB.InMigration() {
		number := trieDB.MigrationBlockNumber()
		header := m.headerByNumber(number)
		if header == nil {
			logger.Error("failed to get migration block number", "blockNumber", number)
			return
		}

		root := header.Root
		logger.Warn("State migration : Restarted", "blockNumber", number, "root", root.String())

		m.run(root)
	}
}

// prepare makes the migration start at the next state written to disk.
func (m *migration) prepare(head uint64) error {
	if m.sdb.TrieDB().ReadPruningEnabled() {
		return errors.New("state migration not supported with live pruning enabled")
	}

	if m.sdb.TrieDB().InMigration() || m.prepared {
		return errors.New("migration already started")
	}

	m.prepared = true
	logger.Info("State migration is prepared", "expectedMigrationStartingBlockNumber", head+1)
	return nil
}

// startPrepared starts the prepared migration at the state of number, and
// reports whether it did.
func (m *migration) startPrepared(number uint64, root common.Hash) bool {
	if m.prepared {
		logger.Info("State migration is started", "block", number, "root", root)

		if err := m.start(number, root); err != nil {
			logger.Error("Failed to start state migration", "err", err)
		}

		m.prepared = false

		return true
	}

	return false
}

// start configures DB and starts migration.
func (m *migration) start(number uint64, root common.Hash) error {
	if m.sdb.TrieDB().InMigration() {
		return errors.New("migration already started")
	}

	if err := m.sdb.TrieDB().CreateMigrationDBAndSetStatus(number); err != nil {
		return err
	}

	m.run(root)

	return nil
}

// run runs the migration of root in the background, until it finishes or stop
// stops it.
func (m *migration) run(root common.Hash) {
	stopCh := make(chan struct{})
	m.mu.Lock()
	m.stopCh = stopCh
	m.mu.Unlock()

	m.wg.Go(func() {
		m.migrate(root, stopCh)

		m.mu.Lock()
		if m.stopCh == stopCh {
			m.stopCh = nil
		}
		m.mu.Unlock()
	})
}

// stop stops the running migration.
func (m *migration) stop() error {
	if !m.sdb.TrieDB().InMigration() {
		return errors.New("not in migration")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopCh == nil {
		return errors.New("state migration is not running")
	}
	close(m.stopCh)
	m.stopCh = nil

	return nil
}

// status returns if it is in migration, the block number of in migration,
// number of committed blocks and number of pending blocks
func (m *migration) status() (bool, uint64, int, int, int, float64, error) {
	trieDB := m.sdb.TrieDB()
	return trieDB.InMigration(), trieDB.MigrationBlockNumber(), m.readCnt, m.committedCnt, m.pendingCnt, m.progress, m.err
}

// ResumeMigration continues the migration the node was stopped in.
func (m *Manager) ResumeMigration() { m.mig.resume() }

// PrepareMigration makes the migration start at the next state written to disk.
func (m *Manager) PrepareMigration(head uint64) error { return m.mig.prepare(head) }

// StartMigration configures DB and starts migration.
func (m *Manager) StartMigration(number uint64, root common.Hash) error {
	return m.mig.start(number, root)
}

// StopMigration stops the running migration.
func (m *Manager) StopMigration() error { return m.mig.stop() }

// MigrationStatus returns if it is in migration, the block number of in migration,
// number of committed blocks and number of pending blocks
func (m *Manager) MigrationStatus() (bool, uint64, int, int, int, float64, error) {
	return m.mig.status()
}

// trieWarmUp runs state.Iterator, generated from the given state or storage trie node hash,
// until it reaches end. If it reaches end, it will send a nil error to errCh to indicate that
// it has been finished.
func (m *Manager) trieWarmUp(next func() bool, resultCh chan int, errCh chan error) {
	var (
		resultErr    error
		reportTicker = time.NewTicker(DefaultWarmUpReportInterval)
		nReads       = 0
	)

	defer func() {
		resultCh <- nReads
		errCh <- resultErr
		reportTicker.Stop()
	}()

	for next() {
		select {
		case <-m.mig.quitWarmUp:
			return
		case <-m.quit:
			resultErr = blockChainStopWarmUpErr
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
	defer func() { m.mig.quitWarmUp = nil }()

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

			if time.Since(logged) < log.StatsReportLimit {
				continue
			}
			logged = time.Now()
			updateContext()
			if progress > uint64(minLoad) { // more than 90%
				close(m.mig.quitWarmUp)
				logger.Info("Warm up is completed", context...)
				return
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

	updateContext()
	context = append(context, "resultErr", resultErr)
	logger.Info("Warm up is completed", context...)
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
	m.mig.quitWarmUp = make(chan struct{})
	for idx, child := range children {
		childHash := child.Unextend()
		stateDB, err := New(childHash, db, nil, nil)
		if err != nil {
			logger.Warn("[WarmUp] Failed to get state",
				"rootHash", children, "childIdx", idx, "childHash", childHash.Hex())
			continue
		}
		it := NewNodeIterator(stateDB)
		go m.trieWarmUp(it.Next, resultCh, errCh)
	}
	// run a warm-up checker routine
	go m.warmUpTrieCache(mainTrieDB, minLoad, len(children), resultCh, errCh)
	logger.Info("State trie warm-up is started", "blockNum", block.Number.Uint64(),
		"root", block.Root.String(), "len(children)", len(children))
	return nil
}

// StopWarmUp stops the warming up process.
func (m *Manager) StopWarmUp() error {
	if m.mig.quitWarmUp == nil {
		return errNotInWarmUp
	}

	close(m.mig.quitWarmUp)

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
func collectChildrenStats(db *Database, child common.ExtHash, resultCh chan<- statedb.NodeInfo) {
	db.TrieDB().CollectChildrenStats(child, 2, resultCh)
	resultCh <- statedb.NodeInfo{Finished: true}
}

// collectTrieStats is the main function of collecting trie statistics.
// It spawns goroutines for the upper-most children and iterates each sub-trie.
func collectTrieStats(db *Database, startNode common.ExtHash) {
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

// ContractStorageRoot returns the storage root of a contract in the state of root.
func (m *Manager) ContractStorageRoot(root common.Hash, contractAddr common.Address) (common.ExtHash, error) {
	return contractStorageRoot(root, m.sdb, contractAddr)
}

func contractStorageRoot(root common.Hash, db *Database, contractAddr common.Address) (common.ExtHash, error) {
	stateDB, err := New(root, db, nil, nil)
	if err != nil {
		return common.ExtHash{}, fmt.Errorf("failed to get StateDB - %w", err)
	}
	return stateDB.GetContractStorageRoot(contractAddr)
}

// lastCommittedHeader returns the header of the last block whose state was
// written to disk.
func (m *Manager) lastCommittedHeader() (*types.Header, error) {
	header := m.headerByNumber(m.lastCommitted)
	if header == nil {
		return nil, fmt.Errorf("block #%d not found", m.lastCommitted)
	}
	return header, nil
}

// prepareWarmUp creates and returns resources needed for state warm-up.
func (m *Manager) prepareWarmUp() (*types.Header, *Database, *statedb.Database, error) {
	// There is a chance of concurrent access to quitWarmUp, though not likely to happen.
	if m.mig.quitWarmUp != nil {
		return nil, nil, nil, fmt.Errorf("already warming up")
	}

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

func prepareContractWarmUp(root common.Hash, db *Database, contractAddr common.Address) (common.ExtHash, Trie, error) {
	stateDB, err := New(root, db, nil, nil)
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
	m.mig.quitWarmUp = make(chan struct{})
	for _, child := range children {
		it := statedb.NewIterator(storageTrie.NodeIterator(child[:]))
		go m.trieWarmUp(it.Next, resultCh, errCh)
	}
	// run a warm-up checker routine
	go m.warmUpTrieCache(mainTrieDB, minLoad, len(children), resultCh, errCh)
	logger.Info("Contract storage trie warm-up is started",
		"blockNum", block.Number.Uint64(), "root", block.Root.String(), "contractAddr", contractAddr.String(),
		"contractStorageRoot", storageTrieRoot.String(), "len(children)", len(children))
	return nil
}
