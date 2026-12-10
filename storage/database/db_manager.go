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
	"strings"
	"sync"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/log"
	"github.com/pkg/errors"
)

var logger = log.NewModuleLogger(log.StorageDatabase)

type DBManager interface {
	// Table returns table id.
	Table(id TableID) *Table

	// Attach returns the value of key attached to the database, made by init
	// on the first call. Owners keep state shared by the users of one
	// database, such as caches, in it. A value with a Close method is closed
	// before the database.
	Attach(key any, init func() any) any

	Close()
	GetDBConfig() *DBConfig

	// DB migration related function
	StartDBMigration(DBManager) error

	// TryCatchUpWithPrimary makes the secondary database catch up with the
	// primary.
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

var dbBaseDirs = [databaseEntryTypeSize]string{
	"misc", // do not move misc
	"header",
	"body",
	"receipts",
	"statetrie",
	"statetrie_migrated", // "statetrie_migrated_#N" path will be used. (#N is the time it is created, in nanoseconds.)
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
	dbs    []Database
	tables [tableIDSize]Table // the tables of dbs, set by initTables
	attach sync.Map

	// lockDirs guards the engines of the state trie directories, which
	// ReplaceDir and DropDir change.
	lockDirs sync.RWMutex

	// lockClose guards closed against the background removeOldDB writing to a closed MiscDB.
	lockClose sync.RWMutex
	closed    bool
}

func NewMemoryDBManager() DBManager {
	dbc := &DBConfig{DBType: MemoryDB}

	dbm := databaseManager{
		config: dbc,
		dbs:    make([]Database, 1, 1),
	}
	dbm.dbs[0] = NewMemDB()
	dbm.initTables()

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
}

// isSecondary reports whether the database follows a primary one, which writes
// the same files.
func (dbc *DBConfig) isSecondary() bool {
	return dbc.DBType == RocksDB && dbc.RocksDBConfig != nil && dbc.RocksDBConfig.Secondary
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
	dbm.initTables()
	return dbm, nil
}

// newMiscDB returns misc DBManager. If not exist, the function create DB before returning.
func newMiscDB(dbc *DBConfig) Database {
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
	var db Database
	var err error

	// Create Misc DB first to get the DB directory of stateTrieDB.
	miscDB := newMiscDB(dbc)
	dbm.dbs[MiscDB] = miscDB
	dbm.initTables() // getDBDir reads a table of miscDB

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
	dbm.initTables()

	return dbm, nil
}

// newDatabase returns Database interface with given DBConfig.
func newDatabase(dbc *DBConfig, entryType DBEntryType) (Database, error) {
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
		dbs:    make([]Database, databaseEntryTypeSize),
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
		dbm.removeLeftOldDB()
		return dbm
	}
	logger.Crit("Must not reach here!")
	return nil
}

func (dbm *databaseManager) getDBDir(dbEntry DBEntryType) string {
	dir, _ := dbm.Table(databaseDirs).Get(common.Int64ToByteBigEndian(uint64(dbEntry)))
	if len(dir) == 0 {
		return dbBaseDirs[dbEntry]
	}
	return string(dir)
}

func (dbm *databaseManager) setDBDir(dbEntry DBEntryType, newDBDir string) {
	if err := dbm.Table(databaseDirs).Put(common.Int64ToByteBigEndian(uint64(dbEntry)), []byte(newDBDir)); err != nil {
		logger.Crit("Failed to put DB dir", "err", err)
	}
}

// setDirsAndOldDBPath sets the directories of dirs and the path of the old
// database to remove in one write, so that a crash leaves either all or none
// of them.
func (dbm *databaseManager) setDirsAndOldDBPath(dirs map[DBEntryType]string, oldPath string) {
	batch := NewTablesBatch(dbm.Table(databaseDirs), dbm.Table(migrationOldDBPath))
	defer batch.Release()
	for entry, dir := range dirs {
		if err := batch.Table(databaseDirs).Put(common.Int64ToByteBigEndian(uint64(entry)), []byte(dir)); err != nil {
			logger.Crit("Failed to put DB dir", "err", err)
		}
	}
	if err := batch.Table(migrationOldDBPath).Put(nil, []byte(oldPath)); err != nil {
		logger.Crit("Failed to put migration cleanup dir", "err", err)
	}
	if err := batch.Write(); err != nil {
		logger.Crit("Failed to write DB dirs", "err", err)
	}
}

