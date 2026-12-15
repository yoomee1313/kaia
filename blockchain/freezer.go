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
//
// The freeze loop is derived from go-ethereum core/rawdb/chain_freezer.go (2026/10/21).

package blockchain

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/database/ancient"
	"github.com/rcrowley/go-metrics"
)

// The chain moves the canonical blocks older than the freezer threshold from
// the key-value store to the chain freezer, where item n of a table is block
// n: its hash, header, body and receipts. The reads of those tables go to the
// freezer for a block below its head. Only canonical blocks are frozen.

const (
	// DefaultFreezerThreshold is the number of recent blocks kept in the
	// key-value store. Kaia blocks are final, so it does not guard against
	// reorgs; it bounds how far SetHead can rewind and keeps the blocks RPC
	// reads most on the fast disk. It is two days of 1-second blocks.
	DefaultFreezerThreshold = 172800

	freezerRecheckInterval = time.Minute

	// freezerBatchLimit is the number of blocks frozen before an fsync and
	// their deletion from the key-value store.
	freezerBatchLimit = 30000

	// freezerCompactChunk is the number of frozen blocks whose key ranges one
	// compaction covers. A compaction is not stopped on shutdown, so it bounds
	// how long a shutdown waits for one.
	freezerCompactChunk = 100000

	// freezeReadWorkers is the number of goroutines that read the blocks of a
	// batch to freeze, at most freezeReadAhead blocks ahead of the writes.
	freezeReadWorkers = 8
	freezeReadAhead   = 1024

	// chainFreezerName is the chain freezer under the ancient root.
	chainFreezerName = "chain"

	// The tables of the chain freezer.
	freezerHashTable     = "hashes"
	freezerHeaderTable   = "headers"
	freezerBodiesTable   = "bodies"
	freezerReceiptTable  = "receipts"
	dbMetricPrefixFrozen = "klay/db/chaindata/ancient/"
)

// chainFreezerTables are the tables of the chain freezer. Hashes are random
// and do not compress. The total blockscore is not stored: it is derived from
// the number.
var chainFreezerTables = map[string]ancient.TableConfig{
	freezerHashTable:    {NoSnappy: true},
	freezerHeaderTable:  {NoSnappy: false},
	freezerBodiesTable:  {NoSnappy: false},
	freezerReceiptTable: {NoSnappy: false},
}

// frozenTables maps the chain tables whose rows of old blocks are frozen to
// their freezer tables.
var frozenTables = map[database.TableID]string{
	database.CanonicalHashes: freezerHashTable,
	database.Headers:         freezerHeaderTable,
	database.Bodies:          freezerBodiesTable,
	database.Receipts:        freezerReceiptTable,
}

// freezerCompactInterval is the number of frozen blocks after which their key
// ranges are compacted. Tests lower it.
var freezerCompactInterval uint64 = freezerBatchLimit

var (
	frozenBlocksGauge  = metrics.NewRegisteredGauge(dbMetricPrefixFrozen+"frozen", nil)
	freezerLagGauge    = metrics.NewRegisteredGauge(dbMetricPrefixFrozen+"lag", nil)
	freezeTimer        = metrics.NewRegisteredTimer(dbMetricPrefixFrozen+"freeze/time", nil)
	freezeCompactTimer = metrics.NewRegisteredTimer(dbMetricPrefixFrozen+"compact/time", nil)

	freezerReadErrorCounter = metrics.NewRegisteredCounter(dbMetricPrefixFrozen+"readerror", nil)
)

// FreezerConfig is how the chain freezer is used.
type FreezerConfig struct {
	// Enable moves old blocks to the freezer. A database that cannot hold
	// freezers runs without it.
	Enable bool
	// Threshold is the number of recent blocks kept in the key-value store.
	Threshold uint64
	// ReadOnly opens an existing freezer for reads only, if Enable is false.
	ReadOnly bool
}

// chainFreezer is the chain freezer of a database, attached to it and closed
// with it. f is nil if it is not opened.
type chainFreezer struct {
	f         *ancient.Freezer
	dbm       database.DBManager
	threshold uint64
	readonly  bool

	quit      chan struct{}
	trigger   chan chan struct{} // Manual blocking freeze trigger, test determinism
	wg        sync.WaitGroup
	closeOnce sync.Once
	lock      sync.Mutex  // Held by a freeze round and by pauseFreezer
	unfrozen  atomic.Bool // Set by Unfreeze, which stops freezing
	firstWarn sync.Once   // Warns that the first freeze ends the compatibility with earlier versions
}

type chainFreezerKey struct{}

func chainFreezerOf(db database.Tables) *chainFreezer {
	return db.Attach(chainFreezerKey{}, func() any { return new(chainFreezer) }).(*chainFreezer)
}

func crit(msg string, err error) {
	if err != nil {
		logger.Crit(msg, "err", err)
	}
}

