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

package statedb

import (
	"encoding/binary"
	"fmt"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/hexutil"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/rcrowley/go-metrics"
)

var (
	preimageCounter    = metrics.NewRegisteredCounter("db/preimage/total", nil)
	preimageHitCounter = metrics.NewRegisteredCounter("db/preimage/hits", nil)

	// pruningEnabledValue is a nonempty value to store the live pruning flag.
	pruningEnabledValue = []byte("42")
	// pruningMarkValue is a nonempty value to store a pruning mark.
	pruningMarkValue = []byte{0x01}
)

// table is a table of the state: a database.Table, or a migratedTable during the
// state trie migration.
type table interface {
	database.KeyValueWriter
	Get(key []byte) ([]byte, error)
	Has(key []byte) (bool, error)
	NewBatch() database.Batch
	NewIterator(prefix, start []byte) database.Iterator
}

// tableIDs are the tables of the state. A Database opens no other table.
var tableIDs = []database.TableID{
	database.TrieNodes,
	database.Codes,
	database.LegacyCodes,
	database.Preimages,
	database.PruningEnabled,
	database.PruningMarks,
	database.LastPrunedBlock,
}

func openTables(diskDB database.DBManager) map[database.TableID]table {
	tables := make(map[database.TableID]table, len(tableIDs))
	for _, id := range tableIDs {
		tables[id] = stateTable(diskDB, id)
	}
	return tables
}

// table returns table id, which must be in tableIDs.
func (db *Database) table(id database.TableID) table {
	t, ok := db.tables[id]
	if !ok {
		panic(fmt.Sprintf("statedb: table %d is not a table of the state", id))
	}
	return t
}

// The state trie migration copies the live state trie into the migrating
// tables. Meanwhile the state tables are written to both and read from the
// migrating tables first; at the end the migrating tables replace the state
// tables.
var migratingOf = map[database.TableID]database.TableID{
	database.TrieNodes:   database.MigratingTrieNodes,
	database.Codes:       database.MigratingCodes,
	database.LegacyCodes: database.MigratingLegacyCodes,
	database.Preimages:   database.MigratingPreimages,
}

// stateTable returns table id of the state, which follows the state trie
// migration. The other tables are returned as they are.
func stateTable(db database.DBManager, id database.TableID) table {
	next, ok := migratingOf[id]
	if !ok {
		return db.Table(id)
	}
	return &migratedTable{m: migrationOf(db), cur: db.Table(id), next: db.Table(next)}
}

// migratedTable is a state table during the state trie migration: writes go to
// both tables and reads try the migrating one first.
type migratedTable struct {
	m         *migration
	cur, next *database.Table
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
	return &migratedBatch{batchPair[database.Batch]{t.cur.NewBatch(), t.next.NewBatch()}}
}

// NewIterator iterates over the current table, which has all the keys.
func (t *migratedTable) NewIterator(prefix, start []byte) database.Iterator {
	return t.cur.NewIterator(prefix, start)
}

// batchPair is a batch of the state tables and a batch of the migrating
// tables, written together.
type batchPair[B interface {
	ValueSize() int
	Write() error
	Reset()
	Release()
}] struct {
	cur, next B
}

// ValueSize is the larger size, to write both batches when either exceeds the
// limit.
func (b *batchPair[B]) ValueSize() int { return max(b.cur.ValueSize(), b.next.ValueSize()) }

func (b *batchPair[B]) Write() error {
	_, err := database.WriteBatchesParallel(b.cur, b.next)
	return err
}

func (b *batchPair[B]) Reset() {
	b.cur.Reset()
	b.next.Reset()
}

func (b *batchPair[B]) Release() {
	b.cur.Release()
	b.next.Release()
}

// migratedBatch writes a batch of a state table to both tables.
type migratedBatch struct {
	batchPair[database.Batch]
}

func (b *migratedBatch) Put(key, value []byte) error {
	return (&bothWriter{b.cur, b.next}).Put(key, value)
}

func (b *migratedBatch) Delete(key []byte) error {
	return (&bothWriter{b.cur, b.next}).Delete(key)
}

// migratedTablesBatch writes a batch of state tables to both directories.
type migratedTablesBatch struct {
	batchPair[database.TablesBatch]
}

