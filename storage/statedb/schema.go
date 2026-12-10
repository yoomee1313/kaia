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

// stateTables are the tables of the state, opened from the chain database.
// The state trie tables are in the state trie directory, which storage keeps
// in both databases during the state trie migration.
type stateTables struct {
	// nodes has the trie nodes, under TrieNodeKey.
	nodes database.Database
	// codes has the contract codes, under the code hash.
	codes database.Database
	// legacyCodes has the contract codes stored before codes, under the code
	// hash without a prefix.
	legacyCodes database.Database
	// preimages has the preimages of the secure trie keys, under the hash.
	preimages database.Database
	// pruningEnabled is set when the live pruning is enabled.
	pruningEnabled database.Database
	// pruningMarks has the trie nodes to prune, under pruningMarkKey.
	pruningMarks database.Database
	// lastPruned has the number of the last pruned block, in uint64 little
	// endian.
	lastPruned database.Database
	// merkleProofs has the nodes of a merkle proof, under TrieNodeKey.
	merkleProofs database.Database
}

func openTables(db database.Tables) stateTables {
	return stateTables{
		nodes:          stateTable(db, database.TrieNodes),
		codes:          stateTable(db, database.Codes),
		legacyCodes:    stateTable(db, database.LegacyCodes),
		preimages:      stateTable(db, database.Preimages),
		pruningEnabled: db.Table(database.PruningEnabled),
		pruningMarks:   db.Table(database.PruningMarks),
		lastPruned:     db.Table(database.LastPrunedBlock),
		merkleProofs:   db.Table(database.MerkleProofNodes),
	}
}

// TrieNodeKey is the key of a trie node: the hash for a zero-extended (legacy)
// hash, otherwise the extended hash.
func TrieNodeKey(hash common.ExtHash) []byte {
	if hash.IsZeroExtended() {
		return hash.Unextend().Bytes()
	}
	return hash.Bytes()
}

// PruningMark marks a trie node to prune at a block number.
type PruningMark struct {
	Number uint64
	Hash   common.ExtHash
}

// pruningMarkKey is the key of a pruning mark: number (uint64 big endian) +
// hash. The number comes first to sort the marks by block number, so that a
// range of block numbers can be iterated.
func pruningMarkKey(mark PruningMark) []byte {
	return append(common.Int64ToByteBigEndian(mark.Number), mark.Hash.Bytes()...)
}

func parsePruningMarkKey(key []byte) PruningMark {
	if len(key) != 8+common.ExtHashLength {
		logger.Crit("Invalid pruningMarkKey", "key", hexutil.Encode(key))
	}
	return PruningMark{
		Number: binary.BigEndian.Uint64(key[:8]),
		Hash:   common.BytesToExtHash(key[8:]),
	}
}

// readTrieNode returns the not-found error of the database if there is no node.
func readTrieNode(db database.Database, hash common.ExtHash) ([]byte, error) {
	val, err := db.Get(TrieNodeKey(hash))
	if err != nil && !database.IsNotFound(err) {
		// TODO-Kaia-Database Need to be properly handled
		logger.Error("Unexpected error while reading cached trie node", "err", err)
	}
	return val, err
}

func hasTrieNode(db database.Database, hash common.ExtHash) (bool, error) {
	val, err := readTrieNode(db, hash)
	if val == nil || err != nil {
		return false, err
	}
	return true, nil
}

func writeTrieNode(w database.KeyValueWriter, hash common.ExtHash, node []byte) {
	if err := w.Put(TrieNodeKey(hash), node); err != nil {
		logger.Crit("Failed to store trie node", "err", err)
	}
}

func getValue(db database.Database, key []byte) []byte {
	data, _ := db.Get(key)
	return data
}

func writeMerkleProof(w database.KeyValueWriter, key, value []byte) {
	if err := w.Put(key, value); err != nil {
		logger.Crit("Failed to write merkle proof", "err", err)
	}
}

// ReadCode returns the contract code of the code hash. It tries the legacy
// key first, since most of the code is found with it.
//
// TODO-Kaia-Snapsync change the order when we forcibly upgrade the code scheme with snapshot.
func (db *Database) ReadCode(hash common.Hash) []byte {
	if data := getValue(stateTable(db.diskDB, database.LegacyCodes), hash.Bytes()); data != nil {
		return data
	}
	return db.ReadCodeWithPrefix(hash)
}

// ReadCodeWithPrefix returns the contract code of the code hash, with the
// current key only.
func (db *Database) ReadCodeWithPrefix(hash common.Hash) []byte {
	return getValue(stateTable(db.diskDB, database.Codes), hash.Bytes())
}

// HasCodeWithPrefix reports whether the contract code of the code hash is
// stored with the current key.
func (db *Database) HasCodeWithPrefix(hash common.Hash) bool {
	return hasCodeWithPrefix(stateTable(db.diskDB, database.Codes), hash)
}

func hasCodeWithPrefix(db database.Database, hash common.Hash) bool {
	ok, _ := db.Has(hash.Bytes())
	return ok
}

func (db *Database) WriteCode(hash common.Hash, code []byte) {
	writeCode(stateTable(db.diskDB, database.Codes), hash, code)
}

func writeCode(w database.KeyValueWriter, hash common.Hash, code []byte) {
	if err := w.Put(hash.Bytes(), code); err != nil {
		logger.Crit("Failed to store contract code", "err", err)
	}
}

func (db *Database) DeleteCode(hash common.Hash) {
	if err := stateTable(db.diskDB, database.Codes).Delete(hash.Bytes()); err != nil {
		logger.Crit("Failed to delete contract code", "err", err)
	}
}

