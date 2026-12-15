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
package impl

import (
	"encoding/binary"
	"sync/atomic"
	"time"

	"github.com/kaiachain/kaia/blockchain"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
)

// The legacy governance entries are read only until the governance blocks are
// indexed. Once they are, the entries of the frozen blocks are deleted, a few
// minutes apart, and the legacy index history once none is left.

const frozenLegacyInterval = 10 * time.Minute

// legacyCleanup runs the deletion of the legacy data of the frozen blocks in
// the background, at most once per interval, until it is done.
type legacyCleanup struct {
	running atomic.Bool
	done    atomic.Bool
	last    atomic.Int64
}

// maybeRun starts run in the background unless it is running, done, or ran
// within the interval. run returns whether data is left.
func (c *legacyCleanup) maybeRun(run func() bool) {
	if c.done.Load() || time.Since(time.Unix(0, c.last.Load())) < frozenLegacyInterval || !c.running.CompareAndSwap(false, true) {
		return
	}
	c.last.Store(time.Now().UnixNano())
	go func() {
		defer c.running.Store(false)
		if !run() {
			c.done.Store(true)
		}
	}()
}

// deleteFrozenGovernance deletes the legacy governance entries of the frozen
// blocks once the governance blocks are indexed, and the legacy index history
// once none is left. It returns whether entries are left.
func deleteFrozenGovernance(db database.Tables) bool {
	if ReadGovDataBlockNums(db) == nil {
		return true
	}
	frozen, resume := blockchain.PauseFreezer(db)
	defer resume()

	mu.Lock()
	defer mu.Unlock()
	table := db.Table(database.Governances)
	batch := table.NewBatch()
	defer batch.Release()
	it := table.NewIterator(nil, nil)
	defer it.Release()
	var deleted, left int
	for it.Next() {
		key := it.Key()
		if len(key) != 8 { // num (uint64 little endian); the other governance keys share the prefix
			continue
		}
		if binary.LittleEndian.Uint64(key) >= frozen {
			left++
			continue
		}
		if err := batch.Delete(common.CopyBytes(key)); err != nil {
			logger.Crit("Failed to delete legacy governance", "err", err)
		}
		if _, err := database.WriteBatchesOverThreshold(batch); err != nil {
			logger.Crit("Failed to delete legacy governance", "err", err)
		}
		deleted++
	}
	if err := it.Error(); err != nil {
		logger.Error("Failed to delete legacy governance", "err", err)
		return true
	}
	if err := batch.Write(); err != nil {
		logger.Crit("Failed to delete legacy governance", "err", err)
	}
	if left == 0 {
		if err := db.Table(database.GovernanceIdxHistory).Delete(nil); err != nil {
			logger.Crit("Failed to delete legacy governance index history", "err", err)
		}
	}
	if deleted > 0 {
		logger.Info("Deleted the legacy governance entries of frozen blocks", "deleted", deleted, "left", left)
	}
	return left > 0
}