// OpenFreezer opens the chain freezer of db and, unless it is read-only,
// starts the freeze loop. It fails if blocks were frozen before but the
// freezer is now disabled or empty. With ReadOnly, an existing freezer is
// opened for reads only. The freezer is closed with db.
func OpenFreezer(db database.DBManager, cfg FreezerConfig) error {
	fz := chainFreezerOf(db)
	if fz.f != nil {
		return errors.New("the chain freezer is already open")
	}
	marker := readChainFreezerDir(db)
	readonly := !cfg.Enable && cfg.ReadOnly && marker != ""
	dir, err := db.FreezerDir(chainFreezerName)
	if (!cfg.Enable && !readonly) || err != nil {
		if err != nil && (cfg.Enable || readonly) {
			logger.Warn("The block freezer is disabled", "err", err)
		}
		if marker != "" {
			return fmt.Errorf("old blocks were moved to the freezer at %s, but the freezer is disabled", marker)
		}
		return nil
	}
	// A read-only tool finds a freezer that was moved by the ancient
	// directory, otherwise where it was recorded.
	if readonly && db.GetDBConfig().AncientDir == "" {
		dir = marker
	}
	f, err := db.OpenFreezer(dir, readonly, chainFreezerTables)
	if err != nil {
		return err
	}
	frozen, _ := f.Ancients()
	if frozen == 0 && marker != "" {
		f.Close()
		return fmt.Errorf("freezer at %s is empty, but old blocks were moved to the freezer at %s", dir, marker)
	}
	*fz = chainFreezer{f: f, dbm: db, threshold: cfg.Threshold, readonly: readonly}
	if err := fz.check(); err != nil {
		f.Close()
		fz.f = nil
		return err
	}
	frozenBlocksGauge.Update(int64(frozen))
	if readonly {
		logger.Info("Opened block freezer read-only", "dir", dir, "frozen", frozen)
		return nil
	}
	if frozen > 0 && marker != dir {
		writeChainFreezerDir(db, dir)
	}
	logger.Info("Opened block freezer", "dir", dir, "frozen", frozen, "threshold", cfg.Threshold)

	fz.quit = make(chan struct{})
	fz.trigger = make(chan chan struct{})
	fz.wg.Add(1)
	go fz.freeze()
	return nil
}

// readChainFreezerDir returns the directory the frozen blocks were moved to,
// or "" if no block was frozen.
func readChainFreezerDir(db database.DBManager) string {
	v, _ := readTable(db, database.ChainFreezerDir, nil)
	if len(v) == 0 {
		return ""
	}
	dir := string(v)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(db.GetDBConfig().Dir, dir)
	}
	return dir
}

// writeChainFreezerDir records the freezer at dir, relative to the chaindata
// directory if it is inside it, so that the chaindata can be moved.
func writeChainFreezerDir(db database.DBManager, dir string) {
	value := dir
	if rel, err := filepath.Rel(db.GetDBConfig().Dir, dir); err == nil && filepath.IsLocal(rel) {
		value = rel
	}
	writeTable(db, database.ChainFreezerDir, nil, []byte(value))
}

// Close stops the freeze loop and closes the freezer, before the database.
func (fz *chainFreezer) Close() {
	if fz.f == nil {
		return
	}
	fz.closeOnce.Do(func() {
		if fz.quit != nil {
			close(fz.quit)
			fz.wg.Wait()
		}
		if err := fz.f.Close(); err != nil {
			logger.Error("Failed to close block freezer", "err", err)
		}
	})
}

func (fz *chainFreezer) closing() bool {
	select {
	case <-fz.quit:
		return true
	default:
		return false
	}
}

func (fz *chainFreezer) dir() string {
	dir, _ := fz.f.AncientDatadir()
	return dir
}

// kvGet returns the row of table id in the key-value store, nil if none.
func kvGet(db database.Tables, id database.TableID, key []byte) []byte {
	v, err := db.Table(id).Get(key)
	if err != nil {
		return nil
	}
	return v
}

// headNumber returns the number of the block whose hash table id holds.
func headNumber(db database.Tables, id database.TableID) (uint64, bool) {
	hash := kvGet(db, id, nil)
	if len(hash) == 0 {
		return 0, false
	}
	n := kvGet(db, database.HeaderNumbers, hash)
	if len(n) != 8 {
		return 0, false
	}
	return binary.BigEndian.Uint64(n), true
}

