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
	"fmt"
	"strings"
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
	FrozenBloomSections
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

	AccountSnapshots
	StorageSnapshots
	SnapshotRoot
	SnapshotJournal
	SnapshotGenerator
	SnapshotDisabled
	SnapshotRecovery
	SnapshotSyncStatus

	TrieNodes
	Codes
	LegacyCodes
	Preimages
	PruningEnabled
	PruningMarks
	LastPrunedBlock
	MerkleProofNodes
	StateTrieMigration
	MigratingTrieNodes
	MigratingCodes
	MigratingLegacyCodes
	MigratingPreimages
	PruningMarkDir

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
	ChainFreezerDir
	FrozenCompacted
	SlimTxLookups

	BALs
	BALReads
	BALRange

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
	FrozenBloomSections:        {"frozen bloom sections", "node/cn", MiscDB, "FrozenBloomSections", ""},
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

	AccountSnapshots:   {"account snapshot", "snapshot", SnapshotDB, "a", ""},
	StorageSnapshots:   {"storage snapshot", "snapshot", SnapshotDB, "o", ""},
	SnapshotRoot:       {"snapshot root", "snapshot", SnapshotDB, "SnapshotRoot", ""},
	SnapshotJournal:    {"snapshot journal", "snapshot", SnapshotDB, "SnapshotJournal", ""},
	SnapshotGenerator:  {"snapshot generator", "snapshot", SnapshotDB, "SnapshotGenerator", ""},
	SnapshotDisabled:   {"snapshot disabled", "snapshot", SnapshotDB, "SnapshotDisabled", ""},
	SnapshotRecovery:   {"snapshot recovery", "snapshot", SnapshotDB, "SnapshotRecovery", ""},
	SnapshotSyncStatus: {"snapshot sync status", "node/cn/snap", SnapshotDB, "SnapshotSyncStatus", ""},

	TrieNodes:            {"trie node", "storage/statedb", StateTrieDB, "", ""},
	Codes:                {"contract code", "storage/statedb", StateTrieDB, "c", ""},
	LegacyCodes:          {"contract code (legacy key)", "storage/statedb", StateTrieDB, "", ""},
	Preimages:            {"preimage", "storage/statedb", StateTrieDB, "secure-key-", ""},
	PruningEnabled:       {"live pruning", "storage/statedb", MiscDB, "PruningEnabled", ""},
	PruningMarks:         {"pruning mark", "storage/statedb", MiscDB, "Pruning-", ""},
	LastPrunedBlock:      {"last pruned block", "storage/statedb", MiscDB, "lastPrunedBlockNumber", ""},
	MerkleProofNodes:     {"merkle proof node", "storage/statedb", MiscDB, "", ""},
	StateTrieMigration:   {"state trie migration", "storage/statedb", MiscDB, "migrationStatus", ""},
	MigratingTrieNodes:   {"trie node (migrating)", "storage/statedb", StateTrieMigrationDB, "", ""},
	MigratingCodes:       {"contract code (migrating)", "storage/statedb", StateTrieMigrationDB, "c", ""},
	MigratingLegacyCodes: {"contract code, legacy key (migrating)", "storage/statedb", StateTrieMigrationDB, "", ""},
	MigratingPreimages:   {"preimage (migrating)", "storage/statedb", StateTrieMigrationDB, "secure-key-", ""},
	PruningMarkDir:       {"pruning mark freezer directory", "storage/statedb", MiscDB, "PruningMarkDir", ""},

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
	ChainFreezerDir:         {"chain freezer directory", "blockchain", MiscDB, "AncientDir", ""},
	FrozenCompacted:         {"first frozen block not compacted", "blockchain", MiscDB, "FrozenCompacted", ""},
	SlimTxLookups:           {"tx lookups slimmed up to", "blockchain", MiscDB, "SlimTxLookups", ""},

	BALs:     {"block access list", "blockchain/state", BALDB, "j", ""},
	BALReads: {"block access list reads", "blockchain/state", BALDB, "J", ""},
	BALRange: {"stored block access lists", "blockchain/state", BALDB, "AccessListRange", ""},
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
	{Codes, ValidSections},
	{Codes, ChildChainTxHashes},
	{Codes, ChildOperatorFeePayer},
	{Codes, ChaindatafetcherCheckpoint},
	{Codes, Councils},
	{TxLookups, LastPrunedBlock},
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
// or one starts with the other, except for the given pairs. The tables without
// a prefix, from before prefixes were used, are left out. Prefixes of different
// directories are compared too, since the directories share one key space in a
// single DB.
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
			if a.prefix == "" || b.prefix == "" || allowed[[2]TableID{TableID(i), TableID(j)}] {
				continue
			}
			// The tables of the state trie migration directory mirror those of
			// the state trie directory, which a single DB does not migrate.
			if a.dir == StateTrieMigrationDB || b.dir == StateTrieMigrationDB {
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
