// Modifications Copyright 2024 The Kaia Authors
// Copyright 2018 The klaytn Authors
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
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/erigontech/erigon-lib/kaiatrie"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/log"
	"github.com/pkg/errors"
)

var logger = log.NewModuleLogger(log.StorageDatabase)

// Tables opens the tables by TableID. Owners outside storage take Tables and
// open their own tables.
type Tables interface {
	// Table returns the database of table id. Its keys are the variable part
	// of the stored keys; it adds and strips the prefix and suffix of the
	// table.
	Table(id TableID) Database

	// NewTablesBatch returns a batch that writes the given tables at once. The
	// tables must be in one directory.
	NewTablesBatch(ids ...TableID) TablesBatch

	// Attach returns the value of key attached to the database, made by init
	// on the first call. Owners keep state shared by the users of one
	// database, such as caches, in it.
	Attach(key any, init func() any) any
}

// TablesBatch writes several tables of one directory at once.
type TablesBatch interface {
	// Table returns the writer of table id in the batch. It panics if the
	// table is in another directory.
	Table(id TableID) KeyValueWriter

	ValueSize() int
	Write() error
	Reset()
	Release()
}

type DBManager interface {
	IsParallelDBWrite() bool
	IsSingle() bool
	InMigration() bool
	MigrationBlockNumber() uint64
	MigrationOldDBPath() string
	getStateTrieMigrationInfo() uint64

	Close()
	NewBatch(dbType DBEntryType) Batch

	Tables
	getDBDir(dbEntry DBEntryType) string
	setDBDir(dbEntry DBEntryType, newDBDir string)
	getMigrationOldDBPath() string
	setMigrationOldDBPath(newDBDir string)
	RemoveOldDB(dbPath string, endCheck chan struct{})
	setStateTrieMigrationStatus(uint64)
	GetMemDB() *MemDB
	GetDBConfig() *DBConfig
	getDatabase(DBEntryType) kvStore
	CreateMigrationDBAndSetStatus(blockNum uint64) error
	FinishStateMigration(succeed bool) chan struct{}
	GetMiscDB() Database
	GetHeaderDB() Database
	GetBodyDB() Database
	GetReceiptsDB() Database
	GetStateTrieDB() Database
	GetTxLookupEntryDB() Database
	GetSnapshotDB() Database
	GetDomainsManager() *kaiatrie.DomainsManager

	// MigrationSourceTable returns table id of the state trie directory as in
	// the database being migrated from.
	MigrationSourceTable(id TableID) Database

	// DB migration related function
	StartDBMigration(DBManager) error

	TryCatchUpWithPrimary() error

	Stat(string) (string, error)
	Compact([]byte, []byte) error
	CompactDir(dir string, start, limit []byte) error
}

type DBEntryType uint8

const (
	MiscDB DBEntryType = iota // Do not move MiscDB which has the path of others DB.
	headerDB
	BodyDB
	ReceiptsDB
	StateTrieDB
	StateTrieMigrationDB
	TxLookUpEntryDB
	bridgeServiceDB
	SnapshotDB
	// databaseEntryTypeSize should be the last item in this list!!
	databaseEntryTypeSize
)

func (et DBEntryType) String() string {
	return dbBaseDirs[et]
}

const (
	notInMigrationFlag = 0
	inMigrationFlag    = 1
)

var dbBaseDirs = [databaseEntryTypeSize]string{
	"misc", // do not move misc
	"header",
	"body",
	"receipts",
	"statetrie",
	"statetrie_migrated", // "statetrie_migrated_#N" path will be used. (#N is a migrated block number.)
	"txlookup",
	"bridgeservice",
	"snapshot",
}

// Sum of dbConfigRatio should be 100.
// Otherwise, logger.Crit will be called at checkDBEntryConfigRatio.
var dbConfigRatio = [databaseEntryTypeSize]int{
	2,  // MiscDB
	5,  // headerDB
	5,  // BodyDB
	5,  // ReceiptsDB
	40, // StateTrieDB
	37, // StateTrieMigrationDB
	2,  // TXLookUpEntryDB
	1,  // bridgeServiceDB
	3,  // SnapshotDB
}