// HasTrieNode reports whether the trie node is stored.
func (db *Database) HasTrieNode(hash common.ExtHash) (bool, error) {
	return hasTrieNode(stateTable(db.diskDB, database.TrieNodes), hash)
}

// ReadPreimage returns the preimage of the hash.
func (db *Database) ReadPreimage(hash common.Hash) []byte {
	return getValue(stateTable(db.diskDB, database.Preimages), hash.Bytes())
}

// WritePreimages writes the preimages. number is the current block number, for
// the log only.
func (db *Database) WritePreimages(number uint64, entries map[common.Hash][]byte) {
	writePreimages(stateTable(db.diskDB, database.Preimages), number, entries)
}

func writePreimages(db database.Database, number uint64, entries map[common.Hash][]byte) {
	batch := db.NewBatch()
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

// ReadPruningEnabled reports whether the live pruning is enabled.
func (db *Database) ReadPruningEnabled() bool {
	return readPruningEnabled(db.diskDB.Table(database.PruningEnabled))
}

func readPruningEnabled(db database.Database) bool {
	ok, _ := db.Has(nil)
	return ok
}

// WritePruningEnabled enables the live pruning.
func (db *Database) WritePruningEnabled() {
	if err := db.diskDB.Table(database.PruningEnabled).Put(nil, pruningEnabledValue); err != nil {
		logger.Crit("Failed to store pruning enabled flag", "err", err)
	}
}

func writePruningMarks(db database.Database, marks []PruningMark) {
	batch := db.NewBatch()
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

// ReadPruningMarks returns the pruning marks in the block number range
// [startNumber, endNumber). endNumber 0 means no end.
func (db *Database) ReadPruningMarks(startNumber, endNumber uint64) []PruningMark {
	it := db.diskDB.Table(database.PruningMarks).NewIterator(nil, pruningMarkKey(PruningMark{startNumber, common.ExtHash{}}))
	defer it.Release()

	var marks []PruningMark
	for it.Next() {
		mark := parsePruningMarkKey(it.Key())
		if endNumber != 0 && mark.Number >= endNumber {
			break
		}
		marks = append(marks, mark)
	}
	return marks
}

// DeletePruningMarks deletes the pruning marks. It does not delete the trie
// nodes; PruneTrieNodes does.
func (db *Database) DeletePruningMarks(marks []PruningMark) {
	batch := db.diskDB.Table(database.PruningMarks).NewBatch()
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

// PruneTrieNodes deletes the trie nodes of the pruning marks.
func (db *Database) PruneTrieNodes(marks []PruningMark) {
	batch := stateTable(db.diskDB, database.TrieNodes).NewBatch()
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
	if err := db.diskDB.Table(database.LastPrunedBlock).Put(nil, common.Int64ToByteLittleEndian(blockNumber)); err != nil {
		logger.Crit("Failed to store the last pruned block number", "err", err)
	}
}

// ReadLastPrunedBlockNumber returns the number of the last pruned block, or
// the not-found error of the database if there is none.
func (db *Database) ReadLastPrunedBlockNumber() (uint64, error) {
	lastPruned, err := db.diskDB.Table(database.LastPrunedBlock).Get(nil)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(lastPruned), nil
}

// NewBatch returns a batch of the state trie tables, for the trie nodes and
// codes written at once.
func (db *Database) NewBatch() database.TablesBatch { return NewBatch(db.diskDB) }

// NewBatch returns a batch of the state trie tables of db, for the trie nodes
// and codes written at once.
func NewBatch(db database.Tables) database.TablesBatch {
	return stateTablesBatch(db, database.TrieNodes, database.Codes)
}

// PutTrieNodeToBatch puts the trie node into a batch of NewBatch.
func (db *Database) PutTrieNodeToBatch(batch database.TablesBatch, hash common.ExtHash, node []byte) {
	writeTrieNode(batch.Table(database.TrieNodes), hash, node)
}

// PutCodeToBatch puts the contract code into a batch of NewBatch.
func (db *Database) PutCodeToBatch(batch database.TablesBatch, hash common.Hash, code []byte) {
	writeCode(batch.Table(database.Codes), hash, code)
}

// ProofDB reads and writes merkle proofs in a database.
type ProofDB struct {
	nodes, proofs database.Database
}

// NewProofDB returns the ProofDB of db. The proof nodes are written as merkle
// proof nodes and read as trie nodes, which are the same keys in a memory
// database.
func NewProofDB(db database.Tables) *ProofDB {
	return &ProofDB{nodes: stateTable(db, database.TrieNodes), proofs: db.Table(database.MerkleProofNodes)}
}

func (p *ProofDB) WriteMerkleProof(key, value []byte) { writeMerkleProof(p.proofs, key, value) }

func (p *ProofDB) ReadTrieNode(hash common.ExtHash) ([]byte, error) {
	return readTrieNode(p.nodes, hash)
}

// ReadTrieNode returns the trie node of the hash, or the not-found error of
// the database if there is none.
func (db *Database) ReadTrieNode(hash common.ExtHash) ([]byte, error) {
	return readTrieNode(stateTable(db.diskDB, database.TrieNodes), hash)
}

// WriteTrieNode stores the trie node of the hash.
func (db *Database) WriteTrieNode(hash common.ExtHash, node []byte) {
	writeTrieNode(stateTable(db.diskDB, database.TrieNodes), hash, node)
}

// DeleteTrieNode deletes the trie node of the hash. It is used only for
// testing.
func (db *Database) DeleteTrieNode(hash common.ExtHash) {
	if err := stateTable(db.diskDB, database.TrieNodes).Delete(TrieNodeKey(hash)); err != nil {
		logger.Crit("Failed to delete trie node", "err", err)
	}
}
