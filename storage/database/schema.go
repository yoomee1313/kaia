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
	"fmt"
	"strings"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/hexutil"
	"github.com/rcrowley/go-metrics"
)

// A TableID names one table: one type of stored data. Callers read and write a
// table by its TableID and the variable part of the key; storage knows the rest
// from the row of the table in tables. The tables of storage are unexported;
// those of owners outside storage are exported.
type TableID uint16

const (
	databaseDirs TableID = iota
	migrationOldDBPath

	// Owners outside storage
	ChaindatafetcherCheckpoint
	ChildChainTxHashes
	LastIndexedBlock
	AnchoredBlock
	ReceiptsFromParentChain
	HandleTxHashes
	ParentOperatorFeePayer
	ChildOperatorFeePayer
	BloomBits
	FastTrieProgress

	SupplyCheckpoints
	LastSupplyCheckpointNumber
	SupplyBlobFeeFixupDone
	StakingInfos
	VrankCheckpoints
	VrankLastCheckpoint
	ValsetVoteBlockNums
	LowestScannedValidatorVoteNum
	Councils
	IstanbulSnapshots
	GovVoteDataBlockNums
	GovDataBlockNums
	LowestVoteScannedEpochIdx
	Governances
	GovernanceIdxHistory
	GovernanceState

	Headers
	CanonicalHashes
	TotalBlockScores
	Bodies
	Receipts
	HeaderNumbers
	TxLookups
	SenderTxHashes
	ValidSections
	SectionHeads
	HeadHeaderHash
	HeadBlockHash
	HeadBlockBackupHash
	HeadFastBlockHash
	HeadFastBlockBackupHash
	DatabaseVersion
	ChainConfigs
	BadBlocks

	tableIDSize // the number of tables; keep last
)

// A table is the row of one table: where and under which keys its data is
// stored. The stored key is prefix + key + suffix, where key is the variable
// part given by the caller.
type table struct {
	name   string
	owner  string
	dir    DBEntryType
	prefix string
	suffix string
}

// tables holds the row of every table. A row is never removed: a table no longer
// used keeps its row so that its keys stay reserved.
var tables = [tableIDSize]table{
	databaseDirs:       {"database directory", "storage", MiscDB, "databaseDirectory", ""},
	migrationOldDBPath: {"old state trie path", "storage", MiscDB, "migrationOldDBPath", ""},

	ChaindatafetcherCheckpoint: {"chaindatafetcher checkpoint", "datasync/chaindatafetcher", MiscDB, "chaindatafetcherCheckpoint", ""},
	ChildChainTxHashes:         {"anchoring tx", "node/sc", bridgeServiceDB, "ccTxHash", ""},
	LastIndexedBlock:           {"last indexed block", "node/sc", bridgeServiceDB, "LastIndexedBlockKey", ""},
	AnchoredBlock:              {"last anchored block", "node/sc", bridgeServiceDB, "LastServiceChainTxReceipt", ""},
	ReceiptsFromParentChain:    {"receipt from parent chain", "node/sc", bridgeServiceDB, "receiptFromParentChain", ""},
	HandleTxHashes:             {"handle value transfer tx", "node/sc", bridgeServiceDB, "vt-tx-hash-key-", ""},
	ParentOperatorFeePayer:     {"parent operator fee payer", "node/sc", bridgeServiceDB, "parentOperatorFeePayer", ""},
	ChildOperatorFeePayer:      {"child operator fee payer", "node/sc", bridgeServiceDB, "childOperatorFeePayer", ""},
	BloomBits:                  {"bloom bits", "node/cn", MiscDB, "B", ""},
	FastTrieProgress:           {"fast sync trie progress", "datasync/downloader", MiscDB, "TrieSync", ""},

	SupplyCheckpoints:             {"supply checkpoint", "kaiax/supply", MiscDB, "supplyCheckpoint", ""},
	LastSupplyCheckpointNumber:    {"last supply checkpoint number", "kaiax/supply", MiscDB, "lastSupplyCheckpointNumber", ""},
	SupplyBlobFeeFixupDone:        {"supply blob fee fixup done", "kaiax/supply", MiscDB, "supplyBlobFeeFixupDone", ""},
	StakingInfos:                  {"staking info", "kaiax/staking", MiscDB, "stakingInfo", ""},
	VrankCheckpoints:              {"vrank checkpoint", "kaiax/vrank", MiscDB, "vrankCheckpoint", ""},
	VrankLastCheckpoint:           {"vrank last checkpoint", "kaiax/vrank", MiscDB, "vrankLastCheckpoint", ""},
	ValsetVoteBlockNums:           {"validator vote block numbers", "kaiax/valset", MiscDB, "validatorVoteBlockNums", ""},
	LowestScannedValidatorVoteNum: {"lowest scanned validator vote number", "kaiax/valset", MiscDB, "lowestScannedValidatorVoteNum", ""},
	Councils:                      {"council", "kaiax/valset", MiscDB, "council", ""},
	IstanbulSnapshots:             {"istanbul snapshot (legacy)", "kaiax/valset", MiscDB, "snapshot", ""},
	GovVoteDataBlockNums:          {"governance vote block numbers", "kaiax/gov/headergov", MiscDB, "governanceVoteDataBlockNums", ""},
	GovDataBlockNums:              {"governance data block numbers", "kaiax/gov/headergov", MiscDB, "governanceDataBlockNums", ""},
	LowestVoteScannedEpochIdx:     {"lowest vote scanned epoch index", "kaiax/gov/headergov", MiscDB, "governanceLowestVoteScannedEpochIdx", ""},
	Governances:                   {"governance (legacy)", "kaiax/gov/headergov", MiscDB, "governance", ""},
	GovernanceIdxHistory:          {"governance index (legacy)", "kaiax/gov/headergov", MiscDB, "governanceIdxHistory", ""},
	GovernanceState:               {"governance state (legacy)", "kaiax/gov/headergov", MiscDB, "governanceState", ""},

	Headers:                 {"header", "blockchain", headerDB, "h", ""},
	CanonicalHashes:         {"canonical hash", "blockchain", headerDB, "h", "n"},
	TotalBlockScores:        {"total blockscore", "blockchain", MiscDB, "h", "t"},
	Bodies:                  {"body", "blockchain", BodyDB, "b", ""},
	Receipts:                {"receipts", "blockchain", ReceiptsDB, "r", ""},
	HeaderNumbers:           {"hash to number", "blockchain", headerDB, "H", ""},
	TxLookups:               {"tx lookup", "blockchain", TxLookUpEntryDB, "l", ""},
	SenderTxHashes:          {"sender tx hash", "blockchain", MiscDB, "SenderTxHash", ""},
	ValidSections:           {"bloom valid sections", "blockchain", MiscDB, "count", ""},
	SectionHeads:            {"bloom section head", "blockchain", MiscDB, "shead", ""},
	HeadHeaderHash:          {"head header", "blockchain", headerDB, "LastHeader", ""},
	HeadBlockHash:           {"head block", "blockchain", headerDB, "LastBlock", ""},
	HeadBlockBackupHash:     {"head block backup", "blockchain", headerDB, "LastBlockBackup", ""},
	HeadFastBlockHash:       {"head fast block", "blockchain", headerDB, "LastFast", ""},
	HeadFastBlockBackupHash: {"head fast block backup", "blockchain", headerDB, "LastFastBackup", ""},
	DatabaseVersion:         {"database version", "blockchain", MiscDB, "DatabaseVersion", ""},
	ChainConfigs:            {"chain config", "blockchain", MiscDB, "klay-config-", ""},
	BadBlocks:               {"bad blocks", "blockchain", MiscDB, "InvalidBlock", ""},
}