// checkDBEntryConfigRatio checks if sum of dbConfigRatio is 100.
// If it isn't, logger.Crit is called.
func checkDBEntryConfigRatio() {
	entryConfigRatioSum := 0
	for i := range int(databaseEntryTypeSize) {
		entryConfigRatioSum += dbConfigRatio[i]
	}
	if entryConfigRatioSum != 100 {
		logger.Crit("Sum of dbConfigRatio elements should be 100", "actual", entryConfigRatioSum)
	}
}

// getDBEntryConfig returns a new DBConfig with original DBConfig, DBEntryType and dbDir.
// It adjusts configuration according to the ratio specified in dbConfigRatio and dbDirs.
func getDBEntryConfig(originalDBC *DBConfig, i DBEntryType, dbDir string) *DBConfig {
	newDBC := *originalDBC
	ratio := dbConfigRatio[i]

	newDBC.LevelDBCacheSize = originalDBC.LevelDBCacheSize * ratio / 100
	newDBC.OpenFilesLimit = originalDBC.OpenFilesLimit * ratio / 100

	newDBC.PebbleDBCacheSize = originalDBC.PebbleDBCacheSize * ratio / 100

	// Update dir to each Database specific directory.
	newDBC.Dir = filepath.Join(originalDBC.Dir, dbDir)
	// Update dynmao table name to Database specific name.
	if newDBC.DynamoDBConfig != nil {
		newDynamoDBConfig := *originalDBC.DynamoDBConfig
		newDynamoDBConfig.TableName += "-" + dbDir
		newDBC.DynamoDBConfig = &newDynamoDBConfig
	}

	if newDBC.RocksDBConfig != nil {
		newRocksDBConfig := *originalDBC.RocksDBConfig
		newRocksDBConfig.CacheSize = originalDBC.RocksDBConfig.CacheSize * uint64(ratio) / 100
		newRocksDBConfig.MaxOpenFiles = originalDBC.RocksDBConfig.MaxOpenFiles * ratio / 100
		newDBC.RocksDBConfig = &newRocksDBConfig
	}

	return &newDBC
}

type databaseManager struct {
	config *DBConfig
	dbs    []kvStore
	attach sync.Map // key -> value of Attach
	dm     *kaiatrie.DomainsManager

	// TODO-Kaia need to refine below.
	// -merge status variable
	lockInMigration      sync.RWMutex
	inMigration          bool
	migrationBlockNumber uint64
	migrationOldDBPath   string

	// lockClose guards closed against the background RemoveOldDB writing to a closed MiscDB.
	lockClose sync.RWMutex
	closed    bool
}

func NewMemoryDBManager() DBManager {
	dbc := &DBConfig{DBType: MemoryDB}

	dbm := databaseManager{
		config: dbc,
		dbs:    make([]kvStore, 1, 1),
	}
	dbm.dbs[0] = NewMemDB()

	return &dbm
}

// DBConfig handles database related configurations.
type DBConfig struct {
	// General configurations for all types of DB.
	Dir                 string
	DBType              DBType
	SingleDB            bool // whether dbs (such as MiscDB, headerDB and etc) share one physical DB
	NumStateTrieShards  uint // the number of shards of state trie db
	ParallelDBWrite     bool
	OpenFilesLimit      int
	EnableDBPerfMetrics bool // If true, read and write performance will be logged

	// LevelDB related configurations.
	LevelDBCacheSize   int // LevelDBCacheSize = BlockCacheCapacity + WriteBuffer
	LevelDBCompression LevelDBCompressionType
	LevelDBBufferPool  bool

	// PebbleDB related configurations
	PebbleDBCacheSize int

	// RocksDB related configurations
	RocksDBConfig *RocksDBConfig

	// DynamoDB related configurations
	DynamoDBConfig *DynamoDBConfig

	// FlatTrie related configurations
	UseFlatTrie bool
}

const dbMetricPrefix = "klay/db/chaindata/"

// singleDatabaseDBManager returns DBManager which handles one single Database.
// Each Database will share one common Database.
func singleDatabaseDBManager(dbc *DBConfig) (DBManager, error) {
	dbm := newDatabaseManager(dbc)
	db, err := newDatabase(dbc, 0)
	if err != nil {
		return nil, err
	}

	db.Meter(dbMetricPrefix)
	for i := range int(databaseEntryTypeSize) {
		dbm.dbs[i] = db
	}
	return dbm, nil
}

