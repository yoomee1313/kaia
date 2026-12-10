// Copyright 2025 The Kaia Authors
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

package statedb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alecthomas/units"
	lru "github.com/hashicorp/golang-lru"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/mclock"
	"github.com/kaiachain/kaia/log"
	"github.com/kaiachain/kaia/storage/database"
)

// migration is the state trie migration of one database and the job walking
// its state trie, shared by their users. Only one of them runs at a time.
type migration struct {
	mu       sync.RWMutex
	writes   sync.RWMutex // held to write the state tables, and to start or end the migration
	on       bool
	blockNum uint64          // the block whose state is migrated
	stop     chan struct{}   // closed to stop the running migration; nil if none runs
	last     MigrationStatus // how far the last migration has gone
	job      string          // the running job, "" if none
	jobStop  chan struct{}   // closed to stop the running job

	status *database.Table // has blockNum, zero if not on
	dirs   database.Dirs   // the directories of the state tables; nil if they cannot be changed
}

type migrationKey struct{}

// migrationOf returns the migration of db, read from database.StateTrieMigration
// on the first call.
func migrationOf(db database.DBManager) *migration {
	return db.Attach(migrationKey{}, func() any {
		m := &migration{status: db.Table(database.StateTrieMigration)}
		m.dirs, _ = db.(database.Dirs)
		if b, err := m.status.Get(nil); err == nil && len(b) == 8 {
			m.blockNum = binary.BigEndian.Uint64(b)
			m.on = m.blockNum > 0
		}
		return m
	}).(*migration)
}

func (m *migration) setStatus(blockNum uint64) {
	if err := m.status.Put(nil, common.Int64ToByteBigEndian(blockNum)); err != nil {
		logger.Crit("Failed to set state trie migration status", "err", err)
	}
	m.on, m.blockNum = blockNum > 0, blockNum
}

// MigrationStatus is the status of the running state trie migration, or of the
// last one if none runs.
type MigrationStatus struct {
	InProgress  bool
	BlockNumber uint64 // the block whose state is migrated, zero if not InProgress

	Read, Committed, Pending int
	Progress                 float64
	Err                      error // why the last migration ended, nil if it succeeded or runs
}

// MigrationStatus returns the status of the state trie migration. A migration
// the node was stopped in is in progress until ResumeMigration completes it.
func (db *Database) MigrationStatus() MigrationStatus {
	m := db.migration
	m.mu.RLock()
	defer m.mu.RUnlock()
	status := m.last
	status.InProgress, status.BlockNumber = m.on, m.blockNum
	return status
}

// markMigration marks the state trie migration of the state at blockNum in
// progress.
func (db *Database) markMigration(blockNum uint64) error {
	m := db.migration
	m.writes.Lock()
	defer m.writes.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.on {
		return errors.New("already in migration")
	}
	if m.job != "" {
		return errors.New("already " + m.job)
	}
	// Start from empty migrating tables; this fails for a single database.
	if m.dirs == nil {
		return errNoDirs
	}
	if err := m.dirs.DropDir(database.StateTrieMigrationDB); err != nil {
		return err
	}
	m.setStatus(blockNum)
	return nil
}

// holdWrites keeps the state trie migration from starting or ending until the
// returned function is called, so that a batch written to the state tables
// goes to the tables it was made for.
func (db *Database) holdWrites() (release func()) {
	m := db.migration
	m.writes.RLock()
	return m.writes.RUnlock
}

// finishMigration ends the state trie migration. If succeed, the migrating
// tables replace the state tables; otherwise they are dropped.
func (db *Database) finishMigration(succeed bool) {
	m := db.migration
	m.writes.Lock()
	defer m.writes.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()

	err := errNoDirs
	switch {
	case m.dirs == nil:
	case succeed:
		err = m.dirs.ReplaceDir(database.StateTrieDB, database.StateTrieMigrationDB)
	default:
		err = m.dirs.DropDir(database.StateTrieMigrationDB)
	}
	if err != nil {
		logger.Error("Failed to finish the state trie migration", "succeed", succeed, "err", err)
	}
	m.setStatus(0)
}

// StartMigration writes the state of root, of block number, to disk and starts
// migrating it in the background. The database must be started.
func (db *Database) StartMigration(number uint64, root common.Hash) error {
	if db.quit == nil {
		return errors.New("statedb: StartMigration before Start")
	}
	if db.readPruningEnabled() {
		return errors.New("state migration not supported with live pruning enabled")
	}
	if db.MigrationStatus().InProgress {
		return errors.New("migration already started")
	}
	stop, err := db.beginMigration()
	if err != nil {
		return err
	}
	if err := db.startMigration(number, root, stop); err != nil {
		db.endMigration(err)
		return err
	}
	return nil
}

