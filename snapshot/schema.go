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

package snapshot

import (
	"encoding/binary"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
)

// allTables are the tables of the snapshot. They are in one directory, so a
// Batch writes them at once.
var allTables = []database.TableID{
	database.AccountSnapshots,
	database.StorageSnapshots,
	database.SnapshotRoot,
	database.SnapshotJournal,
	database.SnapshotGenerator,
	database.SnapshotDisabled,
	database.SnapshotRecovery,
	database.SnapshotSyncStatus,
}

// snapTables are the tables of the snapshot, opened from the chain database.
type snapTables struct {
	// accounts has the snapshot entry of an account trie leaf, under the
	// account hash.
	accounts database.Database
	// storages has the snapshot entry of a storage trie leaf, under the
	// account hash and the storage hash.
	storages database.Database
	// root has the root of the block whose state is in the persisted
	// snapshot.
	root database.Database
	// journal has the in-memory diff layers saved at shutdown.
	journal database.Database
	// generator has the snapshot generation marker.
	generator database.Database
	// disabled is set while the snapshot is not maintained during the
	// initial sync.
	disabled database.Database
	// recovery has the block number of the last persisted snapshot layer.
	recovery database.Database
	// syncStatus has the snap sync status saved at shutdown.
	syncStatus database.Database
}

func openTables(db database.Tables) snapTables {
	return snapTables{
		accounts:   db.Table(database.AccountSnapshots),
		storages:   db.Table(database.StorageSnapshots),
		root:       db.Table(database.SnapshotRoot),
		journal:    db.Table(database.SnapshotJournal),
		generator:  db.Table(database.SnapshotGenerator),
		disabled:   db.Table(database.SnapshotDisabled),
		recovery:   db.Table(database.SnapshotRecovery),
		syncStatus: db.Table(database.SnapshotSyncStatus),
	}
}

// disabledValue is a nonempty value to store the snapshot disabled flag.
var disabledValue = []byte("42")

func storageKey(accountHash, storageHash common.Hash) []byte {
	return append(accountHash.Bytes(), storageHash.Bytes()...)
}

// get returns the value of key, or nil if there is none.
func get(db database.Database, key []byte) []byte {
	data, _ := db.Get(key)
	return data
}

func put(w database.KeyValueWriter, key, value []byte, what string) {
	if err := w.Put(key, value); err != nil {
		logger.Crit("Failed to store "+what, "err", err)
	}
}

func del(w database.KeyValueWriter, key []byte, what string) {
	if err := w.Delete(key); err != nil {
		logger.Crit("Failed to remove "+what, "err", err)
	}
}

func readAccountSnapshot(db database.Database, hash common.Hash) []byte {
	return get(db, hash.Bytes())
}

func writeAccountSnapshot(w database.KeyValueWriter, hash common.Hash, entry []byte) {
	put(w, hash.Bytes(), entry, "account snapshot")
}

func deleteAccountSnapshot(w database.KeyValueWriter, hash common.Hash) {
	del(w, hash.Bytes(), "account snapshot")
}

func readStorageSnapshot(db database.Database, accountHash, storageHash common.Hash) []byte {
	return get(db, storageKey(accountHash, storageHash))
}

func writeStorageSnapshot(w database.KeyValueWriter, accountHash, storageHash common.Hash, entry []byte) {
	put(w, storageKey(accountHash, storageHash), entry, "storage snapshot")
}

func deleteStorageSnapshot(w database.KeyValueWriter, accountHash, storageHash common.Hash) {
	del(w, storageKey(accountHash, storageHash), "storage snapshot")
}

// readRoot returns the zero hash if there is no root.
func readRoot(db database.Database) common.Hash {
	data := get(db, nil)
	if len(data) != common.HashLength {
		return common.Hash{}
	}
	return common.BytesToHash(data)
}

func writeRoot(w database.KeyValueWriter, root common.Hash) {
	put(w, nil, root.Bytes(), "snapshot root")
}
func deleteRoot(w database.KeyValueWriter) { del(w, nil, "snapshot root") }

