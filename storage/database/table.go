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
	"slices"
	"strings"
)

// A TableID names one table: one type of stored data. The tables of storage are
// unexported; those of owners outside storage are exported.
type TableID uint16

const (
	// storage
	databaseDirs TableID = iota
	migrationOldDBPath

	// datasync/chaindatafetcher
	ChaindatafetcherCheckpoint

	// datasync/downloader
	FastTrieProgress

	// node/cn
	BloomBits

	// node/sc
	ChildChainTxHashes
	LastIndexedBlock
	AnchoredBlock
	ReceiptsFromParentChain
	HandleTxHashes
	ParentOperatorFeePayer
	ChildOperatorFeePayer

	// kaiax/gov/headergov
	GovVoteDataBlockNums
	GovDataBlockNums
	LowestVoteScannedEpochIdx
	Governances
	GovernanceIdxHistory
	GovernanceState

	// kaiax/staking
	StakingInfos

	// kaiax/supply
	SupplyCheckpoints
	LastSupplyCheckpointNumber
	SupplyBlobFeeFixupDone

	// kaiax/valset
	ValsetVoteBlockNums
	LowestScannedValidatorVoteNum
	Councils
	IstanbulSnapshots

	// kaiax/vrank
	VrankCheckpoints
	VrankLastCheckpoint

	// blockchain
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

// A Table reads and writes one type of stored data. The stored key is prefix +
// key + suffix, where key is the variable part given by the caller.
type Table struct {
	name   string
	dir    DBEntryType
	prefix string
	suffix string
	db     Database // the database of dir; set by initTables
}

// tables holds every table, without its db. A table is never removed, even when
// no longer used, so that its keys stay reserved.
var tables = [tableIDSize]Table{
	databaseDirs:       {name: "database directory", dir: MiscDB, prefix: "databaseDirectory"},
	migrationOldDBPath: {name: "old state trie path", dir: MiscDB, prefix: "migrationOldDBPath"},

	ChaindatafetcherCheckpoint: {name: "chaindatafetcher checkpoint", dir: MiscDB, prefix: "chaindatafetcherCheckpoint"},

	FastTrieProgress: {name: "fast sync trie progress", dir: MiscDB, prefix: "TrieSync"},

	BloomBits: {name: "bloom bits", dir: MiscDB, prefix: "B"},

	ChildChainTxHashes:      {name: "anchoring tx", dir: bridgeServiceDB, prefix: "ccTxHash"},
	LastIndexedBlock:        {name: "last indexed block", dir: bridgeServiceDB, prefix: "LastIndexedBlockKey"},
	AnchoredBlock:           {name: "last anchored block", dir: bridgeServiceDB, prefix: "LastServiceChainTxReceipt"},
	ReceiptsFromParentChain: {name: "receipt from parent chain", dir: bridgeServiceDB, prefix: "receiptFromParentChain"},
	HandleTxHashes:          {name: "handle value transfer tx", dir: bridgeServiceDB, prefix: "vt-tx-hash-key-"},
	ParentOperatorFeePayer:  {name: "parent operator fee payer", dir: bridgeServiceDB, prefix: "parentOperatorFeePayer"},
	ChildOperatorFeePayer:   {name: "child operator fee payer", dir: bridgeServiceDB, prefix: "childOperatorFeePayer"},

	GovVoteDataBlockNums:      {name: "governance vote block numbers", dir: MiscDB, prefix: "governanceVoteDataBlockNums"},
	GovDataBlockNums:          {name: "governance data block numbers", dir: MiscDB, prefix: "governanceDataBlockNums"},
	LowestVoteScannedEpochIdx: {name: "lowest vote scanned epoch index", dir: MiscDB, prefix: "governanceLowestVoteScannedEpochIdx"},
	Governances:               {name: "governance (legacy)", dir: MiscDB, prefix: "governance"},
	GovernanceIdxHistory:      {name: "governance index (legacy)", dir: MiscDB, prefix: "governanceIdxHistory"},
	GovernanceState:           {name: "governance state (legacy)", dir: MiscDB, prefix: "governanceState"},

	StakingInfos: {name: "staking info", dir: MiscDB, prefix: "stakingInfo"},

	SupplyCheckpoints:          {name: "supply checkpoint", dir: MiscDB, prefix: "supplyCheckpoint"},
	LastSupplyCheckpointNumber: {name: "last supply checkpoint number", dir: MiscDB, prefix: "lastSupplyCheckpointNumber"},
	SupplyBlobFeeFixupDone:     {name: "supply blob fee fixup done", dir: MiscDB, prefix: "supplyBlobFeeFixupDone"},

	ValsetVoteBlockNums:           {name: "validator vote block numbers", dir: MiscDB, prefix: "validatorVoteBlockNums"},
	LowestScannedValidatorVoteNum: {name: "lowest scanned validator vote number", dir: MiscDB, prefix: "lowestScannedValidatorVoteNum"},
	Councils:                      {name: "council", dir: MiscDB, prefix: "council"},
	IstanbulSnapshots:             {name: "istanbul snapshot (legacy)", dir: MiscDB, prefix: "snapshot"},

	VrankCheckpoints:    {name: "vrank checkpoint", dir: MiscDB, prefix: "vrankCheckpoint"},
	VrankLastCheckpoint: {name: "vrank last checkpoint", dir: MiscDB, prefix: "vrankLastCheckpoint"},

	Headers:                 {name: "header", dir: headerDB, prefix: "h"},
	CanonicalHashes:         {name: "canonical hash", dir: headerDB, prefix: "h", suffix: "n"},
	TotalBlockScores:        {name: "total blockscore", dir: MiscDB, prefix: "h", suffix: "t"},
	Bodies:                  {name: "body", dir: BodyDB, prefix: "b"},
	Receipts:                {name: "receipts", dir: ReceiptsDB, prefix: "r"},
	HeaderNumbers:           {name: "hash to number", dir: headerDB, prefix: "H"},
	TxLookups:               {name: "tx lookup", dir: TxLookUpEntryDB, prefix: "l"},
	SenderTxHashes:          {name: "sender tx hash", dir: MiscDB, prefix: "SenderTxHash"},
	ValidSections:           {name: "bloom valid sections", dir: MiscDB, prefix: "count"},
	SectionHeads:            {name: "bloom section head", dir: MiscDB, prefix: "shead"},
	HeadHeaderHash:          {name: "head header", dir: headerDB, prefix: "LastHeader"},
	HeadBlockHash:           {name: "head block", dir: headerDB, prefix: "LastBlock"},
	HeadBlockBackupHash:     {name: "head block backup", dir: headerDB, prefix: "LastBlockBackup"},
	HeadFastBlockHash:       {name: "head fast block", dir: headerDB, prefix: "LastFast"},
	HeadFastBlockBackupHash: {name: "head fast block backup", dir: headerDB, prefix: "LastFastBackup"},
	DatabaseVersion:         {name: "database version", dir: MiscDB, prefix: "DatabaseVersion"},
	ChainConfigs:            {name: "chain config", dir: MiscDB, prefix: "klay-config-"},
	BadBlocks:               {name: "bad blocks", dir: MiscDB, prefix: "InvalidBlock"},
}

// knownOverlaps are the pairs of tables, the smaller id first, whose prefixes
// overlapped before the check below. Their keys differ in length or suffix.
var knownOverlaps = [][2]TableID{
	{GovVoteDataBlockNums, Governances},
	{GovDataBlockNums, Governances},
	{LowestVoteScannedEpochIdx, Governances},
	{Governances, GovernanceIdxHistory},
	{Governances, GovernanceState},
	{ReceiptsFromParentChain, Receipts},
	{LastSupplyCheckpointNumber, TxLookups},
	{LowestScannedValidatorVoteNum, TxLookups},
	{Headers, CanonicalHashes},
	{Headers, TotalBlockScores},
	{CanonicalHashes, TotalBlockScores},
	{HeadBlockHash, HeadBlockBackupHash},
	{HeadFastBlockHash, HeadFastBlockBackupHash},
}

// init panics if two prefixes are equal or one starts with the other, except for
// knownOverlaps, or if a table is missing in tables. Prefixes of different
// directories are compared too, since the directories share one key space in a
// single DB.
func init() {
	for i, a := range tables {
		for j := i + 1; j < len(tables); j++ {
			b := tables[j]
			if !strings.HasPrefix(a.prefix, b.prefix) && !strings.HasPrefix(b.prefix, a.prefix) {
				continue
			}
			if !slices.Contains(knownOverlaps, [2]TableID{TableID(i), TableID(j)}) {
				panic(fmt.Sprintf("storage: prefix %q of table %q overlaps %q of %q", a.prefix, a.name, b.prefix, b.name))
			}
		}
	}
}

func (t *Table) String() string { return t.name }

// key returns the stored key of k.
func (t *Table) key(k []byte) []byte {
	key := make([]byte, 0, len(t.prefix)+len(k)+len(t.suffix))
	return append(append(append(key, t.prefix...), k...), t.suffix...)
}

func (t *Table) Get(key []byte) ([]byte, error) { return t.db.Get(t.key(key)) }
func (t *Table) Has(key []byte) (bool, error)   { return t.db.Has(t.key(key)) }
func (t *Table) Put(key, value []byte) error    { return t.db.Put(t.key(key), value) }
func (t *Table) Delete(key []byte) error        { return t.db.Delete(t.key(key)) }
func (t *Table) NewBatch() Batch                { return &tableBatch{t.db.NewBatch(), t} }

// tableBatch is a batch of table t. It adds the prefix and suffix to the keys.
type tableBatch struct {
	Batch
	t *Table
}

func (b *tableBatch) Put(key, value []byte) error { return b.Batch.Put(b.t.key(key), value) }
func (b *tableBatch) Delete(key []byte) error     { return b.Batch.Delete(b.t.key(key)) }

// IsNotFound reports whether err is the error of a Get that found no value.
func IsNotFound(err error) bool { return errors.Is(err, dataNotFoundErr) }
