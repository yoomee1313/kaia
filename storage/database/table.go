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
	"fmt"
)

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
	// database, such as caches, in it. A value with a Close method is closed
	// before the database.
	Attach(key any, init func() any) any

	// TryCatchUpWithPrimary makes the secondary database catch up with the
	// primary.
	TryCatchUpWithPrimary() error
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

func (dbm *databaseManager) Table(id TableID) Database {
	return &tableDB{dbm: dbm, id: id}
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
	dir := tables[ids[0]].dir
	for _, id := range ids[1:] {
		if tables[id].dir != dir {
			panic(fmt.Sprintf("storage: tables batch of %s and %s in different directories", ids[0], id))
		}
	}
	db := dbm.tableIO(ids[0])
	defer dbm.doneIO(ids[0])
	return &tableBatch{db.NewBatch(), ids[0]}
}

// dirDB returns the database of the directory of table id.
func (dbm *databaseManager) dirDB(id TableID) kvStore {
	return dbm.getDatabase(tables[id].dir)
}

// tableIO returns the database to read and write table id in. The caller
// calls doneIO when done with it.
func (dbm *databaseManager) tableIO(id TableID) Database {
	return dbm.dirDB(id)
}

func (dbm *databaseManager) doneIO(id TableID) {
}

// tableDB is the Database of one table, given by DBManager.Table. It looks up
// the directory of the table on each use.
type tableDB struct {
	dbm *databaseManager
	id  TableID
}

// Get returns the not-found error for a missing value or an empty one, except
// in BloomBits: the bloom bits of a bit set in no block of a section compress
// to nothing.
func (t *tableDB) Get(key []byte) ([]byte, error) {
	db := t.dbm.tableIO(t.id)
	defer t.dbm.doneIO(t.id)
	value, err := db.Get(t.id.key(key))
	if err == nil && len(value) == 0 && t.id != BloomBits {
		return nil, dataNotFoundErr
	}
	return value, err
}

func (t *tableDB) Has(key []byte) (bool, error) {
	db := t.dbm.tableIO(t.id)
	defer t.dbm.doneIO(t.id)
	return db.Has(t.id.key(key))
}

func (t *tableDB) Put(key, value []byte) error {
	db := t.dbm.tableIO(t.id)
	defer t.dbm.doneIO(t.id)
	return db.Put(t.id.key(key), value)
}

func (t *tableDB) Delete(key []byte) error {
	db := t.dbm.tableIO(t.id)
	defer t.dbm.doneIO(t.id)
	return db.Delete(t.id.key(key))
}

func (t *tableDB) NewBatch() Batch {
	db := t.dbm.tableIO(t.id)
	defer t.dbm.doneIO(t.id)
	return &tableBatch{db.NewBatch(), t.id}
}

// NewIterator iterates over the keys of the table that start with prefix,
// from prefix+start. Keys of other tables under the same prefix are skipped
// by suffix only, so it does not fit the tables without a prefix and those
// whose prefix overlaps another with no suffix to tell them apart.
func (t *tableDB) NewIterator(prefix, start []byte) Iterator {
	p := append([]byte(tables[t.id].prefix), prefix...)
	db := t.dbm.tableIO(t.id)
	defer t.dbm.doneIO(t.id)
	return &tableIterator{Iterator: db.NewIterator(p, start), id: t.id}
}

// tableBatch is the batch of table id. From NewTablesBatch, it is the
// TablesBatch of the tables in the directory of id.
type tableBatch struct {
	Batch
	id TableID
}

func (b *tableBatch) Put(key, value []byte) error { return b.Batch.Put(b.id.key(key), value) }
func (b *tableBatch) Delete(key []byte) error     { return b.Batch.Delete(b.id.key(key)) }

func (b *tableBatch) Table(id TableID) KeyValueWriter {
	if tables[id].dir != tables[b.id].dir {
		panic(fmt.Sprintf("storage: %s is not in the directory of the batch", id))
	}
	return &tableBatch{b.Batch, id}
}

type tableIterator struct {
	Iterator
	id  TableID
	key []byte
}

func (it *tableIterator) Next() bool {
	for it.Iterator.Next() {
		if k, ok := it.id.strip(it.Iterator.Key()); ok {
			it.key = k
			return true
		}
	}
	it.key = nil
	return false
}

func (it *tableIterator) Key() []byte { return it.key }

// IsNotFound reports whether err is the error of a Get that found no value.
func IsNotFound(err error) bool { return errors.Is(err, dataNotFoundErr) }
