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

// tables are the tables of the module, opened from the chain database.
type tables struct {
	// voteNums has the block numbers with a vote.
	voteNums database.Database
	// govNums has the block numbers with governance data.
	govNums database.Database
	// lowestScanned has the lowest epoch index scanned for the votes. It grows
	// downwards.
	lowestScanned database.Database
	// legacyGovs and legacyIdxHistory are from before headergov. They are no
	// longer written, but trimmed on rewind. database.GovernanceState is not
	// used anymore.
	legacyGovs       database.Database
	legacyIdxHistory database.Database
}

func openTables(db database.Tables) tables {
	return tables{
		voteNums:         db.Table(database.GovVoteDataBlockNums),
		govNums:          db.Table(database.GovDataBlockNums),
		lowestScanned:    db.Table(database.LowestVoteScannedEpochIdx),
		legacyGovs:       db.Table(database.Governances),
		legacyIdxHistory: db.Table(database.GovernanceIdxHistory),
	}
}

type StoredUint64Array []uint64

// readStoredUint64Array should be called only when the caller holds the lock.
func readStoredUint64Array(db database.Database) StoredUint64Array {
	b, err := db.Get(nil)
	if err != nil || len(b) == 0 {
		return nil
	}

	ret := StoredUint64Array{}
	if err := json.Unmarshal(b, &ret); err != nil {
		logger.Error("Invalid voteDataBlocks JSON", "err", err)
		return nil
	}
	return ret
}

// writeStoredUint64Array should be called only when the caller holds the lock.
func writeStoredUint64Array(db database.Database, data StoredUint64Array) {
	b, err := json.Marshal(data)
	if err != nil {
		logger.Error("Failed to marshal voteDataBlocks", "err", err)
		return
	}

	if err := db.Put(nil, b); err != nil {
		logger.Crit("Failed to write voteDataBlocks", "err", err)
	}
}

func ReadVoteDataBlockNums(db database.Database) StoredUint64Array {
	return readStoredUint64Array(db)
}

func WriteVoteDataBlockNums(db database.Database, voteDataBlockNums StoredUint64Array) {
	writeStoredUint64Array(db, voteDataBlockNums)
}

func InsertVoteDataBlockNum(db database.Database, blockNum uint64) {
	mu.Lock()
	defer mu.Unlock()

	blockNums := readStoredUint64Array(db)
	if blockNums == nil {
		blockNums = StoredUint64Array{}
	}

	// Check if blockNum already exists in the array
	if slices.Contains(blockNums, blockNum) {
		return
	}

	blockNums = append(blockNums, blockNum)
	slices.Sort(blockNums)

	writeStoredUint64Array(db, blockNums)
}

func ReadGovDataBlockNums(db database.Database) StoredUint64Array {
	return readStoredUint64Array(db)
}

func WriteGovDataBlockNums(db database.Database, govDataBlockNums StoredUint64Array) {
	writeStoredUint64Array(db, govDataBlockNums)
}

func ReadLowestVoteScannedEpochIdx(db database.Database) *uint64 {
	b, err := db.Get(nil)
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

func WriteLowestVoteScannedEpochIdx(db database.Database, lowestVoteScannedEpochIdx uint64) {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, lowestVoteScannedEpochIdx)
	db.Put(nil, b)
}

func ReadLegacyIdxHistory(db database.Database) StoredUint64Array {
	ret := readStoredUint64Array(db)
	slices.Sort(ret)
	return ret
}

// deleteLegacyGovernance deletes the legacy governance at num, and num from the
// legacy index history if it is the last index.
func deleteLegacyGovernance(idxHistory, govs database.Database, num uint64) {
	mu.Lock()
	defer mu.Unlock()

	if history := readStoredUint64Array(idxHistory); len(history) > 0 {
		slices.Sort(history)
		if history[len(history)-1] == num {
			writeStoredUint64Array(idxHistory, history[:len(history)-1])
		}
	}
	if err := govs.Delete(common.Int64ToByteLittleEndian(num)); err != nil {
		logger.Crit("Failed to delete legacy governance", "num", num, "err", err)
	}
}