// startMigration starts the migration of the state of root, of block number.
// It holds commitMu, so that every state committed after it is written to both
// tables.
func (db *Database) startMigration(number uint64, root common.Hash, stop <-chan struct{}) error {
	db.commitMu.Lock()
	defer db.commitMu.Unlock()

	if err := db.writeState(root, number); err != nil {
		return err
	}
	if err := db.markMigration(number); err != nil {
		return err
	}
	logger.Info("State migration is started", "block", number, "root", root)
	db.wg.Go(func() { db.migrate(root, stop) })

	// flush referenced trie nodes out to new stateTrieDB
	if err := db.cap(0); err != nil {
		logger.Error("Error from trieDB.Cap by state migration", "err", err)
	}
	return nil
}

// ResumeMigration continues the migration the node was stopped in. The root is of
// the state at the BlockNumber of MigrationStatus. The database must be started.
func (db *Database) ResumeMigration(root common.Hash) error {
	if db.quit == nil {
		return errors.New("statedb: ResumeMigration before Start")
	}
	status := db.MigrationStatus()
	if !status.InProgress {
		return errNotInMigration
	}
	stop, err := db.beginMigration()
	if err != nil {
		return err
	}
	logger.Warn("State migration : Restarted", "blockNumber", status.BlockNumber, "root", root.String())
	db.wg.Go(func() { db.migrate(root, stop) })
	return nil
}

// StopMigration stops the running migration.
func (db *Database) StopMigration() error {
	m := db.migration
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.on {
		return errNotInMigration
	}
	if m.stop == nil {
		return errors.New("state migration is not running")
	}
	select {
	case <-m.stop:
		return errors.New("state migration is not running")
	default:
		close(m.stop)
		return nil
	}
}

// beginMigration returns the channel that stops the migration about to run,
// unless one runs already.
func (db *Database) beginMigration() (chan struct{}, error) {
	m := db.migration
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stop != nil {
		return nil, errors.New("migration already started")
	}
	m.stop = make(chan struct{})
	m.last.Err = nil
	return m.stop, nil
}

// endMigration ends the running migration with err, so that another can begin.
func (db *Database) endMigration(err error) {
	m := db.migration
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stop = nil
	m.last.Err = err
}

// setMigrationProgress records p as the progress of the running migration.
func (db *Database) setMigrationProgress(p MigrationStatus) {
	m := db.migration
	m.mu.Lock()
	defer m.mu.Unlock()
	p.Err = m.last.Err
	m.last = p
}

var (
	errNotInMigration = errors.New("not in migration")
	errQuitBySignal   = errors.New("quit by signal")
	errStopMigration  = errors.New("stop state migration")
	errNoDirs         = errors.New("statedb: the database cannot change its directories")
)

