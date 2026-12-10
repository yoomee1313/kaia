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
)

// The state trie migration copies the live state trie into the migrating
// tables. Meanwhile the state tables are written to both and read from the
// migrating tables first; at the end the migrating tables replace the state
// tables.
var (
	stateIDs     = []database.TableID{database.TrieNodes, database.Codes, database.LegacyCodes, database.Preimages}
	migratingIDs = []database.TableID{database.MigratingTrieNodes, database.MigratingCodes, database.MigratingLegacyCodes, database.MigratingPreimages}
	migratingOf  = map[database.TableID]database.TableID{
		database.TrieNodes:   database.MigratingTrieNodes,
		database.Codes:       database.MigratingCodes,
		database.LegacyCodes: database.MigratingLegacyCodes,
		database.Preimages:   database.MigratingPreimages,
	}
)

// migration is the state trie migration of one database, shared by its users.
type migration struct {
	mu       sync.RWMutex
	on       bool
	blockNum uint64 // the block whose state is migrated
}

type migrationKey struct{}

// migrationOf returns the migration of db, read from database.StateTrieMigration
// on the first call.
func migrationOf(db database.Tables) *migration {
	return db.Attach(migrationKey{}, func() any {
		m := &migration{}
		if b, err := db.Table(database.StateTrieMigration).Get(nil); err == nil && len(b) == 8 {
			m.blockNum = binary.BigEndian.Uint64(b)
			m.on = m.blockNum > 0
		}
		return m
	}).(*migration)
}

func (m *migration) setStatus(db database.Tables, blockNum uint64) {
	if err := db.Table(database.StateTrieMigration).Put(nil, common.Int64ToByteBigEndian(blockNum)); err != nil {
		logger.Crit("Failed to set state trie migration status", "err", err)
	}
	m.on, m.blockNum = blockNum > 0, blockNum
}

// MigrationStatus returns the block whose state is migrated, and false if no
// state trie migration is in progress.
func (db *Database) MigrationStatus() (uint64, bool) {
	m := migrationOf(db.diskDB)
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.blockNum, m.on
}

// InMigration returns whether the state trie migration is in progress.
func (db *Database) InMigration() bool {
	_, ok := db.MigrationStatus()
	return ok
}

// MigrationBlockNumber returns the block whose state is migrated.
func (db *Database) MigrationBlockNumber() uint64 {
	n, _ := db.MigrationStatus()
	return n
}

// StartMigration starts the state trie migration of the state at blockNum.
func (db *Database) StartMigration(blockNum uint64) error {
	m := migrationOf(db.diskDB)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.on {
		return errors.New("already in migration")
	}
	// Start from empty migrating tables; this fails for a single database.
	if _, err := db.diskDB.Truncate(migratingIDs...); err != nil {
		return err
	}
	m.setStatus(db.diskDB, blockNum)
	return nil
}

// FinishMigration ends the state trie migration. If succeed, the migrating
// tables replace the state tables; otherwise they are dropped. The channel
// closes when the dropped data is removed.
func (db *Database) FinishMigration(succeed bool) chan struct{} {
	m := migrationOf(db.diskDB)
	m.mu.Lock()
	defer m.mu.Unlock()

	var (
		done chan struct{}
		err  error
	)
	if succeed {
		done, err = db.diskDB.Replace(stateIDs, migratingIDs)
	} else {
		done, err = db.diskDB.Truncate(migratingIDs...)
	}
	if err != nil {
		logger.Error("Failed to finish the state trie migration", "succeed", succeed, "err", err)
		done = make(chan struct{})
		close(done)
	}
	m.setStatus(db.diskDB, 0)
	return done
}

// stateTable returns table id of the state, which follows the state trie
// migration. The other tables are returned as they are.
func stateTable(db database.Tables, id database.TableID) database.Database {
	next, ok := migratingOf[id]
	if !ok {
		return db.Table(id)
	}
	return &migratedTable{m: migrationOf(db), cur: db.Table(id), next: db.Table(next)}
}

// stateTablesBatch returns a batch of the state tables ids, which follows the
// state trie migration.
func stateTablesBatch(db database.Tables, ids ...database.TableID) database.TablesBatch {
	m := migrationOf(db)
	m.mu.RLock()
	defer m.mu.RUnlock()
	cur := db.NewTablesBatch(ids...)
	if !m.on {
		return cur
	}
	next := make([]database.TableID, len(ids))
	for i, id := range ids {
		next[i] = migratingOf[id]
	}
	return &migratedTablesBatch{cur: cur, next: db.NewTablesBatch(next...)}
}

