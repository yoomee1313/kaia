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

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/rlp"
)

// A Table is one type of stored value: V under keys made from K, in the
// database of one entry type. A table holds no database: the caller passes the
// database, or a batch of it, on each use. The tables of storage are declared
// in schema.go next to their keys; owners outside storage declare theirs with
// NewTable.
type Table[K, V any] struct {
	name   string
	db     DBEntryType
	key    func(K) []byte
	encode func(V) ([]byte, error)
	decode func([]byte) (V, error)
}

// errDecode marks the errors of Get for stored bytes that do not decode.
var errDecode = errors.New("stored value does not decode")

// IsDecodeError reports whether err, from reading a table, is from stored bytes
// that do not decode, as opposed to a database error.
func IsDecodeError(err error) bool { return errors.Is(err, errDecode) }

// NewTable declares a table of owner whose keys are prefix followed by
// suffix(k); a nil suffix makes a table of one value under the prefix alone.
// It panics unless prefix is allocated to owner in allocations; the table is in
// the database of the allocation.
func NewTable[K, V any](owner, name, prefix string, suffix func(K) []byte,
	encode func(V) ([]byte, error), decode func([]byte) (V, error),
) Table[K, V] {
	a := allocated(owner, prefix)
	key := func(k K) []byte {
		if suffix == nil {
			return []byte(prefix)
		}
		return append([]byte(prefix), suffix(k)...)
	}
	return Table[K, V]{name: name, db: a.db, key: key, encode: encode, decode: decode}
}

// Get returns the value under k in db. ok is false if there is none; an empty
// value counts as none. Stored bytes that do not decode give an error for which
// IsDecodeError is true.
func (t Table[K, V]) Get(db Database, k K) (v V, ok bool, err error) {
	raw, err := db.Get(t.key(k))
	if errors.Is(err, dataNotFoundErr) || (err == nil && len(raw) == 0) {
		return v, false, nil
	}
	if err != nil {
		return v, false, err
	}
	if v, err = t.decode(raw); err != nil {
		return v, false, fmt.Errorf("%s: %w: %w", t.name, errDecode, err)
	}
	return v, true, nil
}

// Has reports whether db has a value under k.
func (t Table[K, V]) Has(db Database, k K) (bool, error) {
	return db.Has(t.key(k))
}

// Put stores v under k in w, the database of the table or a batch of it.
func (t Table[K, V]) Put(w KeyValueWriter, k K, v V) error {
	raw, err := t.encode(v)
	if err != nil {
		return fmt.Errorf("%s: %w", t.name, err)
	}
	return w.Put(t.key(k), raw)
}

// Delete removes the value under k in w, the database of the table or a batch
// of it.
func (t Table[K, V]) Delete(w KeyValueWriter, k K) error {
	return w.Delete(t.key(k))
}

// GetRaw returns the stored bytes under k in db without decoding them, with the
// error of a database Get.
func (t Table[K, V]) GetRaw(db Database, k K) ([]byte, error) {
	return db.Get(t.key(k))
}

// PutRaw stores bytes already encoded in the format of the table under k in w.
func (t Table[K, V]) PutRaw(w KeyValueWriter, k K, raw []byte) error {
	return w.Put(t.key(k), raw)
}

// found turns a Get result into the result of a database Get: the not-found
// error when there is no value.
func found[V any](v V, ok bool, err error) (V, error) {
	if err == nil && !ok {
		err = dataNotFoundErr
	}
	return v, err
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
