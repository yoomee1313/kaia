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
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/rlp"
)

// A table is one type of stored value: V under keys made from K, in the
// database of one entry type. The tables are declared in schema.go next to
// their keys, and the accessors of the DBManager read and write through them
// with read, has, write and del.
type table[K, V any] struct {
	name  string
	db    DBEntryType
	key   func(K) []byte
	codec codec[V]
}

// codec encodes a value into its stored bytes and back.
type codec[V any] struct {
	encode func(V) ([]byte, error)
	decode func([]byte) (V, error)
}

// tableReader is what tables are read from: the DBManager, which picks the
// database of each table.
type tableReader interface {
	tableGet(db DBEntryType, key []byte) ([]byte, error)
	tableHas(db DBEntryType, key []byte) (bool, error)
}

// tableWriter is what tables are written to: the DBManager, or a batch of one
// database (see batchWriter).
type tableWriter interface {
	tablePut(db DBEntryType, key, value []byte) error
	tableDelete(db DBEntryType, key []byte) error
}

// read returns the value of table t under k. ok is false if there is none; an
// empty value counts as none.
func read[K, V any](r tableReader, t table[K, V], k K) (v V, ok bool, err error) {
	raw, err := r.tableGet(t.db, t.key(k))
	if errors.Is(err, dataNotFoundErr) || (err == nil && len(raw) == 0) {
		return v, false, nil
	}
	if err != nil {
		return v, false, err
	}
	if v, err = t.codec.decode(raw); err != nil {
		return v, false, fmt.Errorf("%s: %w", t.name, err)
	}
	return v, true, nil
}

// has reports whether table t has a value under k.
func has[K, V any](r tableReader, t table[K, V], k K) (bool, error) {
	return r.tableHas(t.db, t.key(k))
}

// write stores v in table t under k.
func write[K, V any](w tableWriter, t table[K, V], k K, v V) error {
	raw, err := t.codec.encode(v)
	if err != nil {
		return fmt.Errorf("%s: %w", t.name, err)
	}
	return w.tablePut(t.db, t.key(k), raw)
}

// del removes the value of table t under k.
func del[K, V any](w tableWriter, t table[K, V], k K) error {
	return w.tableDelete(t.db, t.key(k))
}

// found turns a read result into the result of a database Get: the not-found
// error when there is no value.
func found[V any](v V, ok bool, err error) (V, error) {
	if err == nil && !ok {
		err = dataNotFoundErr
	}
	return v, err
}

func (dbm *databaseManager) tableGet(db DBEntryType, key []byte) ([]byte, error) {
	return dbm.getDatabase(db).Get(key)
}

func (dbm *databaseManager) tableHas(db DBEntryType, key []byte) (bool, error) {
	return dbm.getDatabase(db).Has(key)
}

func (dbm *databaseManager) tablePut(db DBEntryType, key, value []byte) error {
	return dbm.getDatabase(db).Put(key, value)
}

func (dbm *databaseManager) tableDelete(db DBEntryType, key []byte) error {
	return dbm.getDatabase(db).Delete(key)
}

// batchWriter returns a tableWriter over w, a batch (or database) of the
// entry type db, for the batches the callers hold. Writing a table of another
// database to it is an error.
func batchWriter(db DBEntryType, w KeyValueWriter) tableWriter {
	return oneDBWriter{db, w}
}

type oneDBWriter struct {
	db DBEntryType
	w  KeyValueWriter
}

func (o oneDBWriter) check(db DBEntryType) error {
	if db != o.db {
		return fmt.Errorf("a table of %s written to a batch of %s", dbBaseDirs[db], dbBaseDirs[o.db])
	}
	return nil
}

func (o oneDBWriter) tablePut(db DBEntryType, key, value []byte) error {
	if err := o.check(db); err != nil {
		return err
	}
	return o.w.Put(key, value)
}

func (o oneDBWriter) tableDelete(db DBEntryType, key []byte) error {
	if err := o.check(db); err != nil {
		return err
	}
	return o.w.Delete(key)
}

var errValueLength = errors.New("unexpected value length")

var (
	bytesCodec = codec[[]byte]{
		encode: func(b []byte) ([]byte, error) { return b, nil },
		decode: func(b []byte) ([]byte, error) { return b, nil },
	}
	hashCodec = codec[common.Hash]{
		encode: func(h common.Hash) ([]byte, error) { return h.Bytes(), nil },
		decode: func(b []byte) (common.Hash, error) { return common.BytesToHash(b), nil },
	}
	uint64BECodec = codec[uint64]{
		encode: func(n uint64) ([]byte, error) { return common.Int64ToByteBigEndian(n), nil },
		decode: func(b []byte) (uint64, error) {
			if len(b) != 8 {
				return 0, errValueLength
			}
			return binary.BigEndian.Uint64(b), nil
		},
	}
)

// rlpPtrCodec stores a *V as its RLP encoding.
func rlpPtrCodec[V any]() codec[*V] {
	return codec[*V]{
		encode: func(v *V) ([]byte, error) { return rlp.EncodeToBytes(v) },
		decode: func(b []byte) (*V, error) {
			v := new(V)
			if err := rlp.Decode(bytes.NewReader(b), v); err != nil {
				return nil, err
			}
			return v, nil
		},
	}
}