// migratedTable is a state table during the state trie migration: writes go to
// both tables and reads try the migrating one first.
type migratedTable struct {
	m         *migration
	cur, next database.Database
}

func (t *migratedTable) Get(key []byte) ([]byte, error) {
	t.m.mu.RLock()
	defer t.m.mu.RUnlock()
	if t.m.on {
		v, err := t.next.Get(key)
		if err == nil {
			return v, nil
		}
		if !database.IsNotFound(err) {
			// TODO-Kaia-Database Need to be properly handled
			logger.Error("Unexpected error while reading from the state migration database", "err", err)
		}
	}
	return t.cur.Get(key)
}

func (t *migratedTable) Has(key []byte) (bool, error) {
	t.m.mu.RLock()
	defer t.m.mu.RUnlock()
	if t.m.on {
		if ok, _ := t.next.Has(key); ok {
			return true, nil
		}
	}
	return t.cur.Has(key)
}

func (t *migratedTable) Put(key, value []byte) error {
	t.m.mu.RLock()
	defer t.m.mu.RUnlock()
	if t.m.on {
		if err := t.next.Put(key, value); err != nil {
			return err
		}
	}
	return t.cur.Put(key, value)
}

func (t *migratedTable) Delete(key []byte) error {
	t.m.mu.RLock()
	defer t.m.mu.RUnlock()
	if t.m.on {
		if err := t.next.Delete(key); err != nil {
			return err
		}
	}
	return t.cur.Delete(key)
}

func (t *migratedTable) NewBatch() database.Batch {
	t.m.mu.RLock()
	defer t.m.mu.RUnlock()
	if !t.m.on {
		return t.cur.NewBatch()
	}
	return &migratedBatch{cur: t.cur.NewBatch(), next: t.next.NewBatch()}
}

// NewIterator iterates over the current table, which has all the keys.
func (t *migratedTable) NewIterator(prefix, start []byte) database.Iterator {
	return t.cur.NewIterator(prefix, start)
}

// migratedBatch writes a batch of a state table to both tables.
type migratedBatch struct {
	cur, next database.Batch
}

func (b *migratedBatch) Put(key, value []byte) error {
	if err := b.next.Put(key, value); err != nil {
		return err
	}
	return b.cur.Put(key, value)
}

func (b *migratedBatch) Delete(key []byte) error {
	if err := b.next.Delete(key); err != nil {
		return err
	}
	return b.cur.Delete(key)
}

// ValueSize is the larger size, to write both batches when either exceeds the
// limit.
func (b *migratedBatch) ValueSize() int { return max(b.cur.ValueSize(), b.next.ValueSize()) }

func (b *migratedBatch) Write() error {
	_, err := database.WriteBatchesParallel(b.cur, b.next)
	return err
}

func (b *migratedBatch) Reset() {
	b.cur.Reset()
	b.next.Reset()
}

func (b *migratedBatch) Release() {
	b.cur.Release()
	b.next.Release()
}

func (b *migratedBatch) Replay(w database.KeyValueWriter) error {
	return b.cur.Replay(w)
}

// migratedTablesBatch writes a batch of state tables to both directories.
type migratedTablesBatch struct {
	cur, next database.TablesBatch
}

func (b *migratedTablesBatch) Table(id database.TableID) database.KeyValueWriter {
	return &bothWriter{cur: b.cur.Table(id), next: b.next.Table(migratingOf[id])}
}

func (b *migratedTablesBatch) ValueSize() int { return max(b.cur.ValueSize(), b.next.ValueSize()) }

func (b *migratedTablesBatch) Write() error {
	_, err := database.WriteBatchesParallel(b.cur, b.next)
	return err
}

func (b *migratedTablesBatch) Reset() {
	b.cur.Reset()
	b.next.Reset()
}

func (b *migratedTablesBatch) Release() {
	b.cur.Release()
	b.next.Release()
}

type bothWriter struct {
	cur, next database.KeyValueWriter
}

func (w *bothWriter) Put(key, value []byte) error {
	if err := w.next.Put(key, value); err != nil {
		return err
	}
	return w.cur.Put(key, value)
}

func (w *bothWriter) Delete(key []byte) error {
	if err := w.next.Delete(key); err != nil {
		return err
	}
	return w.cur.Delete(key)
}