func (b *migratedTablesBatch) Table(id database.TableID) database.KeyValueWriter {
	return &bothWriter{cur: b.cur.Table(id), next: b.next.Table(migratingOf[id])}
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

// TrieNodeKey is the key of a trie node: the hash for a zero-extended (legacy)
// hash, otherwise the extended hash.
func TrieNodeKey(hash common.ExtHash) []byte {
	if hash.IsZeroExtended() {
		return hash.Unextend().Bytes()
	}
	return hash.Bytes()
}

// pruningMark marks a trie node to prune at a block number.
type pruningMark struct {
	Number uint64
	Hash   common.ExtHash
}

// pruningMarkKey is the key of a pruning mark: number (uint64 big endian) +
// hash. The number comes first to sort the marks by block number, so that a
// range of block numbers can be iterated.
func pruningMarkKey(mark pruningMark) []byte {
	return append(common.Int64ToByteBigEndian(mark.Number), mark.Hash.Bytes()...)
}

func parsePruningMarkKey(key []byte) pruningMark {
	if len(key) != 8+common.ExtHashLength {
		logger.Crit("Invalid pruningMarkKey", "key", hexutil.Encode(key))
	}
	return pruningMark{
		Number: binary.BigEndian.Uint64(key[:8]),
		Hash:   common.BytesToExtHash(key[8:]),
	}
}

// readTrieNode returns the not-found error of the database if there is no node.
func readTrieNode(t table, hash common.ExtHash) ([]byte, error) {
	val, err := t.Get(TrieNodeKey(hash))
	if err != nil && !database.IsNotFound(err) {
		// TODO-Kaia-Database Need to be properly handled
		logger.Error("Unexpected error while reading cached trie node", "err", err)
	}
	return val, err
}

func writeTrieNode(w database.KeyValueWriter, hash common.ExtHash, node []byte) {
	if err := w.Put(TrieNodeKey(hash), node); err != nil {
		logger.Crit("Failed to store trie node", "err", err)
	}
}

// getValue returns nil if there is no value or it is empty.
func getValue(t table, key []byte) []byte {
	data, _ := t.Get(key)
	if len(data) == 0 {
		return nil
	}
	return data
}

// readCode returns the contract code of the code hash. It tries the legacy
// key first, since most of the code is found with it.
//
// TODO-Kaia-Snapsync change the order when we forcibly upgrade the code scheme with snapshot.
func (db *Database) readCode(hash common.Hash) []byte {
	if data := getValue(db.table(database.LegacyCodes), hash.Bytes()); data != nil {
		return data
	}
	return db.readCodeWithPrefix(hash)
}

// readCodeWithPrefix returns the contract code of the code hash, with the
// current key only.
func (db *Database) readCodeWithPrefix(hash common.Hash) []byte {
	return getValue(db.table(database.Codes), hash.Bytes())
}

// HasCodeWithPrefix reports whether the contract code of the code hash is
// stored with the current key.
func (db *Database) HasCodeWithPrefix(hash common.Hash) bool {
	ok, _ := db.table(database.Codes).Has(hash.Bytes())
	return ok
}

func (db *Database) writeCode(hash common.Hash, code []byte) {
	writeCode(db.table(database.Codes), hash, code)
}

func writeCode(w database.KeyValueWriter, hash common.Hash, code []byte) {
	if err := w.Put(hash.Bytes(), code); err != nil {
		logger.Crit("Failed to store contract code", "err", err)
	}
}

// DeleteCode deletes the contract code of the code hash from the code cache
// and disk.
func (db *Database) DeleteCode(hash common.Hash) {
	db.code.get().codes.DeleteCode(hash)
	if err := db.table(database.Codes).Delete(hash.Bytes()); err != nil {
		logger.Crit("Failed to delete contract code", "err", err)
	}
}

// HasTrieNode reports whether the trie node is stored by its plain hash, as the
// roots of the account tries and all nodes without live pruning are.
func (db *Database) HasTrieNode(hash common.Hash) (bool, error) {
	val, err := readTrieNode(db.table(database.TrieNodes), hash.ExtendZero())
	if len(val) == 0 || err != nil {
		return false, err
	}
	return true, nil
}

// ReadPreimage returns the preimage of the hash.
func (db *Database) ReadPreimage(hash common.Hash) []byte {
	return getValue(db.table(database.Preimages), hash.Bytes())
}

// writePreimages writes the preimages. number is the current block number, for
// the log only.
func (db *Database) writePreimages(number uint64, entries map[common.Hash][]byte) {
	defer db.holdWrites()()
	writePreimages(db.table(database.Preimages), number, entries)
}

func writePreimages(t table, number uint64, entries map[common.Hash][]byte) {
	batch := t.NewBatch()
	defer batch.Release()
	for hash, preimage := range entries {
		if err := batch.Put(hash.Bytes(), preimage); err != nil {
			logger.Crit("Failed to store trie preimage", "err", err)
		}
		if _, err := database.WriteBatchesOverThreshold(batch); err != nil {
			logger.Crit("Failed to store trie preimage", "err", err)
		}
	}
	if err := batch.Write(); err != nil {
		logger.Crit("Failed to batch write trie preimage", "err", err, "blockNumber", number)
	}
	preimageCounter.Inc(int64(len(entries)))
	preimageHitCounter.Inc(int64(len(entries)))
}

// readPruningEnabled reports whether the live pruning is enabled.
func (db *Database) readPruningEnabled() bool {
	ok, _ := db.table(database.PruningEnabled).Has(nil)
	return ok
}

// writePruningEnabled enables the live pruning.
func (db *Database) writePruningEnabled() {
	if err := db.table(database.PruningEnabled).Put(nil, pruningEnabledValue); err != nil {
		logger.Crit("Failed to store pruning enabled flag", "err", err)
	}
}

func writePruningMarks(t table, marks []pruningMark) {
	batch := t.NewBatch()
	defer batch.Release()
	for _, mark := range marks {
		if err := batch.Put(pruningMarkKey(mark), pruningMarkValue); err != nil {
			logger.Crit("Failed to store trie pruning mark", "err", err)
		}
		if _, err := database.WriteBatchesOverThreshold(batch); err != nil {
			logger.Crit("Failed to store trie pruning mark", "err", err)
		}
	}
	if err := batch.Write(); err != nil {
		logger.Crit("Failed to batch write pruning mark", "err", err)
	}
}

// readPruningMarks returns the pruning marks in the block number range
// [startNumber, endNumber). endNumber 0 means no end.
func (db *Database) readPruningMarks(startNumber, endNumber uint64) []pruningMark {
	it := db.table(database.PruningMarks).NewIterator(nil, pruningMarkKey(pruningMark{startNumber, common.ExtHash{}}))
	defer it.Release()

	var marks []pruningMark
	for it.Next() {
		mark := parsePruningMarkKey(it.Key())
		if endNumber != 0 && mark.Number >= endNumber {
			break
		}
		marks = append(marks, mark)
	}
	return marks
}

// deletePruningMarks deletes the pruning marks. It does not delete the trie
// nodes; pruneTrieNodes does.
func (db *Database) deletePruningMarks(marks []pruningMark) {
	batch := db.table(database.PruningMarks).NewBatch()
	defer batch.Release()
	for _, mark := range marks {
		if err := batch.Delete(pruningMarkKey(mark)); err != nil {
			logger.Crit("Failed to delete trie pruning mark", "err", err)
		}
		if _, err := database.WriteBatchesOverThreshold(batch); err != nil {
			logger.Crit("Failed to delete trie pruning mark", "err", err)
		}
	}
	if err := batch.Write(); err != nil {
		logger.Crit("Failed to batch delete pruning mark", "err", err)
	}
}

// pruneTrieNodes deletes the trie nodes of the pruning marks.
func (db *Database) pruneTrieNodes(marks []pruningMark) {
	batch := db.table(database.TrieNodes).NewBatch()
	defer batch.Release()
	for _, mark := range marks {
		if err := batch.Delete(TrieNodeKey(mark.Hash)); err != nil {
			logger.Crit("Failed to prune trie node", "err", err)
		}
		if _, err := database.WriteBatchesOverThreshold(batch); err != nil {
			logger.Crit("Failed to prune trie node", "err", err)
		}
	}
	if err := batch.Write(); err != nil {
		logger.Crit("Failed to batch prune trie node", "err", err)
	}
}

// WriteLastPrunedBlockNumber stores the number of the last pruned block.
func (db *Database) WriteLastPrunedBlockNumber(blockNumber uint64) {
	if err := db.table(database.LastPrunedBlock).Put(nil, common.Int64ToByteLittleEndian(blockNumber)); err != nil {
		logger.Crit("Failed to store the last pruned block number", "err", err)
	}
}

// ReadLastPrunedBlockNumber returns the number of the last pruned block, or
// the not-found error of the database if there is none.
func (db *Database) ReadLastPrunedBlockNumber() (uint64, error) {
	lastPruned, err := db.table(database.LastPrunedBlock).Get(nil)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(lastPruned), nil
}

// NewBatch returns a batch of the state trie tables, for the trie nodes and
// codes written at once.
func (db *Database) NewBatch() database.TablesBatch {
	nodes := db.table(database.TrieNodes).(*migratedTable)
	codes := db.table(database.Codes).(*migratedTable)

	db.migration.mu.RLock()
	defer db.migration.mu.RUnlock()
	cur := database.NewTablesBatch(nodes.cur, codes.cur)
	if !db.migration.on {
		return cur
	}
	return &migratedTablesBatch{batchPair[database.TablesBatch]{cur, database.NewTablesBatch(nodes.next, codes.next)}}
}

// PutCodeToBatch puts the contract code into a batch of NewBatch.
func (db *Database) PutCodeToBatch(batch database.TablesBatch, hash common.Hash, code []byte) {
	writeCode(batch.Table(database.Codes), hash, code)
}

// ReadTrieNode returns the trie node of the hash, or the not-found error of
// the database if there is none.
func (db *Database) ReadTrieNode(hash common.ExtHash) ([]byte, error) {
	return readTrieNode(db.table(database.TrieNodes), hash)
}

// WriteTrieNode stores the trie node of the hash.
func (db *Database) WriteTrieNode(hash common.ExtHash, node []byte) {
	writeTrieNode(db.table(database.TrieNodes), hash, node)
}

// DeleteTrieNode deletes the trie node of the hash. It is used only for
// testing.
func (db *Database) DeleteTrieNode(hash common.ExtHash) {
	if err := db.table(database.TrieNodes).Delete(TrieNodeKey(hash)); err != nil {
		logger.Crit("Failed to delete trie node", "err", err)
	}
}
