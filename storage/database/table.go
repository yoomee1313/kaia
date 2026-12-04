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
	"errors"
	"fmt"
	"strings"
)

// A TableID names one table: one type of stored data. Callers read and write a
// table by its TableID and the variable part of the key; storage knows the rest
// from the row of the table in tables. The tables of storage are unexported;
// those of owners outside storage are exported.
type TableID uint16

const (
	// Chain
	headers TableID = iota
	canonicalHashes
	totalBlockScores
	bodies
	receipts

	// State

	// Index
	headerNumbers
	txLookups
	senderTxHashes
	bloomBits
	validSections
	sectionHeads

	// Metadata
	headHeaderHash
	headBlockHash
	headBlockBackupHash
	headFastBlockHash
	headFastBlockBackupHash
	fastTrieProgress
	databaseVersion
	databaseDirs
	migrationStatus
	migrationOldDBPath
	chainConfigs
	badBlocks

	// Service chain

	// Owners outside storage
	ChaindatafetcherCheckpoint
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
	ChildChainTxHashes
	LastIndexedBlock
	AnchoredBlock
	ReceiptsFromParentChain
	HandleTxHashes
	ParentOperatorFeePayer
	ChildOperatorFeePayer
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

	tableIDSize // the number of tables; keep last
)

// A keyLayout is the form of the variable part of the keys of a table.
type keyLayout uint8

const (
	layoutRaw        keyLayout = iota // any bytes
	layoutFixed                       // none: the table holds one value
	layoutNumber                      // block number, uint64 big endian
	layoutNumberHash                  // block number, uint64 big endian, then block hash
	layoutHash                        // a hash
)

// size returns the length of the variable part, or -1 if any length fits.
func (l keyLayout) size() int {
	switch l {
	case layoutFixed:
		return 0
	case layoutNumber:
		return 8
	case layoutNumberHash:
		return 8 + 32
	case layoutHash:
		return 32
	}
	return -1
}

// A table is the row of one table: where and under which keys its data is
// stored. The stored key is prefix + key + suffix, where key is the variable
// part given by the caller.
type table struct {
	name   string
	owner  string
	db     DBEntryType // directory
	prefix string
	suffix string
	layout keyLayout
}

