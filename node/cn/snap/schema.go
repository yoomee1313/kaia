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

package snap

import "github.com/kaiachain/kaia/storage/database"

// readSnapshotSyncStatus retrieves the serialized sync status saved at shutdown.
func readSnapshotSyncStatus(db database.DBManager) []byte {
	data, _ := db.Table(database.SnapshotDB).Get(snapshotSyncStatusKey)
	return data
}

// writeSnapshotSyncStatus stores the serialized sync status to save at shutdown.
func writeSnapshotSyncStatus(db database.DBManager, status []byte) {
	if err := db.Table(database.SnapshotDB).Put(snapshotSyncStatusKey, status); err != nil {
		logger.Crit("Failed to store snapshot sync status", "err", err)
	}
}

// deleteSnapshotSyncStatus deletes the serialized sync status saved at the last
// shutdown
func deleteSnapshotSyncStatus(db database.DBManager) {
	if err := db.Table(database.SnapshotDB).Delete(snapshotSyncStatusKey); err != nil {
		logger.Crit("Failed to remove snapshot sync status", "err", err)
	}
}

// snapshotSyncStatusKey tracks the snapshot sync status across restarts.
var snapshotSyncStatusKey = []byte("SnapshotSyncStatus")