// newMiscDB returns misc DBManager. If not exist, the function create DB before returning.
func newMiscDB(dbc *DBConfig) kvStore {
	newDBC := getDBEntryConfig(dbc, MiscDB, dbBaseDirs[MiscDB])
	db, err := newDatabase(newDBC, MiscDB)
	if err != nil {
		logger.Crit("Failed while generating a MISC database", "err", err)
	}

	db.Meter(dbMetricPrefix + dbBaseDirs[MiscDB] + "/")
	return db
}

// databaseDBManager returns DBManager which handles Databases.
// Each Database will have its own separated Database.
func databaseDBManager(dbc *DBConfig) (*databaseManager, error) {
	dbm := newDatabaseManager(dbc)
	var db kvStore
	var err error

	// Create Misc DB first to get the DB directory of stateTrieDB.
	miscDB := newMiscDB(dbc)
	dbm.dbs[MiscDB] = miscDB

	// Create other DBs
	for et := int(MiscDB) + 1; et < int(databaseEntryTypeSize); et++ {
		entryType := DBEntryType(et)
		dir := dbm.getDBDir(entryType)

		switch entryType {
		case StateTrieMigrationDB:
			if dir == dbBaseDirs[StateTrieMigrationDB] {
				// If there is no migration DB, skip to set.
				continue
			}
			fallthrough
		case StateTrieDB:
			newDBC := getDBEntryConfig(dbc, entryType, dir)
			if dbc.NumStateTrieShards > 1 && !dbc.DBType.selfShardable() { // make non-sharding db if the db is sharding itself
				db, err = newShardedDB(newDBC, entryType, dbc.NumStateTrieShards)
			} else {
				db, err = newDatabase(newDBC, entryType)
			}
		default:
			newDBC := getDBEntryConfig(dbc, entryType, dir)
			db, err = newDatabase(newDBC, entryType)
		}

		if err != nil {
			logger.Crit("Failed while generating databases", "DBType", dbBaseDirs[et], "err", err)
		}

		dbm.dbs[et] = db
		db.Meter(dbMetricPrefix + dbBaseDirs[et] + "/") // Each database collects metrics independently.
	}

	if dbc.UseFlatTrie {
		dmDir := filepath.Join(dbc.Dir, "flattrie")
		logger.Info("Opening DomainsManager", "dir", dmDir)
		dm, err := kaiatrie.NewDomainsManager(dmDir, logger, nil)
		if err != nil {
			logger.Crit("Failed to create domains manager", "err", err)
		}
		dbm.dm = dm
	}

	return dbm, nil
}

// newDatabase returns Database interface with given DBConfig.
func newDatabase(dbc *DBConfig, entryType DBEntryType) (kvStore, error) {
	switch dbc.DBType {
	case LevelDB:
		return NewLevelDB(dbc, entryType)
	case RocksDB:
		return NewRocksDB(dbc.Dir, dbc.RocksDBConfig)
	case PebbleDB:
		return NewPebbleDB(dbc, dbc.Dir)
	case BadgerDB:
		return NewBadgerDB(dbc.Dir)
	case MemoryDB:
		return NewMemDB(), nil
	case DynamoDB:
		return NewDynamoDB(dbc.DynamoDBConfig)
	default:
		logger.Info("database type is not set, fall back to default LevelDB")
		return NewLevelDB(dbc, 0)
	}
}

// newDatabaseManager returns the pointer of databaseManager with default configuration.
func newDatabaseManager(dbc *DBConfig) *databaseManager {
	return &databaseManager{
		config: dbc,
		dbs:    make([]kvStore, databaseEntryTypeSize),
	}
}