// tables holds the row of every table. A row is never removed: a table no longer
// used keeps its row so that its keys stay reserved.
var tables = [tableIDSize]table{
	headers:          {"header", "storage", headerDB, string(headerPrefix), "", layoutNumberHash},
	canonicalHashes:  {"canonical hash", "storage", headerDB, string(headerPrefix), string(headerHashSuffix), layoutNumber},
	totalBlockScores: {"total blockscore", "storage", MiscDB, string(headerPrefix), string(headerTDSuffix), layoutNumberHash},
	bodies:           {"body", "storage", BodyDB, string(blockBodyPrefix), "", layoutNumberHash},
	receipts:         {"receipts", "storage", ReceiptsDB, string(blockReceiptsPrefix), "", layoutNumberHash},

	headerNumbers:  {"hash to number", "storage", headerDB, string(headerNumberPrefix), "", layoutHash},
	txLookups:      {"tx lookup", "storage", TxLookUpEntryDB, string(txLookupPrefix), "", layoutHash},
	senderTxHashes: {"sender tx hash", "storage", MiscDB, string(senderTxHashToTxHashPrefix), "", layoutHash},
	bloomBits:      {"bloom bits", "storage", MiscDB, string(bloomBitsPrefix), "", layoutRaw},
	validSections:  {"bloom valid sections", "storage", MiscDB, string(validSectionKey), "", layoutFixed},
	sectionHeads:   {"bloom section head", "storage", MiscDB, string(sectionHeadKeyPrefix), "", layoutRaw},

	headHeaderHash:          {"head header", "storage", headerDB, string(headHeaderKey), "", layoutFixed},
	headBlockHash:           {"head block", "storage", headerDB, string(headBlockKey), "", layoutFixed},
	headBlockBackupHash:     {"head block backup", "storage", headerDB, string(headBlockBackupKey), "", layoutFixed},
	headFastBlockHash:       {"head fast block", "storage", headerDB, string(headFastBlockKey), "", layoutFixed},
	headFastBlockBackupHash: {"head fast block backup", "storage", headerDB, string(headFastBlockBackupKey), "", layoutFixed},
	fastTrieProgress:        {"fast sync trie progress", "storage", MiscDB, string(fastTrieProgressKey), "", layoutFixed},
	databaseVersion:         {"database version", "storage", MiscDB, string(databaseVerisionKey), "", layoutFixed},
	databaseDirs:            {"database directory", "storage", MiscDB, string(databaseDirPrefix), "", layoutRaw},
	migrationStatus:         {"state trie migration", "storage", MiscDB, string(migrationStatusKey), "", layoutFixed},
	migrationOldDBPath:      {"old state trie path", "storage", MiscDB, string(migrationOldDBPathKey), "", layoutFixed},
	chainConfigs:            {"chain config", "storage", MiscDB, string(configPrefix), "", layoutHash},
	badBlocks:               {"bad blocks", "storage", MiscDB, string(badBlockKey), "", layoutFixed},

	ChaindatafetcherCheckpoint:    {"chaindatafetcher checkpoint", "datasync/chaindatafetcher", MiscDB, "chaindatafetcherCheckpoint", "", layoutFixed},
	SupplyCheckpoints:             {"supply checkpoint", "kaiax/supply", MiscDB, "supplyCheckpoint", "", layoutNumber},
	LastSupplyCheckpointNumber:    {"last supply checkpoint number", "kaiax/supply", MiscDB, "lastSupplyCheckpointNumber", "", layoutFixed},
	SupplyBlobFeeFixupDone:        {"supply blob fee fixup done", "kaiax/supply", MiscDB, "supplyBlobFeeFixupDone", "", layoutFixed},
	StakingInfos:                  {"staking info", "kaiax/staking", MiscDB, "stakingInfo", "", layoutRaw},
	VrankCheckpoints:              {"vrank checkpoint", "kaiax/vrank", MiscDB, "vrankCheckpoint", "", layoutNumber},
	VrankLastCheckpoint:           {"vrank last checkpoint", "kaiax/vrank", MiscDB, "vrankLastCheckpoint", "", layoutFixed},
	ValsetVoteBlockNums:           {"validator vote block numbers", "kaiax/valset", MiscDB, "validatorVoteBlockNums", "", layoutFixed},
	LowestScannedValidatorVoteNum: {"lowest scanned validator vote number", "kaiax/valset", MiscDB, "lowestScannedValidatorVoteNum", "", layoutFixed},
	Councils:                      {"council", "kaiax/valset", MiscDB, "council", "", layoutRaw},
	IstanbulSnapshots:             {"istanbul snapshot (legacy)", "kaiax/valset", MiscDB, "snapshot", "", layoutHash},
	GovVoteDataBlockNums:          {"governance vote block numbers", "kaiax/gov/headergov", MiscDB, "governanceVoteDataBlockNums", "", layoutFixed},
	GovDataBlockNums:              {"governance data block numbers", "kaiax/gov/headergov", MiscDB, "governanceDataBlockNums", "", layoutFixed},
	LowestVoteScannedEpochIdx:     {"lowest vote scanned epoch index", "kaiax/gov/headergov", MiscDB, "governanceLowestVoteScannedEpochIdx", "", layoutFixed},
	Governances:                   {"governance (legacy)", "kaiax/gov/headergov", MiscDB, "governance", "", layoutRaw},
	GovernanceIdxHistory:          {"governance index (legacy)", "kaiax/gov/headergov", MiscDB, "governanceIdxHistory", "", layoutFixed},
	GovernanceState:               {"governance state (legacy)", "kaiax/gov/headergov", MiscDB, "governanceState", "", layoutFixed},
	ChildChainTxHashes:            {"anchoring tx", "node/sc", bridgeServiceDB, "ccTxHash", "", layoutHash},
	LastIndexedBlock:              {"last indexed block", "node/sc", bridgeServiceDB, "LastIndexedBlockKey", "", layoutFixed},
	AnchoredBlock:                 {"last anchored block", "node/sc", bridgeServiceDB, "LastServiceChainTxReceipt", "", layoutFixed},
	ReceiptsFromParentChain:       {"receipt from parent chain", "node/sc", bridgeServiceDB, "receiptFromParentChain", "", layoutHash},
	HandleTxHashes:                {"handle value transfer tx", "node/sc", bridgeServiceDB, "vt-tx-hash-key-", "", layoutHash},
	ParentOperatorFeePayer:        {"parent operator fee payer", "node/sc", bridgeServiceDB, "parentOperatorFeePayer", "", layoutFixed},
	ChildOperatorFeePayer:         {"child operator fee payer", "node/sc", bridgeServiceDB, "childOperatorFeePayer", "", layoutFixed},
	AccountSnapshots:              {"account snapshot", "snapshot", SnapshotDB, "a", "", layoutHash},
	StorageSnapshots:              {"storage snapshot", "snapshot", SnapshotDB, "o", "", layoutRaw},
	SnapshotRoot:                  {"snapshot root", "snapshot", SnapshotDB, "SnapshotRoot", "", layoutFixed},
	SnapshotJournal:               {"snapshot journal", "snapshot", SnapshotDB, "SnapshotJournal", "", layoutFixed},
	SnapshotGenerator:             {"snapshot generator", "snapshot", SnapshotDB, "SnapshotGenerator", "", layoutFixed},
	SnapshotDisabled:              {"snapshot disabled", "snapshot", SnapshotDB, "SnapshotDisabled", "", layoutFixed},
	SnapshotRecovery:              {"snapshot recovery", "snapshot", SnapshotDB, "SnapshotRecovery", "", layoutFixed},
	SnapshotSyncStatus:            {"snapshot sync status", "snapshot", SnapshotDB, "SnapshotSyncStatus", "", layoutFixed},
	TrieNodes:                     {"trie node", "storage/statedb", StateTrieDB, "", "", layoutRaw},
	Codes:                         {"contract code", "storage/statedb", StateTrieDB, "c", "", layoutHash},
	LegacyCodes:                   {"contract code (legacy key)", "storage/statedb", StateTrieDB, "", "", layoutHash},
	Preimages:                     {"preimage", "storage/statedb", StateTrieDB, "secure-key-", "", layoutHash},
	PruningEnabled:                {"live pruning", "storage/statedb", MiscDB, "PruningEnabled", "", layoutFixed},
	PruningMarks:                  {"pruning mark", "storage/statedb", MiscDB, "Pruning-", "", layoutRaw},
	LastPrunedBlock:               {"last pruned block", "storage/statedb", MiscDB, "lastPrunedBlockNumber", "", layoutFixed},
	MerkleProofNodes:              {"merkle proof node", "storage/statedb", MiscDB, "", "", layoutRaw},
}

