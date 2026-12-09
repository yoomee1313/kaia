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
	"sync"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/rcrowley/go-metrics"
)

// The state trie migration copies the live state trie of a block into a new
// state trie database. Meanwhile the state trie is written to both databases
// and read from the new one first; at the end the new database replaces the
// old one.

var (
	preimagePrefix = []byte("secure-key-") // preimagePrefix + hash -> preimage

	preimageCounter    = metrics.NewRegisteredCounter("db/preimage/total", nil)
	preimageHitCounter = metrics.NewRegisteredCounter("db/preimage/hits", nil)

	migrationStatusKey = []byte("migrationStatus")
)

// preimageKey = preimagePrefix + hash
func preimageKey(hash common.Hash) []byte {
	return append(preimagePrefix, hash.Bytes()...)
}

// TrieNodeKey = if Legacy, hash32. Otherwise, exthash
func TrieNodeKey(hash common.ExtHash) []byte {
	if hash.IsZeroExtended() {
		return hash.Unextend().Bytes()
	} else {
		return hash.Bytes()
	}
}

// migration is the state trie migration of a database, shared by its users.
type migration struct {
	lock     sync.RWMutex
	on       bool
	blockNum uint64
}

type migrationKey struct{}

// migrationOf returns the state trie migration of dbm.
func migrationOf(dbm database.DBManager) *migration {
	return dbm.Attach(migrationKey{}, func() any { return newMigration(dbm) }).(*migration)
}

// newMigration reads the state trie migration status of dbm, as it is opened.
func newMigration(dbm database.DBManager) *migration {
	m := &migration{}
	if dbm.GetDBConfig().SingleDB {
		return m
	}
	if migrationBlockNum := readMigrationStatus(dbm); migrationBlockNum > 0 {
		mdb := dbm.Table(database.StateTrieMigrationDB)
		if mdb == nil {
			logger.Error("Failed to load StateTrieMigrationDB database", "migrationBlockNumber", migrationBlockNum)
		} else {
			m.on = true
			m.blockNum = migrationBlockNum
		}
	}
	return m
}

// NewBatch returns a batch of the state trie table of db, which writes to the
// new state trie database too during the state trie migration.
func NewBatch(dbm database.DBManager) database.Batch {
	m := migrationOf(dbm)
	m.lock.RLock()
	defer m.lock.RUnlock()

	if m.on {
		newDBBatch := dbm.Table(database.StateTrieMigrationDB).NewBatch()
		oldDBBatch := dbm.Table(database.StateTrieDB).NewBatch()
		return newStateTrieDBBatch([]database.Batch{oldDBBatch, newDBBatch})
	}
	return dbm.Table(database.StateTrieDB).NewBatch()
}

// InMigration returns whether the state trie migration is in progress.
func (db *Database) InMigration() bool {
	return inMigration(db.diskDB)
}

// MigrationBlockNumber returns the block whose state is migrated.
func (db *Database) MigrationBlockNumber() uint64 {
	return migrationBlockNumber(db.diskDB)
}

// CreateMigrationDBAndSetStatus creates the new state trie database and starts
// the state trie migration of the state of block blockNum.
func (db *Database) CreateMigrationDBAndSetStatus(blockNum uint64) error {
	if db.InMigration() {
		logger.Warn("Failed to set a new state trie migration db. Already in migration")
		return errors.New("already in migration")
	}
	m := migrationOf(db.diskDB)
	return db.diskDB.CreateMigrationDBAndSetStatus(blockNum, &m.lock, func() { writeMigrationStatus(db.diskDB, blockNum) })
}

// FinishStateMigration ends the state trie migration: if succeed, the new
// state trie database replaces the old one, otherwise it is dropped. It
// returns a channel that closes when the dropped database is removed.
func (db *Database) FinishStateMigration(succeed bool) chan struct{} {
	m := migrationOf(db.diskDB)
	return db.diskDB.FinishStateMigration(succeed, &m.lock, func() { writeMigrationStatus(db.diskDB, 0) })
}

// HasTrieNode reports whether the trie node of hash is on disk.
func (db *Database) HasTrieNode(hash common.ExtHash) (bool, error) {
	return hasTrieNode(db.diskDB, hash)
}

// ReadTrieNode reads the trie node of hash from disk.
func (db *Database) ReadTrieNode(hash common.ExtHash) ([]byte, error) {
	return readTrieNode(db.diskDB, hash)
}

// WriteTrieNode writes the trie node of hash to disk.
func (db *Database) WriteTrieNode(hash common.ExtHash, node []byte) {
	writeTrieNode(db.diskDB, hash, node)
}

