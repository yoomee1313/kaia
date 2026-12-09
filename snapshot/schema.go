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

// Keys of the snapshot tables, all in the SnapshotDB.
var (
	// snapshotJournalKey tracks the in-memory diff layers across restarts.
	snapshotJournalKey = []byte("SnapshotJournal")

	// snapshotGeneratorKey tracks the snapshot generation marker across restarts.
	snapshotGeneratorKey = []byte("SnapshotGenerator")

	// snapshotDisabledKey flags that the snapshot should not be maintained due to initial sync.
	snapshotDisabledKey = []byte("SnapshotDisabled")

	// snapshotRecoveryKey tracks the snapshot recovery marker across restarts.
	snapshotRecoveryKey = []byte("SnapshotRecovery")

	// snapshotRootKey tracks the hash of the last snapshot.
	snapshotRootKey = []byte("SnapshotRoot")

	snapshotAccountPrefix = []byte("a") // snapshotAccountPrefix + account hash -> account trie value
	snapshotStoragePrefix = []byte("o") // snapshotStoragePrefix + account hash + storage hash -> storage trie value
)

// accountSnapshotKey = snapshotAccountPrefix + hash
func accountSnapshotKey(hash common.Hash) []byte {
	return append(snapshotAccountPrefix, hash.Bytes()...)
}

// storageSnapshotKey = snapshotStoragePrefix + account hash + storage hash
func storageSnapshotKey(accountHash, storageHash common.Hash) []byte {
	return append(append(snapshotStoragePrefix, accountHash.Bytes()...), storageHash.Bytes()...)
}

// storageSnapshotsKey = snapshotStoragePrefix + account hash
func storageSnapshotsKey(accountHash common.Hash) []byte {
	return append(snapshotStoragePrefix, accountHash.Bytes()...)
}

// DB is the snapshot data in a database, for the packages that need it
// without a snapshot tree.
type DB struct {
	db database.DBManager
}

// NewDB returns the snapshot data in db.
func NewDB(db database.DBManager) *DB {
	return &DB{db: db}
}

// ReadRoot retrieves the root of the block whose state is contained in the
// persisted snapshot.
func (s *DB) ReadRoot() common.Hash {
	return readSnapshotRoot(s.db)
}

// ReadRecoveryNumber retrieves the block number of the last persisted
// snapshot layer.
func (s *DB) ReadRecoveryNumber() *uint64 {
	return readSnapshotRecoveryNumber(s.db)
}

// WriteRecoveryNumber stores the block number of the last persisted snapshot
// layer.
func (s *DB) WriteRecoveryNumber(number uint64) {
	writeSnapshotRecoveryNumber(s.db.Table(database.SnapshotDB), number)
}

// NewBatch returns a batch of snapshot data.
func (s *DB) NewBatch() *Batch {
	return newBatch(s.db)
}

// readSnapshotJournal retrieves the serialized in-memory diff layers saved at
// the last shutdown. The blob is expected to be max a few 10s of megabytes.
func readSnapshotJournal(db database.DBManager) []byte {
	data, _ := db.Table(database.SnapshotDB).Get(snapshotJournalKey)
	return data
}

// readSnapshotGenerator retrieves the serialized snapshot generator saved at
// the last shutdown.
func readSnapshotGenerator(db database.DBManager) []byte {
	data, _ := db.Table(database.SnapshotDB).Get(snapshotGeneratorKey)
	return data
}

// readSnapshotDisabled retrieves if the snapshot maintenance is disabled.
func readSnapshotDisabled(db database.DBManager) bool {
	disabled, _ := db.Table(database.SnapshotDB).Has(snapshotDisabledKey)
	return disabled
}

// readSnapshotRecoveryNumber retrieves the block number of the last persisted
// snapshot layer.
func readSnapshotRecoveryNumber(db database.DBManager) *uint64 {
	data, _ := db.Table(database.SnapshotDB).Get(snapshotRecoveryKey)
	if len(data) == 0 {
		return nil
	}
	if len(data) != 8 {
		return nil
	}
	number := binary.BigEndian.Uint64(data)
	return &number
}

// readSnapshotRoot retrieves the root of the block whose state is contained in
// the persisted snapshot.
func readSnapshotRoot(db database.DBManager) common.Hash {
	data, _ := db.Table(database.SnapshotDB).Get(snapshotRootKey)
	if len(data) != common.HashLength {
		return common.Hash{}
	}
	return common.BytesToHash(data)
}

// readAccountSnapshot retrieves the snapshot entry of an account trie leaf.
func readAccountSnapshot(db database.DBManager, hash common.Hash) []byte {
	data, _ := db.Table(database.SnapshotDB).Get(accountSnapshotKey(hash))
	return data
}