// unprefixed are the tables stored without a prefix, from before prefixes were
// used. They are left out of the overlap check.
var unprefixed = []TableID{TrieNodes, LegacyCodes, MerkleProofNodes}

// knownOverlaps are the pairs of tables whose prefixes are equal or one starts
// with the other, kept from before the overlap check. Their keys differ in
// length or suffix.
var knownOverlaps = [][2]TableID{
	{headers, canonicalHashes},
	{headers, totalBlockScores},
	{canonicalHashes, totalBlockScores},
	{headBlockHash, headBlockBackupHash},
	{headFastBlockHash, headFastBlockBackupHash},
	{receipts, ReceiptsFromParentChain},
	{Codes, validSections},
	{Codes, ChildChainTxHashes},
	{Codes, ChildOperatorFeePayer},
	{Codes, ChaindatafetcherCheckpoint},
	{Codes, Councils},
	{txLookups, LastPrunedBlock},
	{txLookups, LastSupplyCheckpointNumber},
	{txLookups, LowestScannedValidatorVoteNum},
	{Governances, GovernanceIdxHistory},
	{Governances, GovernanceState},
	{Governances, GovVoteDataBlockNums},
	{Governances, GovDataBlockNums},
	{Governances, LowestVoteScannedEpochIdx},
}

func init() {
	if err := checkTables(tables[:], unprefixed, knownOverlaps); err != nil {
		panic(err)
	}
}

