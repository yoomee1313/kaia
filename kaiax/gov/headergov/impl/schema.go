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

type StoredUint64Array []uint64

// readStoredUint64Array should be called only when the caller holds the lock.
func readStoredUint64Array(t *database.Table) StoredUint64Array {
	b, err := t.Get(nil)
	if err != nil || len(b) == 0 {
		return nil
	}

	ret := StoredUint64Array{}
	if err := json.Unmarshal(b, &ret); err != nil {
		logger.Error("Invalid JSON of a stored uint64 array", "table", t, "err", err)
		return nil
	}
	return ret
}

// writeStoredUint64Array should be called only when the caller holds the lock.
func writeStoredUint64Array(t *database.Table, data StoredUint64Array) {
	b, err := json.Marshal(data)
	if err != nil {
		logger.Error("Failed to marshal a stored uint64 array", "table", t, "err", err)
		return
	}

	if err := t.Put(nil, b); err != nil {
		logger.Crit("Failed to write a stored uint64 array", "table", t, "err", err)
	}
}

func ReadVoteDataBlockNums(db database.DBManager) StoredUint64Array {
	return readStoredUint64Array(db.Table(database.GovVoteDataBlockNums))
}

func WriteVoteDataBlockNums(db database.DBManager, voteDataBlockNums StoredUint64Array) {
	writeStoredUint64Array(db.Table(database.GovVoteDataBlockNums), voteDataBlockNums)
}

func InsertVoteDataBlockNum(db database.DBManager, blockNum uint64) {
	mu.Lock()
	defer mu.Unlock()

	blockNums := readStoredUint64Array(db.Table(database.GovVoteDataBlockNums))
	if blockNums == nil {
		blockNums = StoredUint64Array{}
	}

	// Check if blockNum already exists in the array
	if slices.Contains(blockNums, blockNum) {
		return
	}

	blockNums = append(blockNums, blockNum)
	slices.Sort(blockNums)

	writeStoredUint64Array(db.Table(database.GovVoteDataBlockNums), blockNums)
}

func ReadGovDataBlockNums(db database.DBManager) StoredUint64Array {
	return readStoredUint64Array(db.Table(database.GovDataBlockNums))
}

func WriteGovDataBlockNums(db database.DBManager, govDataBlockNums StoredUint64Array) {
	writeStoredUint64Array(db.Table(database.GovDataBlockNums), govDataBlockNums)
}

func ReadLowestVoteScannedEpochIdx(db database.DBManager) *uint64 {
	b, err := db.Table(database.LowestVoteScannedEpochIdx).Get(nil)
	if err != nil || len(b) == 0 {
		return nil
	}

	if len(b) != 8 {
		logger.Error("Invalid lowestVoteScannedEpochIdx data length", "length", len(b))
		return nil
	}

	ret := binary.BigEndian.Uint64(b)
	return &ret
}

func WriteLowestVoteScannedEpochIdx(db database.DBManager, lowestVoteScannedEpochIdx uint64) {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, lowestVoteScannedEpochIdx)
	db.Table(database.LowestVoteScannedEpochIdx).Put(nil, b)
}

func ReadLegacyIdxHistory(db database.DBManager) StoredUint64Array {
	ret := readStoredUint64Array(db.Table(database.GovernanceIdxHistory))
	slices.Sort(ret)
	return ret
}

// deleteLegacyGovernance deletes the legacy governance at num, and num from the
// legacy index history if it is the last index.
func deleteLegacyGovernance(db database.DBManager, num uint64) {
	mu.Lock()
	defer mu.Unlock()

	if history := ReadLegacyIdxHistory(db); len(history) > 0 && history[len(history)-1] == num {
		writeStoredUint64Array(db.Table(database.GovernanceIdxHistory), history[:len(history)-1])
	}
	if err := db.Table(database.Governances).Delete(common.Int64ToByteLittleEndian(num)); err != nil {
		logger.Crit("Failed to delete legacy governance", "num", num, "err", err)
	}
}