func (dbm *databaseManager) getMigrationOldDBPath() string {
	path, _ := dbm.Table(migrationOldDBPath).Get(nil)
	return string(path)
}

func (dbm *databaseManager) setMigrationOldDBPath(dbDir string) {
	if err := dbm.Table(migrationOldDBPath).Put(nil, []byte(dbDir)); err != nil {
		logger.Crit("Failed to put migration cleanup dir", "err", err)
	}
}

// dirPath returns the path of the directory of dbEntry.
func (dbm *databaseManager) dirPath(dbEntry DBEntryType) string {
	return filepath.Join(dbm.config.Dir, dbm.getDBDir(dbEntry))
}

// removeLeftOldDB removes, in the background, the old database left when the
// DB manager was closed before removing it. A secondary database leaves it to
// the primary.
func (dbm *databaseManager) removeLeftOldDB() {
	path := dbm.getMigrationOldDBPath()
	if path == "" || dbm.config.isSecondary() {
		return
	}
	if dbm.usesDir(path) {
		logger.Error("The old database to remove is in use; keeping it", "dir", path)
		dbm.setMigrationOldDBPath("")
		return
	}
	logger.Info("Removing the old database left on disk", "dir", path)
	go dbm.removeOldDB(path)
}

// usesDir reports whether path is the directory of an open database, as when
// the databases were moved to where the old one was.
func (dbm *databaseManager) usesDir(path string) bool {
	old, err := os.Stat(path)
	if err != nil {
		return false
	}
	for et, db := range dbm.dbs {
		if db == nil {
			continue
		}
		if used, err := os.Stat(dbm.dirPath(DBEntryType(et))); err == nil && os.SameFile(old, used) {
			return true
		}
	}
	return false
}

// removeOldDB removes the old database at dbPath, whose path is in MiscDB, and
// then the path. The DB manager can be closed meanwhile; then the path stays,
// and the removal is retried when the database is opened again.
func (dbm *databaseManager) removeOldDB(dbPath string) {
	if err := os.RemoveAll(dbPath); err != nil {
		logger.Error("Failed to remove the database due to an error", "err", err, "dir", dbPath)
		return
	}
	logger.Info("Successfully removed database", "path", dbPath)

	dbm.lockClose.RLock()
	defer dbm.lockClose.RUnlock()
	if dbm.closed {
		logger.Warn("Database closed before old database removal finished", "dir", dbPath)
		return
	}
	// Another database may have been dropped meanwhile.
	dbm.lockDirs.RLock()
	defer dbm.lockDirs.RUnlock()
	if dbm.getMigrationOldDBPath() == dbPath {
		dbm.setMigrationOldDBPath("")
	}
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

// GetDBConfig returns DBConfig of the DB manager.
func (dbm *databaseManager) GetDBConfig() *DBConfig {
	return dbm.config
}

func (dbm *databaseManager) getDatabase(dbEntryType DBEntryType) Database {
	if dbm.config.DBType == MemoryDB {
		return dbm.dbs[0]
	} else {
		return dbm.dbs[dbEntryType]
	}
}

// initTables sets the tables of the databases in dbs.
func (dbm *databaseManager) initTables() {
	for id, t := range tables {
		if isStateTrieDir(t.dir) {
			t.db = &stateTrieDir{dbm, t.dir}
		} else {
			t.db = dbm.getDatabase(t.dir)
		}
		dbm.tables[id] = t
	}
}

func (dbm *databaseManager) Table(id TableID) *Table { return &dbm.tables[id] }

func (dbm *databaseManager) Attach(key any, init func() any) any {
	if v, ok := dbm.attach.Load(key); ok {
		return v
	}
	v, _ := dbm.attach.LoadOrStore(key, init())
	return v
}

func (dbm *databaseManager) Close() {
	dbm.lockClose.Lock()
	defer dbm.lockClose.Unlock()
	dbm.closed = true

	dbm.attach.Range(func(_, v any) bool {
		if c, ok := v.(interface{ Close() }); ok {
			c.Close()
		}
		return true
	})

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
}