// checkTables returns an error if a row is not filled or two prefixes are equal
// or one starts with the other, except for the given tables and pairs. Prefixes
// of different directories are compared too, since the directories share one
// key space in a single DB.
func checkTables(rows []table, unprefixed []TableID, overlaps [][2]TableID) error {
	skip := make(map[TableID]bool)
	for _, id := range unprefixed {
		skip[id] = true
	}
	allowed := make(map[[2]TableID]bool)
	for _, p := range overlaps {
		allowed[p] = true
		allowed[[2]TableID{p[1], p[0]}] = true
	}
	for i, a := range rows {
		if a.name == "" || a.owner == "" {
			return fmt.Errorf("storage: table %d has no row", i)
		}
		if a.prefix == "" && !skip[TableID(i)] {
			return fmt.Errorf("storage: table %q has no prefix", a.name)
		}
	}
	for i, a := range rows {
		for j := i + 1; j < len(rows); j++ {
			b := rows[j]
			if skip[TableID(i)] || skip[TableID(j)] || allowed[[2]TableID{TableID(i), TableID(j)}] {
				continue
			}
			if strings.HasPrefix(a.prefix, b.prefix) || strings.HasPrefix(b.prefix, a.prefix) {
				return fmt.Errorf("storage: prefix %q of %s overlaps %q of %s", a.prefix, a.name, b.prefix, b.name)
			}
		}
	}
	return nil
}

// key returns the stored key of k, the variable part of a key of table id. It
// returns an error if k does not fit the key layout of the table.
func (id TableID) key(k []byte) ([]byte, error) {
	t := &tables[id]
	if n := t.layout.size(); n >= 0 && len(k) != n {
		return nil, fmt.Errorf("storage: key of %d bytes for %s, want %d", len(k), t.name, n)
	}
	key := make([]byte, 0, len(t.prefix)+len(k)+len(t.suffix))
	return append(append(append(key, t.prefix...), k...), t.suffix...), nil
}

// The functions below read and write table id in db, a database or a batch.
// The DBManager uses them with the database of the directory of the table;
// storage uses them directly with batches and the state trie migration
// database.

// getIn returns the value under k. ok is false if there is none; an empty value
// counts as none.
func getIn(db Database, id TableID, k []byte) (value []byte, ok bool, err error) {
	key, err := id.key(k)
	if err != nil {
		return nil, false, err
	}
	value, err = db.Get(key)
	if errors.Is(err, dataNotFoundErr) || (err == nil && len(value) == 0) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return value, true, nil
}

func hasIn(db Database, id TableID, k []byte) (bool, error) {
	key, err := id.key(k)
	if err != nil {
		return false, err
	}
	return db.Has(key)
}

func putIn(w KeyValueWriter, id TableID, k, value []byte) error {
	key, err := id.key(k)
	if err != nil {
		return err
	}
	return w.Put(key, value)
}

func deleteIn(w KeyValueWriter, id TableID, k []byte) error {
	key, err := id.key(k)
	if err != nil {
		return err
	}
	return w.Delete(key)
}

// found turns a Get result into the result of a database Get: the not-found
// error when there is no value.
func found(v []byte, ok bool, err error) ([]byte, error) {
	if err == nil && !ok {
		err = dataNotFoundErr
	}
	return v, err
}

// tableDB is the Database of one table, given by DBManager.Table. It looks up
// the directory of the table on each use.
type tableDB struct {
	dbm *databaseManager
	id  TableID
	io  func(TableID) (Database, func()) // tableIO or sourceIO of dbm
}

// Get returns the not-found error for a missing or empty value.
func (t *tableDB) Get(key []byte) ([]byte, error) {
	db, done := t.io(t.id)
	defer done()
	return found(getIn(db, t.id, key))
}

func (t *tableDB) Has(key []byte) (bool, error) {
	db, done := t.io(t.id)
	defer done()
	return hasIn(db, t.id, key)
}

func (t *tableDB) Put(key, value []byte) error {
	db, done := t.io(t.id)
	defer done()
	return putIn(db, t.id, key, value)
}

func (t *tableDB) Delete(key []byte) error {
	db, done := t.io(t.id)
	defer done()
	return deleteIn(db, t.id, key)
}

func (t *tableDB) NewBatch() Batch {
	db, done := t.io(t.id)
	defer done()
	return &tableBatch{db.NewBatch(), t.id}
}