// ReadPreimage retrieves a single preimage of the provided hash from disk.
func (db *Database) ReadPreimage(hash common.Hash) []byte {
	return readPreimage(db.diskDB, hash)
}

// WritePreimages writes the provided set of preimages to disk. `number` is
// the current block number, and is used for debug messages only.
func (db *Database) WritePreimages(number uint64, preimages map[common.Hash][]byte) {
	writePreimages(db.diskDB, number, preimages)
}

// WriteCode writes the provided contract code to disk.
func (db *Database) WriteCode(hash common.Hash, code []byte) {
	writeCode(db.diskDB, hash, code)
}

func readTrieNode(dbm database.DBManager, hash common.ExtHash) ([]byte, error) {
	m := migrationOf(dbm)
	m.lock.RLock()
	defer m.lock.RUnlock()

	if m.on {
		if val, err := readTrieNodeFromNew(dbm, hash); err == nil {
			return val, nil
		} else if err != database.ErrDataNotFound {
			// TODO-Kaia-Database Need to be properly handled
			logger.Error("Unexpected error while reading cached trie node from state migration database", "err", err)
		}
	}
	val, err := readTrieNodeFromOld(dbm, hash)
	if err != nil && err != database.ErrDataNotFound {
		// TODO-Kaia-Database Need to be properly handled
		logger.Error("Unexpected error while reading cached trie node", "err", err)
	}
	return val, err
}

func hasTrieNode(dbm database.DBManager, hash common.ExtHash) (bool, error) {
	val, err := readTrieNode(dbm, hash)
	if val == nil || err != nil {
		return false, err
	} else {
		return true, nil
	}
}

// hasCodeWithPrefix checks if the contract code corresponding to the
// provided code hash is present in the db. This function will only check
// presence using the prefix-scheme.
func hasCodeWithPrefix(dbm database.DBManager, hash common.Hash) bool {
	db := dbm.Table(database.StateTrieDB)
	ok, _ := db.Has(codeKey(hash))
	return ok
}

// readPreimage retrieves a single preimage of the provided hash.
func readPreimage(dbm database.DBManager, hash common.Hash) []byte {
	m := migrationOf(dbm)
	m.lock.RLock()
	defer m.lock.RUnlock()

	if m.on {
		if val, err := dbm.Table(database.StateTrieMigrationDB).Get(preimageKey(hash)); err == nil {
			return val
		}
	}
	return readPreimageFromOld(dbm, hash)
}

func readTrieNodeFromNew(dbm database.DBManager, hash common.ExtHash) ([]byte, error) {
	return dbm.Table(database.StateTrieMigrationDB).Get(TrieNodeKey(hash))
}

func hasTrieNodeFromNew(dbm database.DBManager, hash common.ExtHash) (bool, error) {
	val, err := readTrieNodeFromNew(dbm, hash)
	if val == nil || err != nil {
		return false, err
	} else {
		return true, nil
	}
}

// ReadPreimage retrieves a single preimage of the provided hash.
func readPreimageFromNew(dbm database.DBManager, hash common.Hash) []byte {
	data, _ := dbm.Table(database.StateTrieMigrationDB).Get(preimageKey(hash))
	return data
}

func readTrieNodeFromOld(dbm database.DBManager, hash common.ExtHash) ([]byte, error) {
	db := dbm.Table(database.StateTrieDB)
	return db.Get(TrieNodeKey(hash))
}

func hasTrieNodeFromOld(dbm database.DBManager, hash common.ExtHash) (bool, error) {
	val, err := readTrieNodeFromOld(dbm, hash)
	if val == nil || err != nil {
		return false, err
	} else {
		return true, nil
	}
}

// ReadPreimage retrieves a single preimage of the provided hash.
func readPreimageFromOld(dbm database.DBManager, hash common.Hash) []byte {
	db := dbm.Table(database.StateTrieDB)
	data, _ := db.Get(preimageKey(hash))
	return data
}

func writeTrieNode(dbm database.DBManager, hash common.ExtHash, node []byte) {
	m := migrationOf(dbm)
	m.lock.RLock()
	defer m.lock.RUnlock()

	if m.on {
		if err := dbm.Table(database.StateTrieMigrationDB).Put(TrieNodeKey(hash), node); err != nil {
			logger.Crit("Failed to store trie node", "err", err)
		}
	}
	if err := dbm.Table(database.StateTrieDB).Put(TrieNodeKey(hash), node); err != nil {
		logger.Crit("Failed to store trie node", "err", err)
	}
}

