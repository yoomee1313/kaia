// Modifications Copyright 2024 The Kaia Authors
// Modifications Copyright 2018 The klaytn Authors
// Copyright 2018 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.
//
// This file is derived from core/rawdb/schema.go (2018/06/04).
// Modified and improved for the klaytn development.
// Modified and improved for the Kaia development.

package database

import (
	"bytes"
	"encoding/binary"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/hexutil"
	"github.com/rcrowley/go-metrics"
)

// The fields below define the low level database schema prefixing.
var (
	// snapshotJournalKey tracks the in-memory diff layers across restarts.
	snapshotJournalKey = []byte("SnapshotJournal")

	// SnapshotGeneratorKey tracks the snapshot generation marker across restarts.
	SnapshotGeneratorKey = []byte("SnapshotGenerator")

	// snapshotDisabledKey flags that the snapshot should not be maintained due to initial sync.
	snapshotDisabledKey = []byte("SnapshotDisabled")

	// snapshotRecoveryKey tracks the snapshot recovery marker across restarts.
	snapshotRecoveryKey = []byte("SnapshotRecovery")

	// snapshotSyncStatusKey tracks the snapshot sync status across restarts.
	snapshotSyncStatusKey = []byte("SnapshotSyncStatus")

	// snapshotRootKey tracks the hash of the last snapshot.
	snapshotRootKey = []byte("SnapshotRoot")

	// Data item prefixes (use single byte to avoid mixing data types, avoid `i`, used for indexes).
	SnapshotAccountPrefix = []byte("a") // SnapshotAccountPrefix + account hash -> account trie value
	SnapshotStoragePrefix = []byte("o") // SnapshotStoragePrefix + account hash + storage hash -> storage trie value
	codePrefix            = []byte("c") // codePrefix + code hash -> contract code

	preimagePrefix = []byte("secure-key-") // preimagePrefix + hash -> preimage

	pruningEnabledKey        = []byte("PruningEnabled")
	pruningMarkPrefix        = []byte("Pruning-")                                // KIP-111 pruning markings
	pruningMarkValue         = []byte{0x01}                                      // A nonempty value to store a pruning mark
	pruningMarkKeyLen        = len(pruningMarkPrefix) + 8 + common.ExtHashLength // prefix + num (uint64) + node hash
	lastPrunedBlockNumberKey = []byte("lastPrunedBlockNumber")

	preimageCounter    = metrics.NewRegisteredCounter("db/preimage/total", nil)
	preimageHitCounter = metrics.NewRegisteredCounter("db/preimage/hits", nil)

	databaseDirPrefix  = []byte("databaseDirectory")
	migrationStatusKey = []byte("migrationStatus")
)

// AccountSnapshotKey = SnapshotAccountPrefix + hash
func AccountSnapshotKey(hash common.Hash) []byte {
	return append(SnapshotAccountPrefix, hash.Bytes()...)
}

// StorageSnapshotKey = SnapshotStoragePrefix + account hash + storage hash
func StorageSnapshotKey(accountHash, storageHash common.Hash) []byte {
	return append(append(SnapshotStoragePrefix, accountHash.Bytes()...), storageHash.Bytes()...)
}

// StorageSnapshotsKey = SnapshotStoragePrefix + account hash + storage hash
func StorageSnapshotsKey(accountHash common.Hash) []byte {
	return append(SnapshotStoragePrefix, accountHash.Bytes()...)
}

// preimageKey = preimagePrefix + hash
func preimageKey(hash common.Hash) []byte {
	return append(preimagePrefix, hash.Bytes()...)
}

// CodeKey = codePrefix + hash
func CodeKey(hash common.Hash) []byte {
	return append(codePrefix, hash.Bytes()...)
}

// IsCodeKey reports whether the given byte slice is the key of contract code,
// if so return the raw code hash as well.
func IsCodeKey(key []byte) (bool, []byte) {
	if bytes.HasPrefix(key, codePrefix) && len(key) == common.HashLength+len(codePrefix) {
		return true, key[len(codePrefix):]
	}
	return false, nil
}

// TrieNodeKey = if Legacy, hash32. Otherwise, exthash
func TrieNodeKey(hash common.ExtHash) []byte {
	if hash.IsZeroExtended() {
		return hash.Unextend().Bytes()
	} else {
		return hash.Bytes()
	}
}

type PruningMark struct {
	Number uint64
	Hash   common.ExtHash
}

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