// NewIterator iterates over the keys of the table that start with prefix,
// from prefix+start. Keys of other tables under the same prefix are skipped
// by key length and suffix; keys of the same length are not told apart, so it
// does not fit the unprefixed tables and the raw ones with an overlap.
func (t *tableDB) NewIterator(prefix, start []byte) Iterator {
	p := append([]byte(tables[t.id].prefix), prefix...)
	// The database being migrated from has all the keys.
	return &tableIterator{Iterator: t.dbm.dirDB(t.id).NewIterator(p, start), id: t.id}
}

// strip returns the variable part of a stored key of table id, and false if
// the key does not belong to the table.
func (id TableID) strip(key []byte) ([]byte, bool) {
	t := &tables[id]
	if !bytes.HasPrefix(key, []byte(t.prefix)) || !bytes.HasSuffix(key, []byte(t.suffix)) {
		return nil, false
	}
	k := key[len(t.prefix) : len(key)-len(t.suffix)]
	if n := t.layout.size(); n >= 0 && len(k) != n {
		return nil, false
	}
	return k, true
}

type tableBatch struct {
	Batch
	id TableID
}

func (b *tableBatch) Put(key, value []byte) error { return putIn(b.Batch, b.id, key, value) }
func (b *tableBatch) Delete(key []byte) error     { return deleteIn(b.Batch, b.id, key) }

// Replay replays the batch with the variable parts of the keys.
func (b *tableBatch) Replay(w KeyValueWriter) error {
	return b.Batch.Replay(&tableReplayer{w, b.id})
}

// migrationDB is the state trie directory during the state trie migration:
// writes go to the database being migrated from and the one being migrated to,
// and reads try the new one first.
type migrationDB struct {
	old, new Database
}

func (m *migrationDB) Get(key []byte) ([]byte, error) {
	v, err := m.new.Get(key)
	if err == nil && len(v) > 0 {
		return v, nil
	}
	if err != nil && !errors.Is(err, dataNotFoundErr) {
		// TODO-Kaia-Database Need to be properly handled
		logger.Error("Unexpected error while reading from the state migration database", "err", err)
	}
	return m.old.Get(key)
}

func (m *migrationDB) Has(key []byte) (bool, error) {
	if ok, _ := m.new.Has(key); ok {
		return true, nil
	}
	return m.old.Has(key)
}

func (m *migrationDB) Put(key, value []byte) error {
	if err := m.new.Put(key, value); err != nil {
		return err
	}
	return m.old.Put(key, value)
}

func (m *migrationDB) Delete(key []byte) error {
	if err := m.new.Delete(key); err != nil {
		return err
	}
	return m.old.Delete(key)
}

func (m *migrationDB) NewBatch() Batch {
	return NewStateTrieDBBatch([]Batch{m.old.NewBatch(), m.new.NewBatch()})
}

// NewIterator iterates over the database being migrated from, which has all
// the keys.
func (m *migrationDB) NewIterator(prefix, start []byte) Iterator {
	return m.old.NewIterator(prefix, start)
}

// tablesBatch is the TablesBatch of the tables of directory dir.
type tablesBatch struct {
	Batch
	dir DBEntryType
}

func (b *tablesBatch) Table(id TableID) KeyValueWriter {
	if tables[id].db != b.dir {
		panic(fmt.Sprintf("storage: %s is not in the directory of the batch", tables[id].name))
	}
	return &tableBatch{b.Batch, id}
}

type tableReplayer struct {
	w  KeyValueWriter
	id TableID
}

func (r *tableReplayer) Put(key, value []byte) error {
	k, _ := r.id.strip(key)
	return r.w.Put(k, value)
}

func (r *tableReplayer) Delete(key []byte) error {
	k, _ := r.id.strip(key)
	return r.w.Delete(k)
}

type tableIterator struct {
	Iterator
	id  TableID
	key []byte
}

func (it *tableIterator) Next() bool {
	for it.Iterator.Next() {
		if k, ok := it.id.strip(it.Iterator.Key()); ok {
			it.key = k
			return true
		}
	}
	it.key = nil
	return false
}

func (it *tableIterator) Key() []byte { return it.key }

// IsNotFound reports whether err is the error of a Get that found no value.
func IsNotFound(err error) bool { return errors.Is(err, dataNotFoundErr) }

// errDecode marks the errors of read for stored bytes that do not decode.
var errDecode = errors.New("stored value does not decode")

func isDecodeError(err error) bool { return errors.Is(err, errDecode) }
