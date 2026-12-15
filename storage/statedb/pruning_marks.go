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

package statedb

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/database/ancient"
)

// The KIP-111 pruning marks are written in block order and consumed in block
// order once they are older than the retention, so they can be kept in a
// freezer of their own instead of the misc database, where deleting them in
// bulk leaves tombstones for the compaction: an item is the RLP list of the
// marks of one flush of the trie database, and the prune loop truncates the
// tail. Marks in the misc database are still consumed.

const (
	// pruningMarkFreezerName is the freezer of the pruning marks under the
	// ancient root.
	pruningMarkFreezerName = "pruning"
	// pruningMarkTable is its only table, and pruningMarkGroup its tail group.
	pruningMarkTable = "marks"
	pruningMarkGroup = "marks"

	pruningMarkBatchItems = 1024
	pruningMarkBatchBytes = 64 * 1024 * 1024
)

var pruningMarkTables = map[string]ancient.TableConfig{
	pruningMarkTable: {NoSnappy: true, TailGroup: pruningMarkGroup},
}

// pruningMarkFreezer is the pruning mark freezer of a chain database, attached
// to it and closed with it. f is nil if it is not opened.
type pruningMarkFreezer struct {
	mu      sync.Mutex
	f       *ancient.Freezer
	dirOnce sync.Once
}

func (p *pruningMarkFreezer) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.f != nil {
		if err := p.f.Close(); err != nil {
			logger.Error("Failed to close pruning mark freezer", "err", err)
		}
		p.f = nil
	}
}

type pruningMarkFreezerKey struct{}

func pruningMarksOf(db database.Tables) *pruningMarkFreezer {
	return db.Attach(pruningMarkFreezerKey{}, func() any { return new(pruningMarkFreezer) }).(*pruningMarkFreezer)
}

// OpenPruningMarkFreezer opens the pruning mark freezer of db: the one
// PruningMarkDir names, or a new one under the ancient root, which records
// itself in PruningMarkDir on its first item. The pruning marks are written to
// it from then on.
func OpenPruningMarkFreezer(db database.DBManager) error {
	p := pruningMarksOf(db)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.f != nil {
		return nil
	}
	dir, err := db.FreezerDir(pruningMarkFreezerName)
	if err != nil {
		return err
	}
	chaindata := db.GetDBConfig().Dir
	if marker, _ := db.Table(database.PruningMarkDir).Get(nil); len(marker) != 0 {
		if dir, err = findPruningMarkDir(chaindata, marker, dir); err != nil {
			return err
		}
		// Rewrite a value of an older version, or one that no longer matches,
		// in the form pruningMarkDirValue stores.
		if value := pruningMarkDirValue(chaindata, dir); !bytes.Equal(value, marker) {
			if err := db.Table(database.PruningMarkDir).Put(nil, value); err != nil {
				return err
			}
		}
	}
	f, err := db.OpenFreezer(dir, false, pruningMarkTables)
	if err != nil {
		return err
	}
	p.f = f
	return nil
}

// warnUnopenedPruningMarks warns that marks are in a freezer that is not
// opened, so their trie nodes are not pruned.
func warnUnopenedPruningMarks(db database.Tables) {
	if marker, _ := db.Table(database.PruningMarkDir).Get(nil); len(marker) != 0 {
		logger.Warn("Pruning marks are in a freezer that is not opened; their trie nodes are not pruned", "dir", string(marker))
	}
}

// pruningMarkDirValue is what PruningMarkDir stores for the pruning mark
// freezer at dir: the path relative to the chaindata directory if dir is
// inside it, so that the chaindata can be moved or its volume renamed, and the
// absolute path otherwise.
func pruningMarkDirValue(chaindata, dir string) []byte {
	if rel, err := filepath.Rel(chaindata, dir); err == nil && filepath.IsLocal(rel) {
		return []byte(rel)
	}
	return []byte(dir)
}

