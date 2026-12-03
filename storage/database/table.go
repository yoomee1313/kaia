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
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/rlp"
)

// A Table is one type of stored value: V under keys made from K, in the
// database of one entry type. The tables of storage are declared in schema.go
// next to their keys, and the accessors of the DBManager read and write
// through them with read, has, write and del. Owners outside storage declare
// theirs with NewTable and use them through Bind.
type Table[K, V any] struct {
	name   string
	db     DBEntryType
	key    func(K) []byte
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
func read[K, V any](r tableReader, t Table[K, V], k K) (v V, ok bool, err error) {
	raw, err := r.tableGet(t.db, t.key(k))
	if errors.Is(err, dataNotFoundErr) || (err == nil && len(raw) == 0) {
		return v, false, nil
	}
	if err != nil {
		return v, false, err
	}
	if v, err = t.decode(raw); err != nil {
		return v, false, &decodeError{t.name, err}
	}
	return v, true, nil
}

// decodeError is the error of read when the stored bytes do not decode.
type decodeError struct {
	table string
	err   error
}

func (e *decodeError) Error() string { return e.table + ": " + e.err.Error() }
func (e *decodeError) Unwrap() error { return e.err }

// IsDecodeError reports whether err, from reading a table, is from stored bytes
// that do not decode, as opposed to a database error.
func IsDecodeError(err error) bool {
	var d *decodeError
	return errors.As(err, &d)
}

// has reports whether table t has a value under k.
func has[K, V any](r tableReader, t Table[K, V], k K) (bool, error) {
	return r.tableHas(t.db, t.key(k))
}

// write stores v in table t under k.
func write[K, V any](w tableWriter, t Table[K, V], k K, v V) error {
	raw, err := t.encode(v)
	if err != nil {
		return fmt.Errorf("%s: %w", t.name, err)
	}
	return w.tablePut(t.db, t.key(k), raw)
}

// del removes the value of table t under k.
func del[K, V any](w tableWriter, t Table[K, V], k K) error {
	return w.tableDelete(t.db, t.key(k))
}

// readRaw returns the stored bytes of table t under k without decoding them,
// with the error of a database Get.
func readRaw[K, V any](r tableReader, t Table[K, V], k K) ([]byte, error) {
	return r.tableGet(t.db, t.key(k))
}

// writeRaw stores bytes already encoded in the format of table t under k.
func writeRaw[K, V any](w tableWriter, t Table[K, V], k K, raw []byte) error {
	return w.tablePut(t.db, t.key(k), raw)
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

// dbAs returns a tableReader and tableWriter over d, read and written as the
// database of the entry type db; it reaches the state trie tables in the
// migration database during a state migration.
func dbAs(db DBEntryType, d Database) interface {
	tableReader
	tableWriter
} {
	return oneDB{oneDBWriter{db, d}, d}
}

type oneDB struct {
	oneDBWriter
	d Database
}

func (o oneDB) tableGet(db DBEntryType, key []byte) ([]byte, error) {
	if err := o.check(db); err != nil {
		return nil, err
	}
	return o.d.Get(key)
}

func (o oneDB) tableHas(db DBEntryType, key []byte) (bool, error) {
	if err := o.check(db); err != nil {
		return false, err
	}
	return o.d.Has(key)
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

// An allocation gives the keys under a prefix, in the database of one entry
// type, to the package that owns the data stored there. The owner declares its
// tables with NewTable and reads and writes them through Bind; storage only
// keeps the key space apart.
type allocation struct {
	db     DBEntryType
	prefix string
	owner  string
}

// allocations is the key space given to the owners outside storage. A prefix is
// never reused: when an owner stops using one, its row stays.
var allocations = []allocation{
	{MiscDB, "chaindatafetcherCheckpoint", "datasync/chaindatafetcher"},
}

func init() {
	if err := checkAllocations(allocations); err != nil {
		panic(err)
	}
}

// checkAllocations returns an error if two prefixes are equal or one starts with
// the other. Prefixes of different databases are compared too, since the
// databases share one key space in a single DB.
func checkAllocations(rows []allocation) error {
	for i, a := range rows {
		if a.prefix == "" || a.owner == "" {
			return fmt.Errorf("storage: allocation %d has no prefix or owner", i)
		}
		for _, b := range rows[i+1:] {
			if strings.HasPrefix(a.prefix, b.prefix) || strings.HasPrefix(b.prefix, a.prefix) {
				return fmt.Errorf("storage: key prefix %q of %s overlaps %q of %s", a.prefix, a.owner, b.prefix, b.owner)
			}
		}
	}
	return nil
}

// NewTable declares a table of owner whose keys are prefix followed by
// suffix(k); a nil suffix makes a table of one value under the prefix alone.
// It panics unless prefix is allocated to owner in allocations; the table is in
// the database of the allocation.
func NewTable[K, V any](owner, name, prefix string, suffix func(K) []byte,
	encode func(V) ([]byte, error), decode func([]byte) (V, error)) Table[K, V] {
	for _, a := range allocations {
		if a.prefix != prefix {
			continue
		}
		if a.owner != owner {
			panic(fmt.Sprintf("storage: key prefix %q is allocated to %s, not %s", prefix, a.owner, owner))
		}
		key := func(k K) []byte {
			if suffix == nil {
				return []byte(prefix)
			}
			return append([]byte(prefix), suffix(k)...)
		}
		return Table[K, V]{name: name, db: a.db, key: key, encode: encode, decode: decode}
	}
	panic(fmt.Sprintf("storage: key prefix %q of %s is not allocated", prefix, owner))
}

// A BoundTable reads and writes a table in its database.
type BoundTable[K, V any] struct {
	t Table[K, V]
	r tableReader
	w tableWriter
}

// Bind returns table t in its database of dbm.
func Bind[K, V any](dbm DBManager, t Table[K, V]) BoundTable[K, V] {
	d := dbAs(t.db, dbm.getDatabase(t.db))
	return BoundTable[K, V]{t: t, r: d, w: d}
}

// Get returns the value under k. ok is false if there is none; an empty value
// counts as none. Stored bytes that do not decode give an error for which
// IsDecodeError is true.
func (b BoundTable[K, V]) Get(k K) (v V, ok bool, err error) { return read(b.r, b.t, k) }

// Has reports whether there is a value under k.
func (b BoundTable[K, V]) Has(k K) (bool, error) { return has(b.r, b.t, k) }

// Put stores v under k.
func (b BoundTable[K, V]) Put(k K, v V) error { return write(b.w, b.t, k, v) }

// Delete removes the value under k.
func (b BoundTable[K, V]) Delete(k K) error { return del(b.w, b.t, k) }

// With returns the table writing to w, a batch of its database, instead.
func (b BoundTable[K, V]) With(w KeyValueWriter) BoundTable[K, V] {
	b.w = batchWriter(b.t.db, w)
	return b
}

var errValueLength = errors.New("unexpected value length")

// The functions below encode the values of the tables into their stored bytes
// and decode them back.

// rawBytes stores bytes as they are.
func rawBytes(b []byte) ([]byte, error) { return b, nil }

func encodeHash(h common.Hash) ([]byte, error)       { return h.Bytes(), nil }
func decodeHash(b []byte) (common.Hash, error)       { return common.BytesToHash(b), nil }
func encodeAddress(a common.Address) ([]byte, error) { return a.Bytes(), nil }
func decodeAddress(b []byte) (common.Address, error) { return common.BytesToAddress(b), nil }
func encodeString(s string) ([]byte, error)          { return []byte(s), nil }
func decodeString(b []byte) (string, error)          { return string(b), nil }

// decodeExactHash reads only values of exactly the hash length.
func decodeExactHash(b []byte) (common.Hash, error) {
	if len(b) != common.HashLength {
		return common.Hash{}, errValueLength
	}
	return common.BytesToHash(b), nil
}

// encodeBigUint64 stores a uint64 as big.Int bytes, without leading zeros.
func encodeBigUint64(n uint64) ([]byte, error) { return new(big.Int).SetUint64(n).Bytes(), nil }
func decodeBigUint64(b []byte) (uint64, error) { return new(big.Int).SetBytes(b).Uint64(), nil }

// EncodeUint64BE stores a uint64 as 8 bytes, big endian.
func EncodeUint64BE(n uint64) ([]byte, error) { return common.Int64ToByteBigEndian(n), nil }

// DecodeUint64BE reads a uint64 stored by EncodeUint64BE; a value of another
// length does not decode.
func DecodeUint64BE(b []byte) (uint64, error) {
	if len(b) != 8 {
		return 0, errValueLength
	}
	return binary.BigEndian.Uint64(b), nil
}

func encodeReceipt(r *types.Receipt) ([]byte, error) {
	return rlp.EncodeToBytes((*types.ReceiptForStorage)(r))
}

func decodeReceipt(b []byte) (*types.Receipt, error) {
	r := new(types.ReceiptForStorage)
	if err := rlp.Decode(bytes.NewReader(b), r); err != nil {
		return nil, err
	}
	return (*types.Receipt)(r), nil
}

// encodeReceipts stores the receipts of a block as the RLP list of their
// storage form.
func encodeReceipts(receipts types.Receipts) ([]byte, error) {
	stored := make([]*types.ReceiptForStorage, len(receipts))
	for i, r := range receipts {
		stored[i] = (*types.ReceiptForStorage)(r)
	}
	return rlp.EncodeToBytes(stored)
}

func decodeReceipts(b []byte) (types.Receipts, error) {
	var stored []*types.ReceiptForStorage
	if err := rlp.DecodeBytes(b, &stored); err != nil {
		return nil, err
	}
	receipts := make(types.Receipts, len(stored))
	for i, r := range stored {
		receipts[i] = (*types.Receipt)(r)
	}
	return receipts, nil
}

// encodeFlag stores a flag, whose presence is the value, as the given bytes.
func encodeFlag(stored []byte) func(struct{}) ([]byte, error) {
	return func(struct{}) ([]byte, error) { return stored, nil }
}

func decodeFlag([]byte) (struct{}, error) { return struct{}{}, nil }

func encodeRLP[V any](v V) ([]byte, error) { return rlp.EncodeToBytes(v) }

func decodeRLP[V any](b []byte) (V, error) {
	var v V
	err := rlp.DecodeBytes(b, &v)
	return v, err
}

// decodeRLPPtr decodes into a new V.
func decodeRLPPtr[V any](b []byte) (*V, error) {
	v := new(V)
	if err := rlp.Decode(bytes.NewReader(b), v); err != nil {
		return nil, err
	}
	return v, nil
}

func encodeJSON[V any](v V) ([]byte, error) { return json.Marshal(v) }

// decodeJSONPtr decodes into a new V.
func decodeJSONPtr[V any](b []byte) (*V, error) {
	v := new(V)
	if err := json.Unmarshal(b, v); err != nil {
		return nil, err
	}
	return v, nil
}
