// Modifications Copyright 2024 The Kaia Authors
// Copyright 2019 The klaytn Authors
// This file is part of the klaytn library.
//
// The klaytn library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The klaytn library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the klaytn library. If not, see <http://www.gnu.org/licenses/>.
// Modified and improved for the Kaia development.

package snapshot

import (
	"testing"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// snapTables are the tables of the snapshot, opened from the chain database
// for the tests.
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
}

func openTables(db database.Tables) snapTables {
	return snapTables{
		accounts:  db.Table(database.AccountSnapshots),
		storages:  db.Table(database.StorageSnapshots),
		root:      db.Table(database.SnapshotRoot),
		journal:   db.Table(database.SnapshotJournal),
		generator: db.Table(database.SnapshotGenerator),
		disabled:  db.Table(database.SnapshotDisabled),
		recovery:  db.Table(database.SnapshotRecovery),
	}
}

func TestSchema_AccountSnapshot(t *testing.T) {
	db := openTables(database.NewMemoryDBManager()).accounts
	hash := common.HexToHash("0x1234")

	assert.Nil(t, readAccountSnapshot(db, hash))
	writeAccountSnapshot(db, hash, []byte{1})
	assert.Equal(t, []byte{1}, readAccountSnapshot(db, hash))
	writeAccountSnapshot(db, hash, []byte{}) // an empty entry reads as none
	assert.Empty(t, readAccountSnapshot(db, hash))
	writeAccountSnapshot(db, hash, []byte{2})
	deleteAccountSnapshot(db, hash)
	assert.Nil(t, readAccountSnapshot(db, hash))
}

func TestSchema_Batch(t *testing.T) {
	dbm := database.NewMemoryDBManager()
	tb := openTables(dbm)
	acc, slot, root := common.HexToHash("0x1"), common.HexToHash("0x2"), common.HexToHash("0x3")

	batch := NewBatch(dbm)
	batch.WriteAccountSnapshot(acc, []byte{1})
	batch.WriteStorageSnapshot(acc, slot, []byte{2})
	batch.writeSnapshotRoot(root)
	batch.writeSnapshotDisabled()
	assert.Equal(t, common.Hash{}, New(dbm, nil, 0).PersistedRoot(), "not written before Write")
	require.NoError(t, batch.Write())

	assert.Equal(t, []byte{1}, readAccountSnapshot(tb.accounts, acc))
	assert.Equal(t, []byte{2}, readStorageSnapshot(tb.storages, acc, slot))
	assert.Equal(t, root, New(dbm, nil, 0).PersistedRoot())
	assert.True(t, readDisabled(tb.disabled))
}
