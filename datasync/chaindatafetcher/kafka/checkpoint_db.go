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
	"encoding/binary"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
)

// The checkpoint is the number of the block up to which the fetcher has sent
// the chain data, stored in database.ChaindatafetcherCheckpoint as 8 bytes big
// endian.
type CheckpointDB struct {
	db database.Database // the table database.ChaindatafetcherCheckpoint
}

func NewCheckpointDB() *CheckpointDB {
	return &CheckpointDB{}
}

// ReadCheckpoint returns the stored checkpoint, or 0 if there is none.
func (db *CheckpointDB) ReadCheckpoint() (int64, error) {
	data, err := db.db.Get(nil)
	if database.IsNotFound(err) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	if len(data) != 8 {
		logger.Warn("the returned error is nil, but the data is wrong", "len", len(data))
		return 0, nil
	}
	return int64(binary.BigEndian.Uint64(data)), nil
}

func (db *CheckpointDB) WriteCheckpoint(checkpoint int64) error {
	if err := db.db.Put(nil, common.Int64ToByteBigEndian(uint64(checkpoint))); err != nil {
		logger.Crit("Failed to write chaindata fetcher checkpoint", "err", err)
	}
	return nil
}

func (db *CheckpointDB) SetComponent(component interface{}) {
	switch c := component.(type) {
	case database.DBManager:
		db.db = c.Table(database.ChaindatafetcherCheckpoint)
	}
}