// check verifies that the freezer belongs to the chain in the key-value store
// and, unless read-only, repairs what an unclean shutdown left behind.
func (fz *chainFreezer) check() error {
	db := fz.dbm
	frozen, _ := fz.f.Ancients()
	if frozen == 0 {
		return nil
	}
	if kvGenesis := kvGet(db, database.CanonicalHashes, numberKey(0)); len(kvGenesis) != 0 {
		if frozenGenesis := fz.hash(0); !bytes.Equal(kvGenesis, frozenGenesis) {
			return fmt.Errorf("freezer genesis mismatch: kv %x, freezer %x", kvGenesis, frozenGenesis)
		}
	}

	// A rewind moves the head markers before it truncates the freezer.
	if hh, ok := headNumber(db, database.HeadHeaderHash); !fz.readonly && ok && hh+1 < frozen {
		if err := fz.truncate(hh + 1); err != nil {
			return err
		}
		frozen = hh + 1
	}

	// Otherwise the freezer is an older copy and the blocks in between are gone.
	if head, ok := headNumber(db, database.HeadBlockHash); ok && head >= frozen {
		hash := kvGet(db, database.CanonicalHashes, numberKey(frozen))
		if len(hash) == 0 {
			return fmt.Errorf("freezer at %s ends at block %d, but block %d is not in the key-value store; the freezer is older than the chain",
				fz.dir(), frozen-1, frozen)
		}
		header := new(types.Header)
		if err := rlp.DecodeBytes(kvGet(db, database.Headers, numHashKey(frozen, common.BytesToHash(hash))), header); err != nil {
			return fmt.Errorf("invalid header of block %d after the freezer: %v", frozen, err)
		}
		if frozenHash := fz.hash(frozen - 1); !bytes.Equal(header.ParentHash[:], frozenHash) {
			return fmt.Errorf("block %d does not follow the freezer head: parent %x, freezer %x", frozen, header.ParentHash, frozenHash)
		}
	}

	// A crash between the fsync of a batch and its deletion leaves at most one
	// batch of frozen blocks in the key-value store too.
	first := frozen
	for first > 1 {
		data := kvGet(db, database.CanonicalHashes, numberKey(first-1))
		if len(data) == 0 {
			break
		}
		if frozenHash := fz.hash(first - 1); !bytes.Equal(data, frozenHash) {
			return fmt.Errorf("canonical hash mismatch at frozen block %d: kv %x, freezer %x", first-1, data, frozenHash)
		}
		first--
	}
	if first == frozen || fz.readonly {
		return nil
	}
	hashes := make([]common.Hash, 0, frozen-first)
	for number := first; number < frozen; number++ {
		hashes = append(hashes, common.BytesToHash(fz.hash(number)))
	}
	logger.Info("Deleting leftover frozen blocks from key-value store", "from", first, "to", frozen-1)
	return fz.deleteFrozenBlocks(first, hashes)
}

// frozenBlocks returns the number of frozen blocks, i.e. blocks
// [0, frozenBlocks()) are frozen.
func (fz *chainFreezer) frozenBlocks() uint64 {
	if fz.f == nil {
		return 0
	}
	frozen, _ := fz.f.Ancients()
	return frozen
}

// FrozenBlocks returns the number of blocks of db moved to the freezer.
func FrozenBlocks(db database.Tables) uint64 { return chainFreezerOf(db).frozenBlocks() }

// PauseFreezer stops the freeze loop of db until resume is called, so that the
// frozen blocks do not change, and returns their number.
func PauseFreezer(db database.Tables) (frozen uint64, resume func()) {
	return chainFreezerOf(db).pause()
}

// pause stops the freeze loop until resume is called, so that a rewind does
// not race it.
func (fz *chainFreezer) pause() (frozen uint64, resume func()) {
	fz.lock.Lock()
	return fz.frozenBlocks(), fz.lock.Unlock
}

// truncate removes the frozen blocks from items on. The caller must hold
// pause.
func (fz *chainFreezer) truncate(items uint64) error {
	frozen := fz.frozenBlocks()
	if fz.f == nil || items >= frozen {
		return nil
	}
	if _, err := fz.f.TruncateHead(items); err != nil {
		return err
	}
	if err := fz.f.SyncAncient(); err != nil {
		return err
	}
	frozenBlocksGauge.Update(int64(items))
	logger.Warn("Truncated block freezer", "from", frozen, "to", items)
	return nil
}

// pauseFreezer stops the freeze loop of the chain until resume is called.
func (c *ChainDB) pauseFreezer() (frozen uint64, resume func()) {
	return chainFreezerOf(c.db).pause()
}

// truncateFrozen removes the frozen blocks from items on. The caller must hold
// pauseFreezer.
func (c *ChainDB) truncateFrozen(items uint64) error {
	return chainFreezerOf(c.db).truncate(items)
}

// hash returns the frozen canonical hash of a block number, or nil.
func (fz *chainFreezer) hash(number uint64) []byte {
	if fz.f == nil || number >= fz.frozenBlocks() {
		return nil
	}
	return fz.retrieve(freezerHashTable, number)
}

// retrieve returns an item of a frozen block. An error means the freezer
// cannot be read; the item is then reported as missing.
func (fz *chainFreezer) retrieve(kind string, number uint64) []byte {
	data, err := fz.f.Ancient(kind, number)
	if err != nil {
		freezerReadErrorCounter.Inc(1)
		logger.Error("Failed to read from the block freezer", "kind", kind, "number", number, "err", err)
		return nil
	}
	return data
}

// readFrozen returns the row of a frozen table under key from the freezer, in
// the key-value format, or nil.
func readFrozen(db database.Tables, id database.TableID, key []byte) []byte {
	kind, ok := frozenTables[id]
	if !ok || len(key) < 8 {
		return nil
	}
	fz := chainFreezerOf(db)
	if fz.f == nil {
		return nil
	}
	number := binary.BigEndian.Uint64(key)
	hash := fz.hash(number)
	if len(hash) == 0 {
		return nil
	}
	if id == database.CanonicalHashes {
		return hash
	}
	if !bytes.Equal(hash, key[8:]) {
		return nil
	}
	item := fz.retrieve(kind, number)
	if len(item) == 0 || id != database.Headers || item[0] != derivedHeaderPrefix {
		return item
	}
	parent := fz.hash(number - 1)
	if len(parent) == 0 {
		freezerReadErrorCounter.Inc(1)
		logger.Error("Parent hash of a frozen header missing", "number", number)
		return nil
	}
	header, err := decodeDerivedHeader(item[1:], number, common.BytesToHash(parent))
	if err != nil {
		freezerReadErrorCounter.Inc(1)
		logger.Error("Invalid frozen header", "number", number, "err", err)
		return nil
	}
	return header
}