// findPruningMarkDir returns the directory of the pruning mark freezer that
// PruningMarkDir names. Older versions stored an absolute path, which is gone
// once the chaindata moves or its volume is renamed; the freezer is then looked
// for where it is created. If it is not there either, it fails: a new freezer
// would leave the trie nodes of the marks in the old one unpruned for good.
func findPruningMarkDir(chaindata string, marker []byte, dir string) (string, error) {
	stored := string(marker)
	if !filepath.IsAbs(stored) {
		stored = filepath.Join(chaindata, stored)
	}
	inChaindata := filepath.Join(chaindata, database.DefaultAncientDirName, pruningMarkFreezerName)
	for _, d := range []string{stored, inChaindata, dir} {
		if _, err := os.Stat(filepath.Join(d, pruningMarkTable+".meta")); err != nil {
			continue
		}
		if d != stored {
			logger.Warn("The pruning mark freezer is not where it was recorded; using the one found", "recorded", stored, "dir", d)
		}
		return d, nil
	}
	return "", fmt.Errorf("the pruning marks are in a freezer at %s, which does not exist; move it back there or to %s", stored, inChaindata)
}

// writeMarks stores the pruning marks of a flush of the trie database.
func (db *Database) writeMarks(marks []PruningMark) {
	if p := pruningMarksOf(db.diskDB); p.f != nil {
		p.append(db.diskDB, marks)
		return
	}
	writePruningMarks(db.tables.pruningMarks, marks)
}

func (p *pruningMarkFreezer) append(db database.Tables, marks []PruningMark) {
	if len(marks) == 0 {
		return
	}
	data, err := rlp.EncodeToBytes(marks)
	if err != nil {
		logger.Crit("Failed to encode trie pruning marks", "err", err)
	}
	p.dirOnce.Do(func() {
		dir, _ := p.f.AncientDatadir()
		chaindata := ""
		if dbm, ok := db.(database.DBManager); ok {
			chaindata = dbm.GetDBConfig().Dir
		}
		if err := db.Table(database.PruningMarkDir).Put(nil, pruningMarkDirValue(chaindata, dir)); err != nil {
			logger.Crit("Failed to store the pruning mark freezer directory", "err", err)
		}
	})
	_, err = p.f.ModifyAncients(func(op ancient.AncientWriteOp) error {
		next, _ := p.f.Ancients()
		return op.AppendRaw(pruningMarkTable, next, data)
	})
	if err != nil {
		logger.Crit("Failed to store trie pruning marks", "err", err)
	}
}

// PruneMarkedTrieNodes hands the marks of the blocks [startNumber, endNumber)
// to prune, nil for PruneTrieNodes, deletes them and returns how many there
// were. A pruning mark freezer item is consumed once all its marks are below
// endNumber.
func (db *Database) PruneMarkedTrieNodes(startNumber, endNumber uint64, prune func([]PruningMark)) int {
	if prune == nil {
		prune = db.PruneTrieNodes
	}
	marks := db.ReadPruningMarks(startNumber, endNumber)
	if len(marks) != 0 {
		prune(marks)
		db.DeletePruningMarks(marks)
	}
	count := len(marks)
	if p := pruningMarksOf(db.diskDB); p.f != nil {
		count += p.prune(endNumber, prune)
	} else {
		warnUnopenedPruningMarks(db.diskDB)
	}
	return count
}

// DeletePruningMarksFrom deletes the pruning marks of block number and the
// blocks after it, which a rewind deleted.
func (db *Database) DeletePruningMarksFrom(number uint64) {
	if marks := db.ReadPruningMarks(number, 0); len(marks) != 0 {
		db.DeletePruningMarks(marks)
	}
	if p := pruningMarksOf(db.diskDB); p.f != nil {
		p.truncateFrom(db.diskDB, number)
	}
}

