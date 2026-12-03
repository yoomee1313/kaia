// Modifications Copyright 2024 The Kaia Authors
// Copyright 2020 The klaytn Authors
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

package kafka

import (
	"github.com/kaiachain/kaia/storage/database"
)

// checkpointTable holds the number of the block up to which the fetcher has
// sent the chain data, as 8 bytes big endian.
var checkpointTable = database.NewTable[struct{}]("datasync/chaindatafetcher", "chaindatafetcher checkpoint",
	"chaindatafetcherCheckpoint", nil, database.EncodeUint64BE, database.DecodeUint64BE)

type CheckpointDB struct {
	db database.Database // the misc database, where checkpointTable is
}

func NewCheckpointDB() *CheckpointDB {
	return &CheckpointDB{}
}

// ReadCheckpoint returns the stored checkpoint, or 0 if there is none.
func (db *CheckpointDB) ReadCheckpoint() (int64, error) {
	checkpoint, _, err := checkpointTable.Get(db.db, struct{}{})
	if database.IsDecodeError(err) {
		logger.Warn("the returned error is nil, but the data is wrong", "err", err)
		return 0, nil
	}
	return int64(checkpoint), err
}

func (db *CheckpointDB) WriteCheckpoint(checkpoint int64) error {
	if err := checkpointTable.Put(db.db, struct{}{}, uint64(checkpoint)); err != nil {
		logger.Crit("Failed to write chaindata fetcher checkpoint", "err", err)
	}
	return nil
}

func (db *CheckpointDB) SetComponent(component interface{}) {
	switch c := component.(type) {
	case database.DBManager:
		db.db = c.GetMiscDB()
	}
}