func readJournal(db database.Database) []byte { return get(db, nil) }
func writeJournal(w database.KeyValueWriter, journal []byte) {
	put(w, nil, journal, "snapshot journal")
}
func deleteJournal(w database.KeyValueWriter) { del(w, nil, "snapshot journal") }

func readGenerator(db database.Database) []byte { return get(db, nil) }
func writeGenerator(w database.KeyValueWriter, generator []byte) {
	put(w, nil, generator, "snapshot generator")
}
func deleteGenerator(w database.KeyValueWriter) { del(w, nil, "snapshot generator") }

func readDisabled(db database.Database) bool {
	disabled, _ := db.Has(nil)
	return disabled
}
func writeDisabled(w database.KeyValueWriter)  { put(w, nil, disabledValue, "snapshot disabled flag") }
func deleteDisabled(w database.KeyValueWriter) { del(w, nil, "snapshot disabled flag") }

// readRecoveryNumber returns nil if there is no number.
func readRecoveryNumber(db database.Database) *uint64 {
	data := get(db, nil)
	if len(data) != 8 {
		return nil
	}
	number := binary.BigEndian.Uint64(data)
	return &number
}

func writeRecoveryNumber(w database.KeyValueWriter, number uint64) {
	put(w, nil, common.Int64ToByteBigEndian(number), "snapshot recovery number")
}
func deleteRecoveryNumber(w database.KeyValueWriter) { del(w, nil, "snapshot recovery number") }

// ReadRoot returns the root of the block whose state is in the persisted
// snapshot, or the zero hash if there is none.
func ReadRoot(db database.Tables) common.Hash { return readRoot(openTables(db).root) }

// ReadRecoveryNumber returns the block number of the last persisted snapshot
// layer, or nil if there is none.
func ReadRecoveryNumber(db database.Tables) *uint64 {
	return readRecoveryNumber(openTables(db).recovery)
}

// WriteRecoveryNumber stores the block number of the last persisted snapshot
// layer.
func WriteRecoveryNumber(db database.Tables, number uint64) {
	writeRecoveryNumber(openTables(db).recovery, number)
}

// ReadSyncStatus returns the snap sync status saved at shutdown.
func ReadSyncStatus(db database.Tables) []byte { return get(openTables(db).syncStatus, nil) }

// WriteSyncStatus stores the snap sync status to save at shutdown.
func WriteSyncStatus(db database.Tables, status []byte) {
	put(openTables(db).syncStatus, nil, status, "snapshot sync status")
}

// Batch writes the snapshot tables at once.
type Batch struct {
	database.TablesBatch
}

// NewBatch returns a batch of the snapshot tables.
func NewBatch(db database.Tables) *Batch {
	return &Batch{db.NewTablesBatch(allTables...)}
}

func (b *Batch) WriteAccountSnapshot(hash common.Hash, entry []byte) {
	writeAccountSnapshot(b.Table(database.AccountSnapshots), hash, entry)
}

func (b *Batch) DeleteAccountSnapshot(hash common.Hash) {
	deleteAccountSnapshot(b.Table(database.AccountSnapshots), hash)
}

func (b *Batch) WriteStorageSnapshot(accountHash, storageHash common.Hash, entry []byte) {
	writeStorageSnapshot(b.Table(database.StorageSnapshots), accountHash, storageHash, entry)
}

func (b *Batch) DeleteStorageSnapshot(accountHash, storageHash common.Hash) {
	deleteStorageSnapshot(b.Table(database.StorageSnapshots), accountHash, storageHash)
}

func (b *Batch) WriteSnapshotRoot(root common.Hash) { writeRoot(b.Table(database.SnapshotRoot), root) }
func (b *Batch) DeleteSnapshotRoot()                { deleteRoot(b.Table(database.SnapshotRoot)) }
func (b *Batch) DeleteSnapshotJournal()             { deleteJournal(b.Table(database.SnapshotJournal)) }
func (b *Batch) DeleteSnapshotGenerator()           { deleteGenerator(b.Table(database.SnapshotGenerator)) }
func (b *Batch) WriteSnapshotDisabled()             { writeDisabled(b.Table(database.SnapshotDisabled)) }
func (b *Batch) DeleteSnapshotRecoveryNumber() {
	deleteRecoveryNumber(b.Table(database.SnapshotRecovery))
}