// truncateFrom removes the marks of block number and after from the head of
// the freezer. Its items hold the marks of one flush each, in order, so it
// drops items from the head and writes back the marks below number of the last
// one it drops.
func (p *pruningMarkFreezer) truncateFrom(db database.Tables, number uint64) {
	tail, _ := p.f.Tail(pruningMarkGroup)
	head, _ := p.f.Ancients()
	var kept []PruningMark
	for head > tail {
		item, err := p.f.Ancient(pruningMarkTable, head-1)
		if err != nil {
			logger.Error("Failed to read trie pruning marks", "item", head-1, "err", err)
			return
		}
		var marks []PruningMark
		if err := rlp.DecodeBytes(item, &marks); err != nil {
			logger.Error("Invalid trie pruning marks", "item", head-1, "err", err)
			return
		}
		if marksBelow(marks, number) {
			break
		}
		for _, m := range marks {
			if m.Number < number {
				kept = append(kept, m)
			}
		}
		head--
		if len(kept) != 0 {
			break
		}
	}
	if current, _ := p.f.Ancients(); head == current {
		return
	}
	if _, err := p.f.TruncateHead(head); err != nil {
		logger.Error("Failed to truncate trie pruning marks", "to", head, "err", err)
		return
	}
	p.append(db, kept)
	if err := p.f.SyncAncient(); err != nil {
		logger.Error("Failed to flush trie pruning marks", "err", err)
	}
}

func (p *pruningMarkFreezer) prune(endNumber uint64, prune func([]PruningMark)) int {
	count := 0
	for {
		tail, _ := p.f.Tail(pruningMarkGroup)
		head, _ := p.f.Ancients()
		if tail >= head {
			return count
		}
		items, err := p.f.AncientRange(pruningMarkTable, tail, min(head-tail, pruningMarkBatchItems), pruningMarkBatchBytes)
		if err != nil {
			logger.Error("Failed to read trie pruning marks", "from", tail, "err", err)
			return count
		}
		var marks []PruningMark
		next := tail
		for _, item := range items {
			var itemMarks []PruningMark
			if err := rlp.DecodeBytes(item, &itemMarks); err != nil {
				logger.Error("Invalid trie pruning marks", "item", next, "err", err)
				return count
			}
			if !marksBelow(itemMarks, endNumber) {
				break
			}
			marks = append(marks, itemMarks...)
			next++
		}
		if next == tail {
			return count
		}
		prune(marks)
		if _, err := p.f.TruncateTail(pruningMarkGroup, next); err != nil {
			logger.Error("Failed to truncate trie pruning marks", "to", next, "err", err)
			return count
		}
		if err := p.f.SyncAncient(); err != nil {
			logger.Error("Failed to flush trie pruning marks", "err", err)
		}
		count += len(marks)
		if next < tail+uint64(len(items)) {
			return count
		}
	}
}

// marksBelow reports whether all marks are below endNumber; 0 takes every mark.
func marksBelow(marks []PruningMark, endNumber uint64) bool {
	if endNumber == 0 {
		return true
	}
	for _, mark := range marks {
		if mark.Number >= endNumber {
			return false
		}
	}
	return true
}

// RestorePruningMarks moves the pending marks of the pruning mark freezer to
// the misc database, for a version without the freezer, and returns how many
// it moved.
func (db *Database) RestorePruningMarks() (uint64, error) {
	p := pruningMarksOf(db.diskDB)
	if p.f == nil {
		return 0, nil
	}
	var n uint64
	for {
		tail, _ := p.f.Tail(pruningMarkGroup)
		head, _ := p.f.Ancients()
		if tail >= head {
			break
		}
		items, err := p.f.AncientRange(pruningMarkTable, tail, min(head-tail, pruningMarkBatchItems), pruningMarkBatchBytes)
		if err != nil {
			return n, err
		}
		var marks []PruningMark
		for _, item := range items {
			var itemMarks []PruningMark
			if err := rlp.DecodeBytes(item, &itemMarks); err != nil {
				return n, err
			}
			marks = append(marks, itemMarks...)
		}
		writePruningMarks(db.tables.pruningMarks, marks)
		n += uint64(len(marks))
		if _, err := p.f.TruncateTail(pruningMarkGroup, tail+uint64(len(items))); err != nil {
			return n, err
		}
	}
	return n, p.f.SyncAncient()
}
