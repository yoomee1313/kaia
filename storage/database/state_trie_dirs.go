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

package database

import (
	"errors"
	"strconv"
	"time"
)

// Dirs changes the directories of the tables as a whole, for the owner of all the
// tables in them. Storage removes a dropped directory in the background, and the
// next time the database is opened if it was closed before that.
type Dirs interface {
	// ReplaceDir puts the directory new in the place of old at once, and drops
	// old; new becomes empty. Only StateTrieMigrationDB replaces StateTrieDB.
	ReplaceDir(old, new DBEntryType) error

	// DropDir drops the directory, which becomes empty. Only
	// StateTrieMigrationDB is dropped.
	DropDir(dir DBEntryType) error
}

func (dbm *databaseManager) ReplaceDir(old, new DBEntryType) error {
	if old != StateTrieDB || new != StateTrieMigrationDB {
		return errors.New("storage: only the state trie migration directory replaces the state trie directory")
	}
	if shared, err := dbm.sharedStateTrieDirs(); err != nil || shared {
		return err
	}

	dbm.lockDirs.Lock()
	defer dbm.lockDirs.Unlock()
	if dbm.dbs[new] == nil {
		return errors.New("storage: no state trie migration directory to replace with")
	}
	oldPath := dbm.dirPath(old)
	dbm.dbs[old].Close()
	dbm.setDirsAndOldDBPath(map[DBEntryType]string{old: dbm.getDBDir(new), new: ""}, oldPath)
	dbm.dbs[old], dbm.dbs[new] = dbm.dbs[new], nil
	go dbm.removeOldDB(oldPath)
	return nil
}

func (dbm *databaseManager) DropDir(dir DBEntryType) error {
	if dir != StateTrieMigrationDB {
		return errors.New("storage: only the state trie migration directory is dropped")
	}
	if shared, err := dbm.sharedStateTrieDirs(); err != nil || shared {
		return err
	}

	dbm.lockDirs.Lock()
	defer dbm.lockDirs.Unlock()
	if dbm.dbs[dir] == nil {
		return nil
	}
	path := dbm.dirPath(dir)
	dbm.dbs[dir].Close()
	dbm.setDirsAndOldDBPath(map[DBEntryType]string{dir: ""}, path)
	dbm.dbs[dir] = nil
	go dbm.removeOldDB(path)
	return nil
}

// sharedStateTrieDirs reports an error if the state trie directories cannot be
// told apart, and true if they share one engine (a memory database), where the
// migration has nothing to move.
func (dbm *databaseManager) sharedStateTrieDirs() (shared bool, err error) {
	if dbm.config.SingleDB {
		return false, errors.New("singleDB does not support state trie migration")
	}
	return dbm.config.DBType == MemoryDB, nil
}

func isStateTrieDir(dir DBEntryType) bool {
	return dir == StateTrieDB || dir == StateTrieMigrationDB
}

// stateTrieDir is the database of the tables in a state trie directory. It looks
// the engine up on each use, since ReplaceDir and DropDir change it.
type stateTrieDir struct {
	dbm *databaseManager
	dir DBEntryType
}

// lock returns the engine, which does not change until lockDirs is unlocked for
// reading. The state trie migration directory is opened on its first use.
func (d *stateTrieDir) lock() Database {
	d.dbm.lockDirs.RLock()
	for d.dbm.getDatabase(d.dir) == nil {
		d.dbm.lockDirs.RUnlock()
		d.dbm.openMigrationDB()
		d.dbm.lockDirs.RLock()
	}
	return d.dbm.getDatabase(d.dir)
}

func (d *stateTrieDir) Get(key []byte) ([]byte, error) {
	defer d.dbm.lockDirs.RUnlock()
	return d.lock().Get(key)
}

func (d *stateTrieDir) Has(key []byte) (bool, error) {
	defer d.dbm.lockDirs.RUnlock()
	return d.lock().Has(key)
}

func (d *stateTrieDir) Put(key, value []byte) error {
	defer d.dbm.lockDirs.RUnlock()
	return d.lock().Put(key, value)
}

func (d *stateTrieDir) Delete(key []byte) error {
	defer d.dbm.lockDirs.RUnlock()
	return d.lock().Delete(key)
}

func (d *stateTrieDir) NewBatch() Batch {
	defer d.dbm.lockDirs.RUnlock()
	return d.lock().NewBatch()
}

func (d *stateTrieDir) NewIterator(prefix, start []byte) Iterator {
	defer d.dbm.lockDirs.RUnlock()
	return d.lock().NewIterator(prefix, start)
}

// openMigrationDB opens a new engine for the state trie migration directory if
// none is open.
func (dbm *databaseManager) openMigrationDB() {
	dbm.lockDirs.Lock()
	defer dbm.lockDirs.Unlock()
	if dbm.dbs[StateTrieMigrationDB] != nil {
		return
	}
	dbDir := dbBaseDirs[StateTrieMigrationDB] + "_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	newDBConfig := getDBEntryConfig(dbm.config, StateTrieMigrationDB, dbDir)
	var newDB Database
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

	dbm.setDBDir(StateTrieMigrationDB, dbDir)
	dbm.dbs[StateTrieMigrationDB] = newDB
}