// freeze periodically moves the blocks older than the freezer threshold from
// the key-value store into the freezer.
func (fz *chainFreezer) freeze() {
	defer fz.wg.Done()
	defer logger.Info("Block freezer shutting down")

	var (
		backoff     bool
		triggered   chan struct{} // Used in tests
		compactFrom = fz.frozenCompacted()
	)
	timer := time.NewTimer(freezerRecheckInterval)
	defer timer.Stop()

	// The total blockscore is derived; an older version stored that of the
	// genesis, which is never frozen, too.
	if hash := kvGet(fz.dbm, database.CanonicalHashes, numberKey(0)); len(hash) != 0 {
		deleteTable(fz.dbm, database.TotalBlockScores, numHashKey(0, common.BytesToHash(hash)))
	}

	for !fz.closing() {
		if backoff {
			if triggered != nil {
				triggered <- struct{}{}
				triggered = nil
			}
			select {
			case <-timer.C:
				timer.Reset(freezerRecheckInterval)
			case triggered = <-fz.trigger:
			case <-fz.quit:
				return
			}
			backoff = false
		}
		_, n, err := fz.freezeOnce()
		if err != nil {
			logger.Error("Error in block freeze operation", "err", err)
		}
		if n == freezerBatchLimit {
			continue
		}
		// Once the blocks are caught up, the old tx lookup entries are slimmed
		// a batch at a time, so that freezing goes on in between. It is shorter
		// than the compaction below, so it goes first.
		if slimTxLookups(fz.dbm, fz.closing) {
			continue
		}
		// Deleted keys free disk space only once compacted, and the background
		// compaction rarely reaches old blocks. A compaction takes longer than
		// freezing its blocks, so the blocks a catch-up froze are compacted
		// once it is done.
		if end := fz.frozenBlocks(); end > compactFrom && end-compactFrom >= freezerCompactInterval {
			compactFrom = fz.compactFrozen(compactFrom, end-1)
		}
		backoff = true
	}
}

// TriggerFreeze runs a freeze round of the chain freezer of db and waits until
// the loop is idle again, for tests. It fails if the freeze loop does not run.
func TriggerFreeze(db database.Tables) error {
	fz := chainFreezerOf(db)
	if fz.trigger == nil {
		return errors.New("the freeze loop does not run")
	}
	done := make(chan struct{})
	select {
	case fz.trigger <- done:
	case <-time.After(10 * time.Second):
		return errors.New("the freeze loop did not accept the trigger")
	}
	select {
	case <-done:
		return nil
	case <-time.After(10 * time.Second):
		return errors.New("the freeze loop did not finish")
	}
}

// frozenCompacted returns the first frozen block whose key ranges are not
// compacted yet. The first time the freeze loop starts, it is the freezer head,
// stored at once: the compaction waits until the blocks are caught up, and a
// restart before then must not move its start up to the head of that time.
func (fz *chainFreezer) frozenCompacted() uint64 {
	if data := kvGet(fz.dbm, database.FrozenCompacted, nil); len(data) == 8 {
		return binary.BigEndian.Uint64(data)
	}
	frozen := fz.frozenBlocks()
	writeTable(fz.dbm, database.FrozenCompacted, nil, numberKey(frozen))
	return frozen
}

// freezeOnce freezes the next batch below the threshold and returns its first
// block number and size.
func (fz *chainFreezer) freezeOnce() (uint64, uint64, error) {
	fz.lock.Lock()
	defer fz.lock.Unlock()
	if fz.unfrozen.Load() {
		return 0, 0, nil
	}

	threshold, ok := fz.freezeThreshold()
	frozen := fz.frozenBlocks()
	if !ok || frozen > threshold {
		freezerLagGauge.Update(0)
		return 0, 0, nil
	}
	first, last := frozen, min(threshold, frozen+freezerBatchLimit-1)
	start := time.Now()
	if err := fz.freezeRange(first, last); err != nil {
		freezerLagGauge.Update(int64(threshold - frozen + 1))
		return 0, 0, err
	}
	elapsed := time.Since(start)
	freezeTimer.Update(elapsed)
	freezerLagGauge.Update(int64(threshold - last))
	logger.Info("Froze chain segment", "from", first, "to", last, "elapsed", common.PrettyDuration(elapsed))
	return first, last - first + 1, nil
}

// compactFrozen compacts the key ranges of the frozen blocks first to last in
// chunks of freezerCompactChunk blocks, storing after each chunk how far it
// got. It stops between chunks on shutdown and returns the first block left.
func (fz *chainFreezer) compactFrozen(first, last uint64) uint64 {
	for first <= last && !fz.closing() {
		end := min(last, first+freezerCompactChunk-1)
		start := time.Now()
		// The canonical hashes share the key range of the headers.
		for _, id := range []database.TableID{database.Headers, database.Bodies, database.Receipts} {
			if err := fz.dbm.CompactTable(id, numberKey(first), numberKey(end+1)); err != nil {
				logger.Warn("Failed to compact frozen blocks", "table", id, "from", first, "to", end, "err", err)
			}
		}
		elapsed := time.Since(start)
		freezeCompactTimer.Update(elapsed)
		logger.Info("Compacted frozen blocks", "from", first, "to", end, "elapsed", common.PrettyDuration(elapsed))
		first = end + 1
		writeTable(fz.dbm, database.FrozenCompacted, nil, numberKey(first))
	}
	return first
}

