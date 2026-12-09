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
	"bytes"
	"encoding/binary"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/hexutil"
	"github.com/kaiachain/kaia/storage/database"
)

func putTrieNodeToBatch(db database.DBManager, batch database.Batch, hash common.ExtHash, node []byte) {
	if err := batch.Put(TrieNodeKey(hash), node); err != nil {
		logger.Crit("Failed to store trie node", "err", err)
	}
}

// deleteTrieNode deletes a trie node having a specific hash. It is used only for testing.
func deleteTrieNode(db database.DBManager, hash common.ExtHash) {
	if err := db.Table(database.StateTrieDB).Delete(TrieNodeKey(hash)); err != nil {
		logger.Crit("Failed to delete trie node", "err", err)
	}
}

// readPruningEnabled reads if the live pruning flag is stored in database.
func readPruningEnabled(db database.DBManager) bool {
	ok, _ := db.Table(database.MiscDB).Has(pruningEnabledKey)
	return ok
}

// writePruningEnabled writes the live pruning flag to the database.
func writePruningEnabled(db database.DBManager) {
	if err := db.Table(database.MiscDB).Put(pruningEnabledKey, []byte("42")); err != nil {
		logger.Crit("Failed to store pruning enabled flag", "err", err)
	}
}

// deletePruningEnabled deletes the live pruning flag. It is used only for testing.
func deletePruningEnabled(db database.DBManager) {
	if err := db.Table(database.MiscDB).Delete(pruningEnabledKey); err != nil {
		logger.Crit("Failed to remove pruning enabled flag", "err", err)
	}
}

// writePruningMarks writes the provided set of pruning marks to the database.
func writePruningMarks(db database.DBManager, marks []PruningMark) {
	batch := db.NewBatch(database.MiscDB)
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

// readPruningMarks reads the pruning marks in the block number range [startNumber, endNumber).
func readPruningMarks(db database.DBManager, startNumber, endNumber uint64) []PruningMark {
	prefix := pruningMarkPrefix
	startKey := pruningMarkKey(PruningMark{Number: startNumber, Hash: common.ExtHash{}})
	it := db.Table(database.MiscDB).NewIterator(prefix, startKey[len(prefix):])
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

// deletePruningMarks deletes the provided set of pruning marks from the database.
// Note that trie nodes are not deleted by this function. To prune trie nodes, use
// the PruneTrieNodes or DeleteTrieNode functions.
func deletePruningMarks(db database.DBManager, marks []PruningMark) {
	batch := db.NewBatch(database.MiscDB)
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

// pruneTrieNodes deletes the trie nodes according to the provided set of pruning marks.
func pruneTrieNodes(db database.DBManager, marks []PruningMark) {
	batch := NewBatch(db)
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

// writeLastPrunedBlockNumber records a block number of the most recent pruning block
func writeLastPrunedBlockNumber(db database.DBManager, blockNumber uint64) {
	if err := db.Table(database.MiscDB).Put(lastPrunedBlockNumberKey, common.Int64ToByteLittleEndian(blockNumber)); err != nil {
		logger.Crit("Failed to store the last pruned block number", "err", err)
	}
}

// readLastPrunedBlockNumber reads a block number of the most recent pruning block
func readLastPrunedBlockNumber(db database.DBManager) (uint64, error) {
	lastPruned, err := db.Table(database.MiscDB).Get(lastPrunedBlockNumberKey)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(lastPruned), nil
}

var pruningEnabledKey = []byte("PruningEnabled")

var pruningMarkPrefix = []byte("Pruning-") // KIP-111 pruning markings

var pruningMarkValue = []byte{0x01} // A nonempty value to store a pruning mark

var pruningMarkKeyLen = len(pruningMarkPrefix) + 8 + common.ExtHashLength // prefix + num (uint64) + node hash

var lastPrunedBlockNumberKey = []byte("lastPrunedBlockNumber")

// TriePruningMarkKey = prefix + number + hash
// Block number comes first to sort the entries by block numbers.
// Later we can iterate through the marks and extract any given block number range.
func pruningMarkKey(mark PruningMark) []byte {
	bNumber := make([]byte, 8)
	binary.BigEndian.PutUint64(bNumber, mark.Number)
	bHash := mark.Hash.Bytes()
	return append(append(pruningMarkPrefix, bNumber...), bHash...)
}

func parsePruningMarkKey(key []byte) PruningMark {
	if len(key) != pruningMarkKeyLen {
		logger.Crit("Invalid pruningMarkKey", "key", hexutil.Encode(key))
	}
	prefixLen := len(pruningMarkPrefix)
	bNumber := key[prefixLen : prefixLen+8]
	bHash := key[prefixLen+8:]
	return PruningMark{
		Number: binary.BigEndian.Uint64(bNumber),
		Hash:   common.BytesToExtHash(bHash),
	}
}

// codePrefix + code hash -> contract code, in the StateTrieDB. The legacy
// scheme has the code under the code hash itself.
var codePrefix = []byte("c")

// codeKey = codePrefix + hash
func codeKey(hash common.Hash) []byte {
	return append(codePrefix, hash.Bytes()...)
}

// isCodeKey reports whether the given byte slice is the key of contract code,
// if so return the raw code hash as well.
func isCodeKey(key []byte) (bool, []byte) {
	if bytes.HasPrefix(key, codePrefix) && len(key) == common.HashLength+len(codePrefix) {
		return true, key[len(codePrefix):]
	}
	return false, nil
}

// PruningMark marks a trie node to be pruned once the block of Number is
// beyond the pruning retention.
type PruningMark struct {
	Number uint64
	Hash   common.ExtHash
}