// migrate is the core implementation of state trie migration.
// This migrates a trie from StateTrieDB to StateTrieMigrationDB.
// Reading StateTrieDB happens in parallel and writing StateTrieMigrationDB happens in batch write.
//
// Before this function is called, StateTrieMigrationDB should be set.
// After the migration finish, the original StateTrieDB is removed and StateTrieMigrationDB becomes a new StateTrieDB.
//
// Closing stop, or stopping the database, ends the migration early.
func (db *Database) migrate(rootHash common.Hash, stop <-chan struct{}) (returnErr error) {
	quit := db.quit
	defer func() {
		// If migration stops by quit signal, it doesn't finish migration and it will restart again.
		if returnErr != errQuitBySignal {
			db.finishMigration(returnErr == nil)
		}
		db.endMigration(returnErr)
	}()

	// interrupted returns why the migration has to end early, or nil.
	interrupted := func() error {
		select {
		case <-quit:
			logger.Info("State migration stopped by quit signal; should continue on node restart")
			return errQuitBySignal
		default:
		}
		select {
		case <-stop:
			logger.Info("State migration terminated by request")
			return errStopMigration
		default:
			return nil
		}
	}

	start := time.Now()

	srcState := db
	dstState := db.Isolated()
	dstState.trieNodeCache = nil // read the copy back from disk

	// NOTE: lruCache is mandatory when state migration and block processing are executed simultaneously
	lruCache, _ := lru.New(int(2 * units.Giga / common.HashLength)) // 2GB for 62,500,000 common.Hash key values
	trieSync := NewStateSync(rootHash, dstState, nil, lruCache)
	var queue []common.Hash

	quitCh := make(chan struct{})
	defer close(quitCh)

	// Prepare concurrent read goroutines
	threads := runtime.NumCPU()
	hashCh := make(chan common.Hash, threads)
	resultCh := make(chan SyncResult, threads)

	for range threads {
		go concurrentRead(srcState, quitCh, hashCh, resultCh)
	}

	stateTrieBatch := dstState.NewBatch()
	defer stateTrieBatch.Release()
	stats := migrationStats{initialStartTime: start, startTime: mclock.Now()}

	// Migration main loop
	for trieSync.Pending() > 0 {
		nodes, _, codes := trieSync.Missing(1024)
		queue = append(queue[:0], append(nodes, codes...)...)
		results := make([]SyncResult, len(queue))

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

		db.setMigrationProgress(stats.total)
		if err := interrupted(); err != nil {
			return err
		}
	}

	// Flush trie nodes which is not written yet.
	if err := stateTrieBatch.Write(); err != nil {
		logger.Error("State migration is failed by commit error", "err", err)
		return fmt.Errorf("DB write error: %v", err)
	}

	stats.stateMigrationReport(true, trieSync.Pending(), trieSync.CalcProgressPercentage())
	db.setMigrationProgress(stats.total)

	// Clear memory of trieSync
	trieSync = nil

	elapsed := time.Since(start)
	speed := float64(stats.total.Committed) / elapsed.Seconds()
	logger.Info("State migration : Copy is done",
		"totalRead", stats.total.Read, "totalCommitted", stats.total.Committed,
		"totalElapsed", elapsed, "committed per second", speed)

	if err := interrupted(); err != nil {
		return err
	}
	startCheck := time.Now()
	if err := srcState.checkMigratedState(dstState, rootHash, stop, quit); err != nil {
		if err := interrupted(); err != nil {
			return err
		}
		logger.Error("State migration : copied stateDB is invalid", "err", err)
		return err
	}
	checkElapsed := time.Since(startCheck)
	logger.Info("State migration is completed", "copyElapsed", elapsed, "checkElapsed", checkElapsed)
	return nil
}

// checkMigratedState checks that newDB has the whole state of root. It returns
// an error if stop or quit is closed before the check ends.
func (db *Database) checkMigratedState(newDB *Database, root common.Hash, stop, quit <-chan struct{}) error {
	interrupt, done := make(chan struct{}), make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-stop:
			close(interrupt)
		case <-quit:
			close(interrupt)
		case <-done:
		}
	}()
	return db.checkStateConsistency(newDB, root, interrupt)
}

// migrationStats tracks and reports on state migration.
type migrationStats struct {
	total            MigrationStatus
	read, committed  int
	initialStartTime time.Time
	startTime        mclock.AbsTime
	readElapsed      time.Duration
	processElapsed   time.Duration
	writeElapsed     time.Duration
}

func (st *migrationStats) stateMigrationReport(force bool, pending int, progress float64) {
	var (
		now     = mclock.Now()
		elapsed = time.Duration(now) - time.Duration(st.startTime)
	)

	st.total.Pending = pending
	if force || elapsed >= log.StatsReportLimit {
		st.total.Read += st.read
		st.total.Committed += st.committed
		st.total.Progress = progress

		progressStr := strconv.FormatFloat(st.total.Progress, 'f', 4, 64)
		progressStr = strings.TrimRight(progressStr, "0")
		progressStr = strings.TrimRight(progressStr, ".") + "%"

		logger.Info("State migration progress",
			"progress", progressStr,
			"totalRead", st.total.Read, "totalCommitted", st.total.Committed, "pending", st.total.Pending,
			"read", st.read, "readElapsed", st.readElapsed, "processElapsed", st.processElapsed,
			"written", st.committed, "writeElapsed", st.writeElapsed,
			"elapsed", common.PrettyDuration(elapsed),
			"totalElapsed", time.Since(st.initialStartTime))

		st.read, st.committed = 0, 0
		st.startTime = now
	}
}

func concurrentRead(db *Database, quitCh chan struct{}, hashCh chan common.Hash, resultCh chan SyncResult) {
	for {
		select {
		case <-quitCh:
			return
		case hash := <-hashCh:
			data, err := db.nodeFromOld(hash.ExtendZero())
			if err != nil {
				data, err = db.ContractCode(hash)
			}
			result := SyncResult{Hash: hash, Data: data}
			if err != nil {
				result = SyncResult{Hash: hash, Err: err}
			}
			select {
			case resultCh <- result:
			case <-quitCh:
				return
			}
		}
	}
}

func migrationCommit(s *TrieSync, batch database.TablesBatch) (int, error) {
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