// NewDBManager returns DBManager interface.
// If SingleDB is false, each Database will have its own DB.
// If not, each Database will share one common DB.
func NewDBManager(dbc *DBConfig) DBManager {
	if dbc.SingleDB {
		logger.Info("Single database is used for persistent storage", "DBType", dbc.DBType)
		if dbm, err := singleDatabaseDBManager(dbc); err != nil {
			logger.Crit("Failed to create a single database", "DBType", dbc.DBType, "err", err)
		} else {
			return dbm
		}
	} else {
		checkDBEntryConfigRatio()
		logger.Info("Non-single database is used for persistent storage", "DBType", dbc.DBType)
		dbm, err := databaseDBManager(dbc)
		if err != nil {
			logger.Crit("Failed to create databases", "DBType", dbc.DBType, "err", err)
		}
		if migrationBlockNum := dbm.getStateTrieMigrationInfo(); migrationBlockNum > 0 {
			mdb := dbm.getDatabase(StateTrieMigrationDB)
			if mdb == nil {
				logger.Error("Failed to load StateTrieMigrationDB database", "migrationBlockNumber", migrationBlockNum)
			} else {
				dbm.inMigration = true
				dbm.migrationBlockNumber = migrationBlockNum
			}
		}
		dbm.migrationOldDBPath = dbm.getMigrationOldDBPath()
		return dbm
	}
	logger.Crit("Must not reach here!")
	return nil
}

func (dbm *databaseManager) IsParallelDBWrite() bool {
	return dbm.config.ParallelDBWrite
}

func (dbm *databaseManager) IsSingle() bool {
	return dbm.config.SingleDB
}

func (dbm *databaseManager) InMigration() bool {
	dbm.lockInMigration.RLock()
	defer dbm.lockInMigration.RUnlock()

	return dbm.inMigration
}

func (dbm *databaseManager) MigrationBlockNumber() uint64 {
	return dbm.migrationBlockNumber
}

func (dbm *databaseManager) MigrationOldDBPath() string {
	return dbm.migrationOldDBPath
}

func (dbm *databaseManager) NewBatch(dbEntryType DBEntryType) Batch {
	if dbEntryType == StateTrieDB {
		dbm.lockInMigration.RLock()
		defer dbm.lockInMigration.RUnlock()

		if dbm.inMigration {
			newDBBatch := dbm.getDatabase(StateTrieMigrationDB).NewBatch()
			oldDBBatch := dbm.getDatabase(StateTrieDB).NewBatch()
			return NewStateTrieDBBatch([]Batch{oldDBBatch, newDBBatch})
		}
	} else if dbEntryType == StateTrieMigrationDB {
		return dbm.getStateTrieMigrationDB().NewBatch()
	}
	return dbm.getDatabase(dbEntryType).NewBatch()
}

func NewStateTrieDBBatch(batches []Batch) Batch {
	return &stateTrieDBBatch{batches: batches}
}