// knownOverlaps are the pairs of tables whose prefixes are equal or one starts
// with the other, kept from before the overlap check. Their keys differ in
// length or suffix.
var knownOverlaps = [][2]TableID{
	{Headers, CanonicalHashes},
	{Headers, TotalBlockScores},
	{CanonicalHashes, TotalBlockScores},
	{HeadBlockHash, HeadBlockBackupHash},
	{HeadFastBlockHash, HeadFastBlockBackupHash},
	{Receipts, ReceiptsFromParentChain},
	{TxLookups, LastSupplyCheckpointNumber},
	{TxLookups, LowestScannedValidatorVoteNum},
	{Governances, GovernanceIdxHistory},
	{Governances, GovernanceState},
	{Governances, GovVoteDataBlockNums},
	{Governances, GovDataBlockNums},
	{Governances, LowestVoteScannedEpochIdx},
}

func init() {
	if err := checkTables(tables[:], knownOverlaps); err != nil {
		panic(err)
	}
}

// checkTables returns an error if a row is not filled or two prefixes are equal
// or one starts with the other, except for the given pairs. Prefixes of
// different directories are compared too, since the directories share one key
// space in a single DB.
func checkTables(rows []table, overlaps [][2]TableID) error {
	allowed := make(map[[2]TableID]bool)
	for _, p := range overlaps {
		allowed[p] = true
		allowed[[2]TableID{p[1], p[0]}] = true
	}
	for i, a := range rows {
		if a.name == "" || a.owner == "" {
			return fmt.Errorf("storage: table %d has no row", i)
		}
	}
	for i, a := range rows {
		for j := i + 1; j < len(rows); j++ {
			b := rows[j]
			if allowed[[2]TableID{TableID(i), TableID(j)}] {
				continue
			}
			if strings.HasPrefix(a.prefix, b.prefix) || strings.HasPrefix(b.prefix, a.prefix) {
				return fmt.Errorf("storage: prefix %q of %s overlaps %q of %s", a.prefix, a.name, b.prefix, b.name)
			}
		}
	}
	return nil
}

func (id TableID) String() string { return tables[id].name }

// key returns the stored key of k, the variable part of a key of table id.
func (id TableID) key(k []byte) []byte {
	t := &tables[id]
	if t.prefix == "" && t.suffix == "" {
		return k
	}
	key := make([]byte, 0, len(t.prefix)+len(k)+len(t.suffix))
	return append(append(append(key, t.prefix...), k...), t.suffix...)
}

// strip returns the variable part of a stored key of table id, and false if
// the key does not belong to the table.
func (id TableID) strip(key []byte) ([]byte, bool) {
	t := &tables[id]
	if len(key) < len(t.prefix)+len(t.suffix) || !bytes.HasPrefix(key, []byte(t.prefix)) || !bytes.HasSuffix(key, []byte(t.suffix)) {
		return nil, false
	}
	return key[len(t.prefix) : len(key)-len(t.suffix)], true
}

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
