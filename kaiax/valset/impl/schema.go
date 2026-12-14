// Copyright 2024 The Kaia Authors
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

package impl

import (
	"encoding/binary"
	"encoding/json"
	"slices"
	"sync"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
)

var mu = &sync.RWMutex{}

func councilKey(num uint64) []byte {
	return common.Int64ToByteLittleEndian(num)
}

func istanbulSnapshotKey(hash common.Hash) []byte {
	return hash.Bytes()
}

func ReadValidatorVoteBlockNums(db database.DBManager) []uint64 {
	b, err := db.Table(database.ValsetVoteBlockNums).Get(nil)
	if err != nil || len(b) == 0 {
		return nil
	}

	var nums []uint64
	if err := json.Unmarshal(b, &nums); err != nil {
		logger.Error("Malformed valset vote block nums", "err", err)
		return nil
	}
	return nums
}

func writeValidatorVoteBlockNums(db database.DBManager, nums []uint64) {
	slices.Sort(nums)
	b, err := json.Marshal(nums)
	if err != nil {
		logger.Crit("Failed to marshal valset vote block nums", "err", err)
	}
	if err = db.Table(database.ValsetVoteBlockNums).Put(nil, b); err != nil {
		logger.Crit("Failed to write valset vote block nums", "err", err)
	}
}

// insertValidatorVoteBlockNums inserts a new block num into the validator vote block nums.
func insertValidatorVoteBlockNums(db database.DBManager, num uint64) {
	mu.Lock()
	defer mu.Unlock()

	nums := ReadValidatorVoteBlockNums(db)

	// Skip if num already exists in the array
	if slices.Contains(nums, num) {
		return
	}

	nums = append(nums, num)
	writeValidatorVoteBlockNums(db, nums)
}

// trimValidatorVoteBlockNums deletes all block nums greater than or equal to `since`.
func trimValidatorVoteBlockNums(db database.DBManager, since uint64) {
	mu.Lock()
	defer mu.Unlock()

	nums := ReadValidatorVoteBlockNums(db)
	if nums == nil {
		return
	}

	nums = slices.DeleteFunc(nums, func(n uint64) bool { return n >= since })
	writeValidatorVoteBlockNums(db, nums)
}

func ReadCouncil(db database.DBManager, num uint64) []common.Address {
	b, err := db.Table(database.Councils).Get(councilKey(num))
	if err != nil || len(b) == 0 {
		return nil
	}

	var addrs []common.Address
	if err = json.Unmarshal(b, &addrs); err != nil {
		logger.Error("Malformed council", "num", num, "err", err)
		return nil
	}
	return addrs
}

func writeCouncil(db database.DBManager, num uint64, addrs []common.Address) {
	b, err := json.Marshal(addrs)
	if err != nil {
		logger.Crit("Failed to marshal council", "num", num, "err", err)
	}
	if err = db.Table(database.Councils).Put(councilKey(num), b); err != nil {
		logger.Crit("Failed to write council", "num", num, "err", err)
	}
}

func deleteCouncil(db database.DBManager, num uint64) {
	if err := db.Table(database.Councils).Delete(councilKey(num)); err != nil {
		logger.Crit("Failed to delete council", "num", num, "err", err)
	}
}

func deleteIstanbulSnapshot(db database.DBManager, hash common.Hash) {
	if err := db.Table(database.IstanbulSnapshots).Delete(istanbulSnapshotKey(hash)); err != nil {
		logger.Crit("Failed to delete istanbul snapshot", "hash", hash, "err", err)
	}
}

func ReadLowestScannedVoteNum(db database.DBManager) *uint64 {
	b, err := db.Table(database.LowestScannedValidatorVoteNum).Get(nil)
	if err != nil || len(b) == 0 {
		return nil
	}
	if len(b) != 8 {
		logger.Error("Malformed lowest scanned snapshot num", "length", len(b))
		return nil
	}
	ret := binary.BigEndian.Uint64(b)
	return &ret
}

func writeLowestScannedVoteNum(db database.DBManager, num uint64) {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, num)
	if err := db.Table(database.LowestScannedValidatorVoteNum).Put(nil, b); err != nil {
		logger.Crit("Failed to write lowest scanned snapshot num", "num", num, "err", err)
	}
}

// Only relevant fields of the JSON-encoded istanbul snapshot.
type istanbulSnapshotStorage struct {
	Validators        []common.Address `json:"validators"` // qualified validators
	DemotedValidators []common.Address `json:"demotedValidators"`
}

func ReadIstanbulSnapshot(db database.DBManager, hash common.Hash) []common.Address {
	b, err := db.Table(database.IstanbulSnapshots).Get(istanbulSnapshotKey(hash))
	if err != nil || len(b) == 0 {
		return nil
	}

	snap := new(istanbulSnapshotStorage)
	if err := json.Unmarshal(b, snap); err != nil {
		logger.Error("Malformed istanbul snapshot", "hash", hash.String(), "err", err)
		return nil
	}
	return append(snap.Validators, snap.DemotedValidators...)
}