type stateTrieDBBatch struct {
	batches []Batch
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
	_, err := WriteBatchesParallel(stdBatch.batches...)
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

func (stdBatch *stateTrieDBBatch) Replay(w KeyValueWriter) error {
	var errResult error
	for _, batch := range stdBatch.batches {
		if err := batch.Replay(w); err != nil {
			errResult = err
		}
	}
	return errResult
}

func (dbm *databaseManager) getDBDir(dbEntry DBEntryType) string {
	dir, ok, _ := read(dbm, databaseDirs, numberKey(uint64(dbEntry)), decodeString)
	if !ok {
		return dbBaseDirs[dbEntry]
	}
	return dir
}

func (dbm *databaseManager) setDBDir(dbEntry DBEntryType, newDBDir string) {
	if err := dbm.put(databaseDirs, numberKey(uint64(dbEntry)), []byte(newDBDir)); err != nil {
		logger.Crit("Failed to put DB dir", "err", err)
	}
}

func (dbm *databaseManager) getMigrationOldDBPath() string {
	path, _, _ := read(dbm, migrationOldDBPath, nil, decodeString)
	return path
}

func (dbm *databaseManager) setMigrationOldDBPath(dbDir string) {
	if err := dbm.put(migrationOldDBPath, nil, []byte(dbDir)); err != nil {
		logger.Crit("Failed to put migration cleanup dir", "err", err)
	}
}

func (dbm *databaseManager) getStateTrieMigrationInfo() uint64 {
	blockNum, _, _ := read(dbm, migrationStatus, nil, decodeUint64BE)
	return blockNum
}

func (dbm *databaseManager) setStateTrieMigrationStatus(blockNum uint64) {
	if err := dbm.put(migrationStatus, nil, common.Int64ToByteBigEndian(blockNum)); err != nil {
		logger.Crit("Failed to set state trie migration status", "err", err)
	}

	if blockNum == 0 {
		dbm.inMigration = false
		return
	}

	dbm.inMigration, dbm.migrationBlockNumber = true, blockNum
}

func newStateTrieMigrationDB(dbc *DBConfig, blockNum uint64) (kvStore, string) {
	dbDir := dbBaseDirs[StateTrieMigrationDB] + "_" + strconv.FormatUint(blockNum, 10)
	newDBConfig := getDBEntryConfig(dbc, StateTrieMigrationDB, dbDir)
	var newDB kvStore
	var err error
	if newDBConfig.NumStateTrieShards > 1 {
		newDB, err = newShardedDB(newDBConfig, StateTrieMigrationDB, newDBConfig.NumStateTrieShards)
	} else {
		newDB, err = newDatabase(newDBConfig, StateTrieMigrationDB)
	}
	if err != nil {
		logger.Crit("Failed to create a new database for state trie migration", "err", err)
	}

	newDB.Meter(dbMetricPrefix + dbBaseDirs[StateTrieMigrationDB] + "/") // Each database collects metrics independently.
	logger.Info("Created a new database for state trie migration", "newStateTrieDB", newDBConfig.Dir)

	return newDB, dbDir
}

// CreateMigrationDBAndSetStatus create migrationDB and set migration status.
func (dbm *databaseManager) CreateMigrationDBAndSetStatus(blockNum uint64) error {
	if dbm.InMigration() {
		logger.Warn("Failed to set a new state trie migration db. Already in migration")
		return errors.New("already in migration")
	}
	if dbm.config.SingleDB {
		logger.Warn("Setting a new database for state trie migration is allowed for non-single database only")
		return errors.New("singleDB does not support state trie migration")
	}

	logger.Info("Start setting a new database for state trie migration", "blockNum", blockNum)

	// Create a new database for migration process.
	newDB, newDBDir := newStateTrieMigrationDB(dbm.config, blockNum)

	// lock to prevent from a conflict of reading state DB and changing state DB
	dbm.lockInMigration.Lock()
	defer dbm.lockInMigration.Unlock()

	// Store migration db path in misc db
	dbm.setDBDir(StateTrieMigrationDB, newDBDir)

	// Set migration db
	dbm.dbs[StateTrieMigrationDB] = newDB

	// Store the migration status
	dbm.setStateTrieMigrationStatus(blockNum)

	return nil
}

// FinishStateMigration updates stateTrieDB and removes the old one.
// The function should be called only after when state trie migration is finished.
// It returns a channel that closes when removeOldDB is finished.
func (dbm *databaseManager) FinishStateMigration(succeed bool) chan struct{} {
	// lock to prevent from a conflict of reading state DB and changing state DB
	dbm.lockInMigration.Lock()
	defer dbm.lockInMigration.Unlock()

	dbRemoved := StateTrieDB
	dbUsed := StateTrieMigrationDB

	if !succeed {
		dbRemoved, dbUsed = dbUsed, dbRemoved
	}

	dbToBeRemoved := dbm.dbs[dbRemoved]
	dbToBeUsed := dbm.dbs[dbUsed]
	dbDirToBeRemoved := dbm.getDBDir(dbRemoved)
	dbDirToBeUsed := dbm.getDBDir(dbUsed)

	dbPathToBeRemoved := filepath.Join(dbm.config.Dir, dbDirToBeRemoved)
	dbToBeRemoved.Close()

	// Replace StateTrieDB with new one
	dbm.setDBDir(StateTrieDB, dbDirToBeUsed)
	dbm.dbs[StateTrieDB] = dbToBeUsed

	// Set the completion mark.
	// If the old database is not removed, it will be removed when the node is restarted.
	dbm.setStateTrieMigrationStatus(0)
	dbm.setMigrationOldDBPath(dbPathToBeRemoved)

	dbm.setDBDir(StateTrieMigrationDB, "")
	dbm.dbs[StateTrieMigrationDB] = nil

	endCheck := make(chan struct{})
	go dbm.RemoveOldDB(dbPathToBeRemoved, endCheck)

	// Used only for testing. Closing it takes time due to the large size of the database
	return endCheck
}

func (dbm *databaseManager) RemoveOldDB(dbPath string, endCheck chan struct{}) {
	defer func() {
		// The DB manager can be closed while the old DB is being removed.
		// Then the path stays in MiscDB and the removal is retried on the next start.
		dbm.lockClose.RLock()
		if dbm.closed {
			logger.Warn("Database closed before old database removal finished", "dir", dbPath)
		} else {
			dbm.setMigrationOldDBPath("")
		}
		dbm.lockClose.RUnlock()
		if endCheck != nil {
			close(endCheck)
		}
	}()
	if _, err := os.Stat(dbPath); err != nil {
		if os.IsNotExist(err) {
			logger.Info("Database already removed", "dir", dbPath)
			return
		}
		logger.Error("Failed to remove the database due to an error", "err", err, "dir", dbPath)
		return
	}
	dbm.removeOldDB(dbPath)
}

// Remove old database. This is called once migration(copy) is done.
func (dbm *databaseManager) removeOldDB(dbPath string) {
	if err := os.RemoveAll(dbPath); err != nil {
		logger.Error("Failed to remove the database due to an error", "err", err, "dir", dbPath)
		return
	}
	logger.Info("Successfully removed database", "path", dbPath)
}

func (dbm *databaseManager) GetMiscDB() Database {
	return dbm.dbs[MiscDB]
}

func (dbm *databaseManager) GetHeaderDB() Database {
	return dbm.dbs[headerDB]
}

func (dbm *databaseManager) GetBodyDB() Database {
	return dbm.dbs[BodyDB]
}

func (dbm *databaseManager) GetReceiptsDB() Database {
	return dbm.dbs[ReceiptsDB]
}

func (dbm *databaseManager) GetStateTrieDB() Database {
	return dbm.dbs[StateTrieDB]
}

func (dbm *databaseManager) getStateTrieMigrationDB() Database {
	return dbm.dbs[StateTrieMigrationDB]
}

func (dbm *databaseManager) GetTxLookupEntryDB() Database {
	return dbm.dbs[TxLookUpEntryDB]
}

func (dbm *databaseManager) GetSnapshotDB() Database {
	return dbm.getDatabase(SnapshotDB)
}

func (dbm *databaseManager) GetDomainsManager() *kaiatrie.DomainsManager {
	return dbm.dm
}

func (dbm *databaseManager) TryCatchUpWithPrimary() error {
	for _, db := range dbm.dbs {
		if db != nil {
			if err := db.TryCatchUpWithPrimary(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (dbm *databaseManager) Stat(property string) (string, error) {
	var stats strings.Builder
	var errs strings.Builder
	for idx, db := range dbm.dbs {
		if db != nil {
			stat, err := db.Stat(property)
			headInfo := fmt.Sprintf(" [%s:%s]\n", DBEntryType(idx), db.Type())
			if err == nil {
				stats.WriteString(headInfo + stat)
			} else {
				errs.WriteString(headInfo + err.Error())
			}
		}
	}
	if errs.String() == "" {
		return stats.String(), nil
	} else {
		return stats.String(), errors.New(errs.String())
	}
}

func (dbm *databaseManager) Compact(start []byte, limit []byte) error {
	errs := ""
	for idx, db := range dbm.dbs {
		if db != nil {
			if err := db.Compact(start, limit); err != nil {
				headInfo := fmt.Sprintf(" [%s:%s]\n", DBEntryType(idx), db.Type())
				errs = headInfo + err.Error()
			}
		}
	}
	if errs == "" {
		return nil
	} else {
		return errors.New(errs)
	}
}

// CompactDir compacts the given key range of one directory, named as in
// dbBaseDirs (e.g. "misc", "header").
func (dbm *databaseManager) CompactDir(dir string, start, limit []byte) error {
	for et, name := range dbBaseDirs {
		if name != dir {
			continue
		}
		db := dbm.getDatabase(DBEntryType(et))
		if db == nil {
			return fmt.Errorf("cannot get database: %s", dir)
		}
		return db.Compact(start, limit)
	}
	return fmt.Errorf("unknown database name: %s", dir)
}

func (dbm *databaseManager) GetMemDB() *MemDB {
	if dbm.config.DBType == MemoryDB {
		if memDB, ok := dbm.dbs[0].(*MemDB); ok {
			return memDB
		} else {
			logger.Error("DBManager is set as memory DBManager, but actual value is not set as memory DBManager.")
			return nil
		}
	}
	logger.Error("GetMemDB() call to non memory DBManager object.")
	return nil
}

// GetDBConfig returns DBConfig of the DB manager.
func (dbm *databaseManager) GetDBConfig() *DBConfig {
	return dbm.config
}

func (dbm *databaseManager) getDatabase(dbEntryType DBEntryType) kvStore {
	if dbm.config.DBType == MemoryDB {
		return dbm.dbs[0]
	} else {
		return dbm.dbs[dbEntryType]
	}
}

// dirDB returns the database of the directory of table id.
func (dbm *databaseManager) dirDB(id TableID) kvStore {
	return dbm.getDatabase(tables[id].db)
}

// tableIO returns the database to read and write table id in, and the function
// to call when done with it. During the state trie migration, the tables of
// the state trie directory are in the database being migrated from and the one
// being migrated to: writes go to both and reads try the new one first. The
// migration does not start or finish until done is called.
func (dbm *databaseManager) tableIO(id TableID) (Database, func()) {
	if tables[id].db != StateTrieDB {
		return dbm.dirDB(id), func() {}
	}
	dbm.lockInMigration.RLock()
	if dbm.inMigration {
		return &migrationDB{old: dbm.getDatabase(StateTrieDB), new: dbm.getDatabase(StateTrieMigrationDB)}, dbm.lockInMigration.RUnlock
	}
	return dbm.dirDB(id), dbm.lockInMigration.RUnlock
}

// sourceIO is tableIO for the database being migrated from only.
func (dbm *databaseManager) sourceIO(id TableID) (Database, func()) {
	dbm.lockInMigration.RLock()
	return dbm.dirDB(id), dbm.lockInMigration.RUnlock
}

func (dbm *databaseManager) Table(id TableID) Database {
	return &tableDB{dbm: dbm, id: id, io: dbm.tableIO}
}

// MigrationSourceTable returns table id of the state trie directory as in the
// database being migrated from, without the database being migrated to. Out
// of the migration, it is the same as Table.
func (dbm *databaseManager) MigrationSourceTable(id TableID) Database {
	return &tableDB{dbm: dbm, id: id, io: dbm.sourceIO}
}

func (dbm *databaseManager) Attach(key any, init func() any) any {
	if v, ok := dbm.attach.Load(key); ok {
		return v
	}
	v, _ := dbm.attach.LoadOrStore(key, init())
	return v
}

func (dbm *databaseManager) NewTablesBatch(ids ...TableID) TablesBatch {
	if len(ids) == 0 {
		panic("storage: tables batch of no table")
	}
	dir := tables[ids[0]].db
	for _, id := range ids[1:] {
		if tables[id].db != dir {
			panic(fmt.Sprintf("storage: tables batch of %s and %s in different directories", tables[ids[0]].name, tables[id].name))
		}
	}
	return &tablesBatch{Batch: dbm.NewBatch(dir), dir: dir}
}

// get and put read and write table id like its Table, with ok false for a
// missing or empty value.

func (dbm *databaseManager) get(id TableID, key []byte) ([]byte, bool, error) {
	db, done := dbm.tableIO(id)
	defer done()
	return getIn(db, id, key)
}

func (dbm *databaseManager) put(id TableID, key, value []byte) error {
	db, done := dbm.tableIO(id)
	defer done()
	return putIn(db, id, key, value)
}

// read gets the value under key in table id and decodes it. ok is false if
// there is none. Stored bytes that do not decode give an error for which
// isDecodeError is true.
func read[V any](dbm *databaseManager, id TableID, key []byte, decode func([]byte) (V, error)) (v V, ok bool, err error) {
	raw, ok, err := dbm.get(id, key)
	if !ok || err != nil {
		return v, false, err
	}
	if v, err = decode(raw); err != nil {
		return v, false, fmt.Errorf("%s: %w: %w", tables[id].name, errDecode, err)
	}
	return v, true, nil
}

func (dbm *databaseManager) Close() {
	dbm.lockClose.Lock()
	defer dbm.lockClose.Unlock()
	dbm.closed = true

	// If single DB, only close the first database.
	if dbm.config.SingleDB {
		dbm.dbs[0].Close()
		return
	}

	// If not single DB, close all databases.
	for _, db := range dbm.dbs {
		if db != nil {
			db.Close()
		}
	}

	if dbm.dm != nil {
		logger.Info("Closing MDBX domains manager")
		dbm.dm.Close()
	}
}