// freezeThreshold returns the highest block number that may be frozen.
func (fz *chainFreezer) freezeThreshold() (uint64, bool) {
	head, ok := headNumber(fz.dbm, database.HeadBlockHash)
	if !ok || head <= fz.threshold {
		return 0, false
	}
	return head - fz.threshold, true
}

// frozenBlock is a block in its key-value encoding.
type frozenBlock struct {
	hash                   common.Hash
	header, body, receipts []byte
	txs                    types.Transactions
}

// writeFrozen appends the n blocks from first that block returns to the
// freezer, flushes them and deletes them from the key-value store. The fields
// that can be derived are left out of the headers and receipts.
func (fz *chainFreezer) writeFrozen(first uint64, n int, block func(i int) (frozenBlock, error)) error {
	var parent common.Hash
	if first > 0 {
		parent = common.BytesToHash(fz.hash(first - 1))
	} else {
		fz.firstWarn.Do(func() {
			logger.Warn("Moving old blocks to the freezer for the first time. Once they are moved, this database can no longer be opened by versions without the freezer",
				"dir", fz.dir(), "threshold", fz.threshold)
		})
	}
	hashes := make([]common.Hash, n)
	_, err := fz.f.ModifyAncients(func(op ancient.AncientWriteOp) error {
		for i := range n {
			b, err := block(i)
			if err != nil {
				return err
			}
			number := first + uint64(i)
			for _, item := range []struct {
				table string
				data  []byte
			}{
				{freezerHashTable, b.hash[:]},
				{freezerHeaderTable, frozenHeader(number, parent, b.header)},
				{freezerBodiesTable, b.body},
				{freezerReceiptTable, frozenReceipts(b.hash, number, b.txs, b.receipts)},
			} {
				if err := op.AppendRaw(item.table, number, item.data); err != nil {
					return fmt.Errorf("can't write %s of block %d to freezer: %v", item.table, number, err)
				}
			}
			hashes[i], parent = b.hash, b.hash
		}
		return nil
	})
	if err != nil {
		return err
	}
	crit("Failed to flush frozen tables", fz.f.SyncAncient())
	// Remember the freezer before any block is gone from the key-value store.
	writeChainFreezerDir(fz.dbm, fz.dir())
	crit("Failed to delete frozen blocks", fz.deleteFrozenBlocks(first, hashes))
	frozenBlocksGauge.Update(int64(first) + int64(n))
	return nil
}

// freezeRange freezes the canonical blocks [first, last] of the key-value
// store. The genesis block is kept in the key-value store.
func (fz *chainFreezer) freezeRange(first, last uint64) error {
	db := fz.dbm
	n := int(last - first + 1)
	get, stop := readAhead(n, freezeReadWorkers, freezeReadAhead, func(i int) (frozenBlock, error) {
		number := first + uint64(i)
		hash := kvGet(db, database.CanonicalHashes, numberKey(number))
		if len(hash) == 0 {
			return frozenBlock{}, fmt.Errorf("canonical hash missing, can't freeze block %d", number)
		}
		b := frozenBlock{hash: common.BytesToHash(hash)}
		key := numHashKey(number, b.hash)
		b.header = kvGet(db, database.Headers, key)
		b.body = kvGet(db, database.Bodies, key)
		b.receipts = kvGet(db, database.Receipts, key)
		if len(b.header) == 0 || len(b.body) == 0 || len(b.receipts) == 0 {
			return frozenBlock{}, fmt.Errorf("header, body or receipts missing, can't freeze block %d", number)
		}
		var body types.Body
		if err := rlp.DecodeBytes(b.body, &body); err != nil {
			return frozenBlock{}, fmt.Errorf("invalid block body, can't freeze block %d: %v", number, err)
		}
		b.txs = body.Transactions
		return b, nil
	})
	err := fz.writeFrozen(first, n, get)
	stop()
	return err
}

type readResult struct {
	b   frozenBlock
	err error
}

// readAhead reads the blocks 0 to n-1 with read in workers goroutines, at most
// ahead blocks ahead of get, so that the reads of a batch wait on the disk
// together. get returns them and must be called in order; stop ends the reads
// and is called once get is done with them.
func readAhead(n, workers, ahead int, read func(i int) (frozenBlock, error)) (get func(i int) (frozenBlock, error), stop func()) {
	results := make([]chan readResult, n)
	for i := range results {
		results[i] = make(chan readResult, 1)
	}
	var (
		jobs   = make(chan int)
		tokens = make(chan struct{}, ahead)
		quit   = make(chan struct{})
		wg     sync.WaitGroup
	)
	wg.Add(1 + workers)
	go func() {
		defer wg.Done()
		defer close(jobs)
		for i := range n {
			select {
			case tokens <- struct{}{}:
			case <-quit:
				return
			}
			select {
			case jobs <- i:
			case <-quit:
				return
			}
		}
	}()
	for range workers {
		go func() {
			defer wg.Done()
			for i := range jobs {
				b, err := read(i)
				results[i] <- readResult{b, err}
			}
		}()
	}
	get = func(i int) (frozenBlock, error) {
		r := <-results[i]
		<-tokens
		return r.b, r.err
	}
	stop = func() {
		close(quit)
		wg.Wait()
	}
	return get, stop
}