// readStorageSnapshot retrieves the snapshot entry of an storage trie leaf.
func readStorageSnapshot(db database.DBManager, accountHash, storageHash common.Hash) []byte {
	data, _ := db.Table(database.SnapshotDB).Get(storageSnapshotKey(accountHash, storageHash))
	return data
}

// Batch is a batch of snapshot data.
type Batch struct {
	database.Batch
}

func newBatch(db database.DBManager) *Batch {
	return &Batch{db.NewBatch(database.SnapshotDB)}
}

func (batch *Batch) WriteAccountSnapshot(hash common.Hash, entry []byte) {
	writeAccountSnapshot(batch, hash, entry)
}

func (batch *Batch) WriteStorageSnapshot(accountHash, storageHash common.Hash, entry []byte) {
	writeStorageSnapshot(batch, accountHash, storageHash, entry)
}

// AccountKeySize returns the size of the key of an account snapshot entry.
func (batch *Batch) AccountKeySize() int {
	return len(accountSnapshotKey(common.Hash{}))
}

// StorageKeySize returns the size of the key of a storage snapshot entry.
func (batch *Batch) StorageKeySize() int {
	return len(storageSnapshotKey(common.Hash{}, common.Hash{}))
}

func writeSnapshotRoot(db database.KeyValueWriter, root common.Hash) {
	if err := db.Put(snapshotRootKey, root[:]); err != nil {
		logger.Crit("Failed to store snapshot root", "err", err)
	}
}

func deleteSnapshotRoot(db database.KeyValueWriter) {
	if err := db.Delete(snapshotRootKey); err != nil {
		logger.Crit("Failed to remove snapshot root", "err", err)
	}
}

func writeAccountSnapshot(db database.KeyValueWriter, hash common.Hash, entry []byte) {
	if err := db.Put(accountSnapshotKey(hash), entry); err != nil {
		logger.Crit("Failed to store account snapshot", "err", err)
	}
}

func deleteAccountSnapshot(db database.KeyValueWriter, hash common.Hash) {
	if err := db.Delete(accountSnapshotKey(hash)); err != nil {
		logger.Crit("Failed to delete account snapshot", "err", err)
	}
}

func writeStorageSnapshot(db database.KeyValueWriter, accountHash, storageHash common.Hash, entry []byte) {
	if err := db.Put(storageSnapshotKey(accountHash, storageHash), entry); err != nil {
		logger.Crit("Failed to store storage snapshot", "err", err)
	}
}

func deleteStorageSnapshot(db database.KeyValueWriter, accountHash, storageHash common.Hash) {
	if err := db.Delete(storageSnapshotKey(accountHash, storageHash)); err != nil {
		logger.Crit("Failed to delete storage snapshot", "err", err)
	}
}

func writeSnapshotJournal(db database.KeyValueWriter, journal []byte) {
	if err := db.Put(snapshotJournalKey, journal); err != nil {
		logger.Crit("Failed to store snapshot journal", "err", err)
	}
}

func deleteSnapshotJournal(db database.KeyValueWriter) {
	if err := db.Delete(snapshotJournalKey); err != nil {
		logger.Crit("Failed to remove snapshot journal", "err", err)
	}
}

func writeSnapshotGenerator(db database.KeyValueWriter, generator []byte) {
	if err := db.Put(snapshotGeneratorKey, generator); err != nil {
		logger.Crit("Failed to store snapshot generator", "err", err)
	}
}

func deleteSnapshotGenerator(db database.KeyValueWriter) {
	if err := db.Delete(snapshotGeneratorKey); err != nil {
		logger.Crit("Failed to remove snapshot generator", "err", err)
	}
}

func writeSnapshotDisabled(db database.KeyValueWriter) {
	if err := db.Put(snapshotDisabledKey, []byte("42")); err != nil {
		logger.Crit("Failed to store snapshot disabled flag", "err", err)
	}
}

func deleteSnapshotDisabled(db database.KeyValueWriter) {
	if err := db.Delete(snapshotDisabledKey); err != nil {
		logger.Crit("Failed to remove snapshot disabled flag", "err", err)
	}
}

func writeSnapshotRecoveryNumber(db database.KeyValueWriter, number uint64) {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], number)
	if err := db.Put(snapshotRecoveryKey, buf[:]); err != nil {
		logger.Crit("Failed to store snapshot recovery number", "err", err)
	}
}

func deleteSnapshotRecoveryNumber(db database.KeyValueWriter) {
	if err := db.Delete(snapshotRecoveryKey); err != nil {
		logger.Crit("Failed to remove snapshot recovery number", "err", err)
	}
}