// writePreimages writes the provided set of preimages to the database. `number` is the
// current block number, and is used for debug messages only.
func writePreimages(dbm database.DBManager, number uint64, preimages map[common.Hash][]byte) {
	batch := NewBatch(dbm)
	defer batch.Release()
	for hash, preimage := range preimages {
		if err := batch.Put(preimageKey(hash), preimage); err != nil {
			logger.Crit("Failed to store trie preimage", "err", err)
		}
		if _, err := database.WriteBatchesOverThreshold(batch); err != nil {
			logger.Crit("Failed to store trie preimage", "err", err)
		}
	}
	if err := batch.Write(); err != nil {
		logger.Crit("Failed to batch write trie preimage", "err", err, "blockNumber", number)
	}
	preimageCounter.Inc(int64(len(preimages)))
	preimageHitCounter.Inc(int64(len(preimages)))
}

// writeCode writes the provided contract code database.
func writeCode(dbm database.DBManager, hash common.Hash, code []byte) {
	m := migrationOf(dbm)
	m.lock.RLock()
	defer m.lock.RUnlock()

	dbs := make([]database.Database, 0, 2)
	if m.on {
		dbs = append(dbs, dbm.Table(database.StateTrieMigrationDB))
	}
	dbs = append(dbs, dbm.Table(database.StateTrieDB))
	for _, db := range dbs {
		if err := db.Put(codeKey(hash), code); err != nil {
			logger.Crit("Failed to store contract code", "err", err)
		}
	}
}

func inMigration(dbm database.DBManager) bool {
	m := migrationOf(dbm)
	m.lock.RLock()
	defer m.lock.RUnlock()

	return m.on
}

func migrationBlockNumber(dbm database.DBManager) uint64 {
	m := migrationOf(dbm)
	return m.blockNum
}

func readMigrationStatus(dbm database.DBManager) uint64 {
	miscDB := dbm.Table(database.MiscDB)

	enc, _ := miscDB.Get(migrationStatusKey)
	if len(enc) != 8 {
		return 0
	}

	blockNum := binary.BigEndian.Uint64(enc)
	return blockNum
}

func writeMigrationStatus(dbm database.DBManager, blockNum uint64) {
	m := migrationOf(dbm)
	miscDB := dbm.Table(database.MiscDB)
	if err := miscDB.Put(migrationStatusKey, common.Int64ToByteBigEndian(blockNum)); err != nil {
		logger.Crit("Failed to set state trie migration status", "err", err)
	}

	if blockNum == 0 {
		m.on = false
		return
	}

	m.on, m.blockNum = true, blockNum
}

type stateTrieDBBatch struct {
	batches []database.Batch
}

func newStateTrieDBBatch(batches []database.Batch) database.Batch {
	return &stateTrieDBBatch{batches: batches}
}

func (stdBatch *stateTrieDBBatch) Put(key []byte, value []byte) error {
	var errResult error
	for _, batch := range stdBatch.batches {
		if err := batch.Put(key, value); err != nil {
			errResult = err
		}
	}
	return errResult
}

func (stdBatch *stateTrieDBBatch) Delete(key []byte) error {
	var errResult error
	for _, batch := range stdBatch.batches {
		if err := batch.Delete(key); err != nil {
			errResult = err
		}
	}
	return errResult
}

// ValueSize is called to determine whether to write batches when it exceeds
// certain limit. stdBatch returns the largest size of its batches to
// write all batches at once when one of batch exceeds the limit.
func (stdBatch *stateTrieDBBatch) ValueSize() int {
	maxSize := 0
	for _, batch := range stdBatch.batches {
		if batch.ValueSize() > maxSize {
			maxSize = batch.ValueSize()
		}
	}

	return maxSize
}

// Write passes the list of batch to WriteBatchesParallel for writing batches.
func (stdBatch *stateTrieDBBatch) Write() error {
	_, err := database.WriteBatchesParallel(stdBatch.batches...)
	return err
}

func (stdBatch *stateTrieDBBatch) Reset() {
	for _, batch := range stdBatch.batches {
		batch.Reset()
	}
}

func (stdBatch *stateTrieDBBatch) Release() {
	for _, batch := range stdBatch.batches {
		batch.Release()
	}
}

func (stdBatch *stateTrieDBBatch) Replay(w database.KeyValueWriter) error {
	var errResult error
	for _, batch := range stdBatch.batches {
		if err := batch.Replay(w); err != nil {
			errResult = err
		}
	}
	return errResult
}