// freezeSyncedBlocks writes the leading synced blocks that continue the
// freezer, are canonical and are more than the threshold below headHeader
// straight into the freezer, and returns how many it took. The caller writes
// the rest to the key-value store.
func (c *ChainDB) freezeSyncedBlocks(blocks types.Blocks, receipts []types.Receipts, headHeader uint64) (int, error) {
	fz := chainFreezerOf(c.db)
	if fz.f == nil || fz.readonly || fz.unfrozen.Load() || len(blocks) == 0 || headHeader <= fz.threshold {
		return 0, nil
	}
	limit := headHeader - fz.threshold
	first := blocks[0].NumberU64()
	if first == 0 || first > limit {
		return 0, nil
	}

	fz.lock.Lock()
	defer fz.lock.Unlock()

	// Catch up with the blocks synced before the head header was far enough ahead.
	for frozen := fz.frozenBlocks(); frozen < first; frozen = fz.frozenBlocks() {
		last := min(first-1, frozen+freezerBatchLimit-1)
		if err := fz.freezeRange(frozen, last); err != nil {
			logger.Warn("Cannot freeze synced blocks", "from", frozen, "to", last, "err", err)
			return 0, nil
		}
		logger.Info("Froze chain segment", "from", frozen, "to", last)
	}
	if fz.frozenBlocks() != first {
		return 0, nil
	}

	n := 0
	for ; n < len(blocks); n++ {
		number := blocks[n].NumberU64()
		if number != first+uint64(n) || number > limit {
			break
		}
		if canon := kvGet(c.db, database.CanonicalHashes, numberKey(number)); !bytes.Equal(canon, blocks[n].Hash().Bytes()) {
			break
		}
	}
	if n == 0 {
		return 0, nil
	}
	err := fz.writeFrozen(first, n, func(i int) (frozenBlock, error) {
		block := blocks[i]
		return frozenBlock{block.Hash(), encodeRLP(block.Header()), encodeRLP(block.Body()), encodeStorageReceipts(receipts[i]), block.Transactions()}, nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// deleteFrozenBlocks deletes the frozen canonical blocks from first, and the
// side chain blocks at the same heights, from the key-value store. The hash to
// number mappings of canonical blocks are kept.
func (fz *chainFreezer) deleteFrozenBlocks(first uint64, hashes []common.Hash) error {
	if len(hashes) == 0 {
		return nil
	}
	db := fz.dbm
	last := first + uint64(len(hashes)) - 1

	// Collected before the canonical headers are gone. Kaia has instant
	// finality, so there are normally none.
	var sideHashes []common.Hash
	var sideNumbers []uint64
	it := db.Table(database.Headers).NewIterator(nil, numberKey(first))
	for it.Next() {
		key := it.Key()
		if len(key) != 8+common.HashLength {
			continue
		}
		number := binary.BigEndian.Uint64(key)
		if number > last {
			break
		}
		if hash := common.BytesToHash(key[8:]); hash != hashes[number-first] {
			sideHashes = append(sideHashes, hash)
			sideNumbers = append(sideNumbers, number)
		}
	}
	it.Release()
	if err := it.Error(); err != nil {
		return err
	}

	hb := db.NewTablesBatch(database.Headers, database.CanonicalHashes, database.HeaderNumbers)
	bb, rb, tb := db.Table(database.Bodies).NewBatch(), db.Table(database.Receipts).NewBatch(), db.Table(database.TotalBlockScores).NewBatch()
	defer func() {
		hb.Release()
		for _, b := range []database.Batch{bb, rb, tb} {
			b.Release()
		}
	}()
	del := func(number uint64, hash common.Hash, canonical bool) error {
		key := numHashKey(number, hash)
		// The total blockscore is derived; an older version stored it.
		errs := []error{hb.Table(database.Headers).Delete(key), bb.Delete(key), rb.Delete(key), tb.Delete(key)}
		if canonical {
			errs = append(errs, hb.Table(database.CanonicalHashes).Delete(numberKey(number)))
		} else {
			errs = append(errs, hb.Table(database.HeaderNumbers).Delete(hash[:]))
		}
		return errors.Join(errs...)
	}
	for i, hash := range hashes {
		if number := first + uint64(i); number != 0 {
			if err := del(number, hash, true); err != nil {
				return err
			}
		}
	}
	for i, hash := range sideHashes {
		logger.Debug("Deleting side chain block below the freezer head", "number", sideNumbers[i], "hash", hash)
		if err := del(sideNumbers[i], hash, false); err != nil {
			return err
		}
	}
	// The header store goes last: a crash in between leaves the canonical
	// hashes, by which the leftovers are found and deleted on the next open.
	if _, err := database.WriteBatches(bb, rb, tb); err != nil {
		return err
	}
	if err := hb.Write(); err != nil {
		return err
	}
	cache := cacheOf(db)
	for _, hash := range sideHashes {
		cache.header.remove(hash)
		cache.body.remove(hash)
		cache.bodyRLP.remove(hash)
		cache.blockNumber.remove(hash)
	}
	return nil
}

// Unfreeze moves the frozen blocks back into the key-value store and empties
// the freezer, as if no block had been frozen, for a version without the
// freezer or to freeze them again. The derived headers are restored, and the
// receipts are copied as they are, as the key-value store reads them too. It
// stops freezing for good, so the database is to be closed after it. After a
// crash it can run again: the blocks are written again.
func Unfreeze(db database.DBManager, progress func(next, frozen uint64)) error {
	fz := chainFreezerOf(db)
	if fz.f == nil || fz.readonly {
		return errors.New("the block freezer is not open for writing")
	}
	fz.lock.Lock()
	defer fz.lock.Unlock()
	fz.unfrozen.Store(true)

	frozen := fz.frozenBlocks()
	read := func(kind string, first, n uint64) ([][]byte, error) {
		items, err := fz.f.AncientRange(kind, first, n, 0)
		if err == nil && uint64(len(items)) != n {
			err = fmt.Errorf("%d items from %d, want %d", len(items), first, n)
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", kind, err)
		}
		return items, nil
	}
	hb := db.NewTablesBatch(database.Headers, database.CanonicalHashes, database.HeaderNumbers)
	bb, rb := db.Table(database.Bodies).NewBatch(), db.Table(database.Receipts).NewBatch()
	defer func() {
		hb.Release()
		bb.Release()
		rb.Release()
	}()
	var parent common.Hash
	for first := uint64(0); first < frozen; first += freezerBatchLimit {
		n := min(freezerBatchLimit, frozen-first)
		var items [4][][]byte
		for i, kind := range []string{freezerHashTable, freezerHeaderTable, freezerBodiesTable, freezerReceiptTable} {
			var err error
			if items[i], err = read(kind, first, n); err != nil {
				return err
			}
		}
		for i := range n {
			number, hash := first+i, common.BytesToHash(items[0][i])
			if number > 0 {
				header := items[1][i]
				if len(header) != 0 && header[0] == derivedHeaderPrefix {
					var err error
					if header, err = decodeDerivedHeader(header[1:], number, parent); err != nil {
						return fmt.Errorf("frozen header %d: %w", number, err)
					}
				}
				key := numHashKey(number, hash)
				err := errors.Join(hb.Table(database.Headers).Put(key, header), hb.Table(database.CanonicalHashes).Put(numberKey(number), hash[:]),
					hb.Table(database.HeaderNumbers).Put(hash[:], numberKey(number)),
					bb.Put(key, items[2][i]), rb.Put(key, items[3][i]))
				if err != nil {
					return err
				}
				if _, err := database.WriteBatchesOverThreshold(hb, bb, rb); err != nil {
					return err
				}
			}
			parent = hash
		}
		if _, err := database.WriteBatches(bb, rb); err != nil {
			return err
		}
		if err := hb.Write(); err != nil {
			return err
		}
		hb.Reset()
		if progress != nil {
			progress(first+n, frozen)
		}
	}

	// Only once every block is in the key-value store.
	if err := fz.truncate(0); err != nil {
		return err
	}
	deleteTable(db, database.ChainFreezerDir, nil)
	deleteTable(db, database.FrozenCompacted, nil)
	cacheOf(db).clearHeaderChainCache()
	cacheOf(db).clearBlockChainCache()
	logger.Info("Moved the frozen blocks back into the key-value store", "blocks", frozen)
	return nil
}

// RestoreFreezerFormats writes again, once Unfreeze emptied the freezer, what
// this version stores its own way, for a version without the freezer: the
// total blockscore of every canonical block, the receipts in their storage
// form and the tx lookup entries with their block hash. After a crash it can
// run again. progress is called with the stage and the items it rewrote.
func RestoreFreezerFormats(db database.DBManager, progress func(stage string, n uint64)) error {
	if frozen := FrozenBlocks(db); frozen != 0 {
		return fmt.Errorf("the freezer still holds %d blocks, unfreeze them first", frozen)
	}
	if progress == nil {
		progress = func(string, uint64) {}
	}
	c := NewChainDB(db)
	genesis := c.readHeader(c.ReadCanonicalHash(0), 0)
	if genesis == nil || genesis.BlockScore == nil {
		return errors.New("genesis header missing")
	}
	// rewrite goes through the rows of src and puts what put returns for them
	// into dst, in batches.
	rewrite := func(stage string, src database.Database, dst database.Batch, put func(key, value []byte) error) error {
		it := src.NewIterator(nil, nil)
		defer it.Release()
		var n uint64
		for it.Next() {
			before := dst.ValueSize()
			if err := put(it.Key(), it.Value()); err != nil {
				return err
			}
			if dst.ValueSize() != before {
				n++
				if n%1_000_000 == 0 {
					progress(stage, n)
				}
			}
			if _, err := database.WriteBatchesOverThreshold(dst); err != nil {
				return err
			}
		}
		if err := it.Error(); err != nil {
			return err
		}
		if err := dst.Write(); err != nil {
			return err
		}
		dst.Reset()
		progress(stage, n)
		return nil
	}

	tds := db.Table(database.TotalBlockScores).NewBatch()
	defer tds.Release()
	if err := rewrite("total blockscores", db.Table(database.CanonicalHashes), tds, func(key, value []byte) error {
		number := binary.BigEndian.Uint64(key)
		td := encodeRLP(new(big.Int).Add(genesis.BlockScore, new(big.Int).SetUint64(number)))
		return tds.Put(numHashKey(number, common.BytesToHash(value)), td)
	}); err != nil {
		return err
	}

	receipts := db.Table(database.Receipts).NewBatch()
	defer receipts.Release()
	if err := rewrite("receipts", db.Table(database.Receipts), receipts, func(key, value []byte) error {
		if len(value) == 0 || (value[0] != derivedReceiptsPrefix && value[0] != slimReceiptsPrefix) {
			return nil
		}
		number := binary.BigEndian.Uint64(key)
		hash := common.BytesToHash(key[8:])
		decoded, err := decodeReceipts(value, hash, number, func() *types.Body { return c.readBody(hash, number) })
		if err != nil {
			return fmt.Errorf("receipts of block %d: %w", number, err)
		}
		return receipts.Put(common.CopyBytes(key), encodeStorageReceipts(decoded))
	}); err != nil {
		return err
	}

	lookups := db.Table(database.TxLookups).NewBatch()
	defer lookups.Release()
	return rewrite("tx lookup entries", db.Table(database.TxLookups), lookups, func(key, value []byte) error {
		var full txLookupEntry
		if rlp.DecodeBytes(value, &full) == nil {
			return nil
		}
		var slim slimTxLookupEntry
		if err := rlp.DecodeBytes(value, &slim); err != nil {
			return nil
		}
		hash := c.ReadCanonicalHash(slim.BlockIndex)
		if common.EmptyHash(hash) {
			return nil // a stale entry, which resolves to nothing either way
		}
		return lookups.Put(common.CopyBytes(key), encodeRLP(txLookupEntry{BlockHash: hash, BlockIndex: slim.BlockIndex, Index: slim.Index}))
	})
}

// slimTxLookupsDone is the value of SlimTxLookups once every entry is slim.
var slimTxLookupsDone = []byte{0}

// slimTxLookupsBatch is the number of tx lookup entries one call of
// slimTxLookups reads. Tests lower it.
var slimTxLookupsBatch = 1_000_000

// slimTxLookups rewrites up to slimTxLookupsBatch tx lookup entries that an
// older version wrote with the block hash without it, so that a chain synced
// before the freezer saves the space too. It reads the table in key order from
// where it stopped, as the keys are hashes, and returns whether entries are
// left. A slim entry is checked against the canonical block when it is read,
// so the entries need no check here.
func slimTxLookups(db database.DBManager, closing func() bool) bool {
	from, _ := readTable(db, database.SlimTxLookups, nil)
	if bytes.Equal(from, slimTxLookupsDone) {
		return false
	}
	if len(from) == 0 {
		logger.Info("Slimming transaction lookup entries")
	}
	start := time.Now()
	table := db.Table(database.TxLookups)
	it := table.NewIterator(nil, from)
	defer it.Release()
	batch := table.NewBatch()
	defer batch.Release()

	var (
		read, slimmed int
		next          []byte
	)
	for it.Next() {
		if read == slimTxLookupsBatch {
			next = common.CopyBytes(it.Key())
			break
		}
		read++
		var entry txLookupEntry
		if rlp.DecodeBytes(it.Value(), &entry) != nil {
			continue
		}
		slim := encodeRLP(slimTxLookupEntry{BlockIndex: entry.BlockIndex, Index: entry.Index})
		crit("Failed to store transaction lookup entry", batch.Put(common.CopyBytes(it.Key()), slim))
		slimmed++
		_, err := database.WriteBatchesOverThreshold(batch)
		crit("Failed to store transaction lookup entries", err)
	}
	crit("Failed to read transaction lookup entries", it.Error())
	crit("Failed to store transaction lookup entries", batch.Write())
	done := next == nil
	if done {
		next = slimTxLookupsDone
	}
	writeTable(db, database.SlimTxLookups, nil, next)
	logger.Info("Slimmed transaction lookup entries", "read", read, "slimmed", slimmed, "done", done, "elapsed", common.PrettyDuration(time.Since(start)))
	if done {
		compactTxLookups(db, closing)
	}
	return !done
}

// compactTxLookups compacts the tx lookup table, so that the entries the full
// ones were rewritten over free their space. It goes through the key space in
// 16 ranges and stops between them on shutdown, leaving the rest to the
// background compaction.
func compactTxLookups(db database.DBManager, closing func() bool) {
	start := time.Now()
	for i := 0; i < 16 && !closing(); i++ {
		// The keys whose hash starts with a byte from 16*i to 16*i+15.
		from, to := []byte{byte(16 * i)}, []byte{byte(16*i + 16)}
		if i == 15 {
			to = nil
		}
		if err := db.CompactTable(database.TxLookups, from, to); err != nil {
			logger.Warn("Failed to compact transaction lookup entries", "err", err)
			return
		}
	}
	logger.Info("Compacted transaction lookup entries", "elapsed", common.PrettyDuration(time.Since(start)))
}
