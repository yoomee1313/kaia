// Copyright 2026 The Kaia Authors
// This file is part of the Kaia library.
// The Kaia library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
// The Kaia library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
// You should have received a copy of the GNU Lesser General Public License
// along with the Kaia library. If not, see <http://www.gnu.org/licenses/>.

package blockchain

import (
	"bytes"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/database/ancient"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type freezerTestBlock struct {
	header   *types.Header
	body     *types.Body
	receipts types.Receipts
}

func (b *freezerTestBlock) hash() common.Hash { return b.header.Hash() }

// freezerTestConfig is a database and how its chain freezer is opened.
type freezerTestConfig struct {
	*database.DBConfig
	enable          bool
	threshold       uint64
	FreezerReadOnly bool
}

func newFreezerTestConfig(dir string, enable bool, threshold uint64) *freezerTestConfig {
	return &freezerTestConfig{
		DBConfig: &database.DBConfig{Dir: dir, DBType: database.LevelDB, NumStateTrieShards: 1},
		enable:   enable, threshold: threshold,
	}
}

// openFreezer opens the database of c and its chain freezer.
func openFreezer(c *freezerTestConfig) (database.DBManager, error) {
	dbm := database.NewDBManager(c.DBConfig)
	if err := OpenFreezer(dbm, FreezerConfig{Enable: c.enable, Threshold: c.threshold, ReadOnly: c.FreezerReadOnly}); err != nil {
		dbm.Close()
		return nil, err
	}
	return dbm, nil
}

func openFreezerTestDBM(t *testing.T, c *freezerTestConfig) database.DBManager {
	dbm, err := openFreezer(c)
	require.NoError(t, err)
	return dbm
}

func setFreezerCompactInterval(n uint64) func() {
	old := freezerCompactInterval
	freezerCompactInterval = n
	return func() { freezerCompactInterval = old }
}

func copyTestFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

var (
	freezerTestKey, _  = crypto.HexToECDSA("45a915e4d060149eb4365960e6a7a45f334393093061116b197e3240065ff2d8")
	freezerTestSigner  = types.LatestSignerForChainID(big.NewInt(18))
	freezerTestAddress = common.HexToAddress("0x1234")
)

func genReceipt(gasUsed int) *types.Receipt {
	log := &types.Log{Topics: []common.Hash{}, Data: []uint8{}, BlockNumber: uint64(gasUsed)}
	log.Topics = append(log.Topics, common.HexToHash(strconv.Itoa(gasUsed)))
	return &types.Receipt{
		TxHash:  common.HexToHash(strconv.Itoa(gasUsed)),
		GasUsed: uint64(gasUsed),
		Status:  types.ReceiptStatusSuccessful,
		Logs:    []*types.Log{log},
	}
}

func genTransaction(val uint64) (*types.Transaction, error) {
	return types.SignTx(types.NewTransaction(0, freezerTestAddress, big.NewInt(int64(val)), 0, big.NewInt(int64(val)), nil), freezerTestSigner, freezerTestKey)
}

// genFreezerTestBlock creates a block with one transaction and one receipt.
func genFreezerTestBlock(t *testing.T, number uint64, parent common.Hash, extra string) *freezerTestBlock {
	tx, err := genTransaction(number + 1)
	require.NoError(t, err)
	receipt := genReceipt(int(number) + 1)
	receipt.TxHash = tx.Hash()
	receipt.Bloom = types.CreateBloom(types.Receipts{receipt})
	return &freezerTestBlock{
		header: &types.Header{
			ParentHash: parent,
			Number:     new(big.Int).SetUint64(number),
			BlockScore: big.NewInt(1),
			Time:       new(big.Int).SetUint64(number),
			Extra:      []byte(extra),
		},
		body:     &types.Body{Transactions: types.Transactions{tx}},
		receipts: types.Receipts{receipt},
	}
}

// writeFreezerTestBlock stores a block the way the blockchain does.
func writeFreezerTestBlock(dbm database.DBManager, b *freezerTestBlock, canonical bool) {
	cdb := NewChainDB(dbm)
	hash, number := b.hash(), b.header.Number.Uint64()
	cdb.writeBlock(types.NewBlockWithHeader(b.header).WithBody(b.body.Transactions))
	cdb.writeReceipts(hash, number, b.receipts)
	if canonical {
		cdb.writeCanonicalHash(hash, number)
	}
}

// writeFreezerTestChain writes a canonical chain of n blocks and sets its head.
func writeFreezerTestChain(t *testing.T, dbm database.DBManager, n int) []*freezerTestBlock {
	blocks := make([]*freezerTestBlock, n)
	parent := common.Hash{}
	for i := range blocks {
		blocks[i] = genFreezerTestBlock(t, uint64(i), parent, "canonical")
		writeFreezerTestBlock(dbm, blocks[i], true)
		parent = blocks[i].hash()
	}
	NewChainDB(dbm).writeHeadBlockHash(parent)
	return blocks
}

// assertBlockReadable checks that every block read path returns the block.
func assertBlockReadable(t *testing.T, dbm database.DBManager, b *freezerTestBlock) {
	cdb := NewChainDB(dbm)
	hash, number := b.hash(), b.header.Number.Uint64()
	assert.Equal(t, hash, cdb.ReadCanonicalHash(number), "canonical hash %d", number)

	assert.True(t, cdb.hasHeader(hash, number), "has header %d", number)
	if header := cdb.readHeader(hash, number); assert.NotNil(t, header, "header %d", number) {
		assert.Equal(t, hash, header.Hash(), "header %d", number)
	}
	headerRLP, _ := rlp.EncodeToBytes(b.header)
	raw, _ := readTable(dbm, database.Headers, numHashKey(number, hash))
	assert.Equal(t, headerRLP, raw, "header rlp %d", number)
	if n := cdb.readHeaderNumber(hash); assert.NotNil(t, n, "header number %d", number) {
		assert.Equal(t, number, *n, "header number %d", number)
	}

	assert.True(t, cdb.hasBody(hash, number), "has body %d", number)
	bodyRLP, _ := rlp.EncodeToBytes(b.body)
	assert.Equal(t, bodyRLP, []byte(cdb.readBodyRLP(hash, &number)), "body rlp %d", number)
	assert.Equal(t, bodyRLP, []byte(cdb.readBodyRLPByHash(hash)), "body rlp by hash %d", number)

	assert.Equal(t, b.receipts, cdb.readReceipts(hash, number), "receipts %d", number)
	assert.Equal(t, b.receipts, cdb.readReceiptsByBlockHash(hash), "receipts by hash %d", number)

	if block := cdb.ReadBlockByNumber(number); assert.NotNil(t, block, "block %d", number) {
		assert.Equal(t, hash, block.Hash(), "block %d", number)
	}
	assert.Equal(t, new(big.Int).SetUint64(number+1), cdb.readTd(hash, number), "td %d", number)
}

// assertBlockFrozen checks that the block was deleted from the key-value store,
// except for the hash to number mapping, and the total blockscore an older
// version stored.
func assertBlockFrozen(t *testing.T, dbm database.DBManager, b *freezerTestBlock) {
	hash, number := b.hash(), b.header.Number.Uint64()
	assert.False(t, hasKV(dbm, database.CanonicalHashes, numberKey(number)), "kv canonical hash %d", number)
	assert.False(t, hasKV(dbm, database.Headers, numHashKey(number, hash)), "kv header %d", number)
	assert.False(t, hasKV(dbm, database.Bodies, numHashKey(number, hash)), "kv body %d", number)
	assert.False(t, hasKV(dbm, database.Receipts, numHashKey(number, hash)), "kv receipts %d", number)
	assert.True(t, hasKV(dbm, database.HeaderNumbers, hash[:]), "kv header number %d", number)
	assert.False(t, hasKV(dbm, database.TotalBlockScores, numHashKey(number, hash)), "kv td %d", number)
}

func assertBlockInKV(t *testing.T, dbm database.DBManager, b *freezerTestBlock) {
	hash, number := b.hash(), b.header.Number.Uint64()
	assert.True(t, hasKV(dbm, database.CanonicalHashes, numberKey(number)), "kv canonical hash %d", number)
	assert.True(t, hasKV(dbm, database.Headers, numHashKey(number, hash)), "kv header %d", number)
	assert.True(t, hasKV(dbm, database.Bodies, numHashKey(number, hash)), "kv body %d", number)
	assert.True(t, hasKV(dbm, database.Receipts, numHashKey(number, hash)), "kv receipts %d", number)
}

// TestFreezer_FreezeAndRead checks that the freeze loop moves old blocks out of
// the key-value store and that every read path falls through to the freezer.
func TestFreezer_FreezeAndRead(t *testing.T) {
	const (
		numBlocks = 20
		threshold = 5
		frozen    = numBlocks - threshold // blocks [0, head-threshold] are frozen
	)
	dir := t.TempDir()
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(dir, true, threshold))

	blocks := writeFreezerTestChain(t, dbm, numBlocks)
	side := genFreezerTestBlock(t, 3, blocks[2].hash(), "side")
	writeFreezerTestBlock(dbm, side, false)

	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(frozen), FrozenBlocks(dbm))
	assert.Equal(t, int64(frozen), frozenBlocksGauge.Value())
	assert.Equal(t, int64(0), freezerLagGauge.Value())

	// The genesis block stays in the key-value store.
	assertBlockInKV(t, dbm, blocks[0])
	for _, b := range blocks[1:frozen] {
		assertBlockFrozen(t, dbm, b)
	}
	for _, b := range blocks[frozen:] {
		assertBlockInKV(t, dbm, b)
	}
	// The side chain block at a frozen height is deleted entirely.
	assert.False(t, hasKV(dbm, database.Headers, numHashKey(3, side.hash())))
	assert.False(t, hasKV(dbm, database.HeaderNumbers, side.hash().Bytes()))
	assert.False(t, hasKV(dbm, database.Bodies, numHashKey(3, side.hash())))
	assert.False(t, hasKV(dbm, database.Receipts, numHashKey(3, side.hash())))

	// Reads work with warm caches and after reopening with cold caches.
	for _, b := range blocks {
		assertBlockReadable(t, dbm, b)
	}
	dbm.Close()

	dbm = openFreezerTestDBM(t, newFreezerTestConfig(dir, true, threshold))
	defer dbm.Close()
	require.Equal(t, uint64(frozen), FrozenBlocks(dbm))
	for _, b := range blocks {
		assertBlockReadable(t, dbm, b)
	}

	// A frozen item is only returned for the canonical hash.
	fake := common.HexToHash("0xdeadbeef")
	assert.False(t, NewChainDB(dbm).hasHeader(fake, 5))
	assert.Nil(t, NewChainDB(dbm).readHeader(fake, 5))
	assert.False(t, NewChainDB(dbm).hasBlock(fake, 5))
	assert.Nil(t, NewChainDB(dbm).readBodyRLP(fake, u64p(5)))
	assert.Nil(t, NewChainDB(dbm).readReceipts(fake, 5))
	assert.Nil(t, NewChainDB(dbm).readHeader(side.hash(), 3))
	assert.False(t, hasKV(dbm, database.Headers, numHashKey(6, blocks[5].hash()))) // canonical hash, wrong number
	_, err := dbm.Table(database.Headers).Get(numHashKey(6, blocks[5].hash()))
	assert.True(t, database.IsNotFound(err))

	// New blocks advance the freezer on the next cycle.
	parent := blocks[numBlocks-1].hash()
	for i := numBlocks; i < numBlocks+10; i++ {
		b := genFreezerTestBlock(t, uint64(i), parent, "canonical")
		writeFreezerTestBlock(dbm, b, true)
		blocks = append(blocks, b)
		parent = b.hash()
	}
	NewChainDB(dbm).writeHeadBlockHash(parent)
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(frozen+10), FrozenBlocks(dbm))
	for _, b := range blocks[frozen : frozen+10] {
		assertBlockFrozen(t, dbm, b)
		assertBlockReadable(t, dbm, b)
	}
}

// TestFreezer_BelowThreshold checks that nothing is frozen until the chain is
// longer than the threshold.
func TestFreezer_BelowThreshold(t *testing.T) {
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(t.TempDir(), true, 10))
	defer dbm.Close()

	blocks := writeFreezerTestChain(t, dbm, 11) // head = 10 = threshold
	require.NoError(t, TriggerFreeze(dbm))
	assert.Equal(t, uint64(0), FrozenBlocks(dbm))
	for _, b := range blocks {
		assertBlockInKV(t, dbm, b)
	}
}

// blockDBSize returns the on-disk size of the header, body and receipts databases.
func blockDBSize(t *testing.T, dir string) int64 {
	var size int64
	for _, name := range []string{"header", "body", "receipts"} {
		err := filepath.Walk(filepath.Join(dir, name), func(_ string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				size += info.Size()
			}
			return err
		})
		require.NoError(t, err)
	}
	return size
}

// TestFreezer_Compaction checks that the freeze loop compacts the key ranges
// of the frozen blocks once enough blocks are frozen, so that their space is
// freed.
func TestFreezer_Compaction(t *testing.T) {
	const (
		numBlocks = 1000
		threshold = 10
	)
	defer setFreezerCompactInterval(500)()

	// Start from compacted tables, as a node does whose blocks are old. The
	// sizes are taken with the database closed, when the obsolete table files
	// of the compaction are removed.
	dir := t.TempDir()
	dbc := newFreezerTestConfig(dir, true, threshold)
	dbm := openFreezerTestDBM(t, dbc)
	writeFreezerTestChain(t, dbm, numBlocks)
	for _, id := range []database.TableID{database.Headers, database.Bodies, database.Receipts} {
		require.NoError(t, dbm.CompactTable(id, nil, nil))
	}
	dbm.Close()
	before := blockDBSize(t, dir)

	// The loop starts a round as soon as the database is opened.
	compactions := freezeCompactTimer.Count()
	dbm = openFreezerTestDBM(t, dbc)
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(numBlocks-threshold), FrozenBlocks(dbm))
	assert.Equal(t, compactions+1, freezeCompactTimer.Count())
	dbm.Close()
	after := blockDBSize(t, dir)

	// The total difficulty and the hash to number mappings of the frozen
	// blocks stay, so not everything is freed. Without the compaction, the size
	// grows because of the deletion markers.
	assert.Less(t, after, before/4, "block DB size before %d, after %d", before, after)
}

// TestFreezer_CompactionAfterRestart checks that the compaction of the blocks
// frozen while catching up starts where the first freeze loop started, also
// after a restart before it ran.
func TestFreezer_CompactionAfterRestart(t *testing.T) {
	restore := setFreezerCompactInterval(1 << 40) // not while the blocks are frozen
	defer restore()

	dir := t.TempDir()
	dbc := newFreezerTestConfig(dir, true, 10)
	dbm := openFreezerTestDBM(t, dbc)
	writeFreezerTestChain(t, dbm, 100)
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(90), FrozenBlocks(dbm))
	require.Equal(t, uint64(0), chainFreezerOf(dbm).frozenCompacted(), "the start of the first loop is kept")
	dbm.Close()

	setFreezerCompactInterval(50)
	compactions := freezeCompactTimer.Count()
	dbm = openFreezerTestDBM(t, dbc)
	defer dbm.Close()
	require.NoError(t, TriggerFreeze(dbm))
	assert.Equal(t, compactions+1, freezeCompactTimer.Count(), "the blocks frozen before the restart are compacted")
	assert.Equal(t, uint64(90), chainFreezerOf(dbm).frozenCompacted())
}

func TestFreezer_CloseTwice(t *testing.T) {
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(t.TempDir(), true, 10))
	writeFreezerTestChain(t, dbm, 12)
	require.NoError(t, TriggerFreeze(dbm))
	assert.Equal(t, uint64(2), FrozenBlocks(dbm))

	dbm.Close()
	assert.NotPanics(t, dbm.Close)
}

// TestFreezer_Pause checks that no block is frozen while the freezer is paused.
func TestFreezer_Pause(t *testing.T) {
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(t.TempDir(), true, 5))
	defer dbm.Close()
	blocks := writeFreezerTestChain(t, dbm, 20)

	frozen, resume := chainFreezerOf(dbm).pause()
	assert.Equal(t, uint64(0), frozen)
	done := make(chan struct{})
	chainFreezerOf(dbm).trigger <- done
	select {
	case <-done:
		t.Fatal("freeze round finished while the freezer was paused")
	case <-time.After(200 * time.Millisecond):
	}
	assert.Equal(t, uint64(0), FrozenBlocks(dbm))
	for _, b := range blocks {
		assertBlockInKV(t, dbm, b)
	}

	resume()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("freeze loop did not finish after resume")
	}
	assert.Equal(t, uint64(15), FrozenBlocks(dbm))
}

// TestFreezer_InterruptedBatch simulates a crash after a batch was flushed to
// the freezer but before it was deleted from the key-value store. Reopening
// finishes the deletion.
func TestFreezer_InterruptedBatch(t *testing.T) {
	dir := t.TempDir()
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(dir, false, 0))
	blocks := writeFreezerTestChain(t, dbm, 20)
	dbm.Close()

	// Freeze blocks [0, 10) without touching the key-value store.
	f, err := ancient.NewFreezer(filepath.Join(dir, database.DefaultAncientDirName, chainFreezerName), "", false, ancient.DefaultTableSize, chainFreezerTables)
	require.NoError(t, err)
	_, err = f.ModifyAncients(func(op ancient.AncientWriteOp) error {
		for _, b := range blocks[:10] {
			hash, number := b.hash(), b.header.Number.Uint64()
			headerRLP, _ := rlp.EncodeToBytes(b.header)
			bodyRLP, _ := rlp.EncodeToBytes(b.body)
			storageReceipts := []*types.ReceiptForStorage{(*types.ReceiptForStorage)(b.receipts[0])}
			receiptsRLP, _ := rlp.EncodeToBytes(storageReceipts)
			require.NoError(t, op.AppendRaw(freezerHashTable, number, hash[:]))
			require.NoError(t, op.AppendRaw(freezerHeaderTable, number, headerRLP))
			require.NoError(t, op.AppendRaw(freezerBodiesTable, number, bodyRLP))
			require.NoError(t, op.AppendRaw(freezerReceiptTable, number, receiptsRLP))
		}
		return nil
	})
	require.NoError(t, err)
	require.NoError(t, f.SyncAncient())
	require.NoError(t, f.Close())

	// The threshold keeps the freeze loop from moving anything else.
	dbm = openFreezerTestDBM(t, newFreezerTestConfig(dir, true, 100))
	defer dbm.Close()
	require.Equal(t, uint64(10), FrozenBlocks(dbm))
	assertBlockInKV(t, dbm, blocks[0])
	for _, b := range blocks[1:10] {
		assertBlockFrozen(t, dbm, b)
	}
	for _, b := range blocks[10:] {
		assertBlockInKV(t, dbm, b)
	}
	for _, b := range blocks {
		assertBlockReadable(t, dbm, b)
	}
}

// TestFreezer_InterruptedDelete checks that the blocks of a batch whose
// deletion from the key-value store stopped after the bodies and receipts,
// before the headers, are deleted when the database is opened.
func TestFreezer_InterruptedDelete(t *testing.T) {
	dir := t.TempDir()
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(dir, true, 10))
	blocks := writeFreezerTestChain(t, dbm, 20)
	require.NoError(t, TriggerFreeze(dbm))
	frozen := FrozenBlocks(dbm)
	require.Greater(t, frozen, uint64(2))
	// Put back the headers of the frozen blocks, as if their store was not
	// written yet.
	for _, b := range blocks[1:frozen] {
		NewChainDB(dbm).writeHeader(b.header)
		NewChainDB(dbm).writeCanonicalHash(b.hash(), b.header.Number.Uint64())
	}
	dbm.Close()

	dbm = openFreezerTestDBM(t, newFreezerTestConfig(dir, true, 100))
	defer dbm.Close()
	require.Equal(t, frozen, FrozenBlocks(dbm))
	for _, b := range blocks[1:frozen] {
		assertBlockFrozen(t, dbm, b)
	}
	for _, b := range blocks {
		assertBlockReadable(t, dbm, b)
	}
}

// copyFreezerTestDir copies the freezer files in src to a new directory dst.
func copyFreezerTestDir(t *testing.T, src, dst string) {
	require.NoError(t, os.MkdirAll(dst, 0o755))
	entries, err := os.ReadDir(src)
	require.NoError(t, err)
	for _, e := range entries {
		if e.Name() != "FLOCK" {
			require.NoError(t, copyTestFile(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())))
		}
	}
}

// TestFreezer_InterruptedRewind checks that frozen blocks above the head
// header, left behind by a rewind that stopped before it truncated the
// freezer, are removed when the database is opened, but not in read-only mode.
func TestFreezer_InterruptedRewind(t *testing.T) {
	const (
		numBlocks = 20
		threshold = 5
		frozen    = numBlocks - threshold // blocks [0, head-threshold] are frozen
		head      = 8
	)
	dir := t.TempDir()
	dbc := newFreezerTestConfig(dir, true, threshold)
	dbm := openFreezerTestDBM(t, dbc)
	blocks := writeFreezerTestChain(t, dbm, numBlocks)
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(frozen), FrozenBlocks(dbm))

	// The rewind moved the head markers and stopped.
	NewChainDB(dbm).writeHeadHeaderHash(blocks[head].hash())
	NewChainDB(dbm).writeHeadBlockHash(blocks[head].hash())
	dbm.Close()

	readOnly := newFreezerTestConfig(dir, false, threshold)
	readOnly.FreezerReadOnly = true
	dbm = openFreezerTestDBM(t, readOnly)
	assert.Equal(t, uint64(frozen), FrozenBlocks(dbm))
	dbm.Close()

	dbm = openFreezerTestDBM(t, dbc)
	defer dbm.Close()
	assert.Equal(t, uint64(head+1), FrozenBlocks(dbm))
	for _, b := range blocks[:head+1] {
		assertBlockReadable(t, dbm, b)
	}
	for _, b := range blocks[head+1 : frozen] {
		assert.Empty(t, NewChainDB(dbm).ReadCanonicalHash(b.header.Number.Uint64()), "block %d", b.header.Number)
		assert.Nil(t, NewChainDB(dbm).readHeader(b.hash(), b.header.Number.Uint64()), "block %d", b.header.Number)
	}
}

// TestFreezer_RequiredAfterFreezing checks that a database whose blocks were
// frozen cannot be opened without the freezer or with an empty freezer.
func TestFreezer_RequiredAfterFreezing(t *testing.T) {
	dir := t.TempDir()
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(dir, true, 5))
	writeFreezerTestChain(t, dbm, 10)
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(5), FrozenBlocks(dbm))
	dbm.Close()

	open := func(c *freezerTestConfig) error {
		dbm, err := openFreezer(c)
		if err == nil {
			dbm.Close()
		}
		return err
	}
	assert.ErrorContains(t, open(newFreezerTestConfig(dir, false, 5)), "the freezer is disabled")

	emptyDBC := newFreezerTestConfig(dir, true, 5)
	emptyDBC.AncientDir = t.TempDir()
	assert.ErrorContains(t, open(emptyDBC), "is empty")

	// An older copy of the freezer leaves a hole before the key-value store.
	staleRoot := t.TempDir()
	copyFreezerTestDir(t, filepath.Join(dir, database.DefaultAncientDirName, chainFreezerName), filepath.Join(staleRoot, chainFreezerName))
	dbm = openFreezerTestDBM(t, newFreezerTestConfig(dir, true, 5))
	parent := NewChainDB(dbm).ReadHeadBlockHash()
	for i := 10; i < 15; i++ {
		b := genFreezerTestBlock(t, uint64(i), parent, "canonical")
		writeFreezerTestBlock(dbm, b, true)
		parent = b.hash()
	}
	NewChainDB(dbm).writeHeadBlockHash(parent)
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(10), FrozenBlocks(dbm))
	dbm.Close()
	staleDBC := newFreezerTestConfig(dir, true, 5)
	staleDBC.AncientDir = staleRoot
	assert.ErrorContains(t, open(staleDBC), "older than the chain")

	// The freezer directory can be moved, e.g. to another disk.
	movedRoot := filepath.Join(t.TempDir(), "moved")
	require.NoError(t, os.Rename(filepath.Join(dir, database.DefaultAncientDirName), movedRoot))
	movedDBC := newFreezerTestConfig(dir, true, 5)
	movedDBC.AncientDir = movedRoot
	assert.NoError(t, open(movedDBC))
}

// TestFreezer_ReadOnly checks that a tool can read frozen blocks without
// enabling the freezer, and that it never freezes blocks itself.
func TestFreezer_ReadOnly(t *testing.T) {
	dir := t.TempDir()
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(dir, true, 5))
	blocks := writeFreezerTestChain(t, dbm, 10)
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(5), FrozenBlocks(dbm))
	dbm.Close()

	readOnly := func(ancientDir string) *freezerTestConfig {
		dbc := newFreezerTestConfig(dir, false, 1)
		dbc.FreezerReadOnly = true
		dbc.AncientDir = ancientDir
		return dbc
	}
	dbm = openFreezerTestDBM(t, readOnly(""))
	assert.Equal(t, uint64(5), FrozenBlocks(dbm))
	assert.False(t, (chainFreezerOf(dbm).trigger != nil), "no freeze loop")
	for _, b := range blocks {
		assertBlockReadable(t, dbm, b)
	}
	for _, b := range blocks[5:] {
		assertBlockInKV(t, dbm, b) // threshold 1 is ignored
	}
	dbm.Close()

	// A moved freezer is found with the ancient directory.
	movedRoot := filepath.Join(t.TempDir(), "moved")
	require.NoError(t, os.Rename(filepath.Join(dir, database.DefaultAncientDirName), movedRoot))
	dbm = openFreezerTestDBM(t, readOnly(movedRoot))
	assert.Equal(t, uint64(5), FrozenBlocks(dbm))
	assertBlockReadable(t, dbm, blocks[1])
	dbm.Close()

	// Without frozen blocks, read-only mode opens no freezer.
	noFrozen := newFreezerTestConfig(t.TempDir(), false, 0)
	noFrozen.FreezerReadOnly = true
	dbm = openFreezerTestDBM(t, noFrozen)
	assert.False(t, (chainFreezerOf(dbm).f != nil))
	dbm.Close()
}

// TestFreezer_Migration checks that a DB migration copies the freezer and that
// the migrated database reads frozen blocks from its own copy.
func TestFreezer_Migration(t *testing.T) {
	srcDir := t.TempDir()
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(srcDir, true, 5))
	blocks := writeFreezerTestChain(t, dbm, 10)
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(5), FrozenBlocks(dbm))
	dbm.Close()

	srcDBC := newFreezerTestConfig(srcDir, false, 0)
	srcDBC.FreezerReadOnly = true
	src := openFreezerTestDBM(t, srcDBC)

	// A destination that cannot hold the freezer is refused before copying.
	single := database.NewDBManager(&database.DBConfig{Dir: t.TempDir(), DBType: database.LevelDB, SingleDB: true, NumStateTrieShards: 1})
	assert.ErrorContains(t, src.StartDBMigration(single), "does not support freezers")
	single.Close()

	dstDir := t.TempDir()
	dst := openFreezerTestDBM(t, newFreezerTestConfig(dstDir, false, 0))
	require.NoError(t, src.StartDBMigration(dst))
	src.Close()
	dst.Close()

	// The source freezer is no longer needed.
	require.NoError(t, os.RemoveAll(filepath.Join(srcDir, database.DefaultAncientDirName)))
	dst = openFreezerTestDBM(t, newFreezerTestConfig(dstDir, true, 5))
	defer dst.Close()
	assert.Equal(t, uint64(5), FrozenBlocks(dst))
	for _, b := range blocks {
		assertBlockReadable(t, dst, b)
	}
}

// TestFreezer_ReadError checks that a failing freezer read is counted rather
// than silently reported as a missing block.
func TestFreezer_ReadError(t *testing.T) {
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(t.TempDir(), true, 5))
	defer dbm.Close()
	blocks := writeFreezerTestChain(t, dbm, 10)
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(5), FrozenBlocks(dbm))

	// Reads of blocks that are not frozen never touch the freezer.
	before := freezerReadErrorCounter.Count()
	assert.Nil(t, NewChainDB(dbm).readHeader(common.HexToHash("0xdead"), 100))
	assert.Equal(t, before, freezerReadErrorCounter.Count())

	// Simulate a freezer that can no longer be read.
	require.NoError(t, chainFreezerOf(dbm).f.Close())
	cacheOf(dbm).clearHeaderChainCache()
	cacheOf(dbm).clearBlockChainCache()
	assert.Nil(t, NewChainDB(dbm).readBodyRLP(blocks[2].hash(), u64p(2)))
	assert.Greater(t, freezerReadErrorCounter.Count(), before)
	assertBlockInKV(t, dbm, blocks[7])
	assertBlockReadable(t, dbm, blocks[7])
}

// TestFreezer_Unsupported checks that databases without freezer support open
// without it.
func TestFreezer_Unsupported(t *testing.T) {
	for _, dbc := range []*database.DBConfig{
		{DBType: database.MemoryDB},
		{Dir: t.TempDir(), DBType: database.LevelDB, SingleDB: true},
	} {
		dbm := openFreezerTestDBM(t, &freezerTestConfig{DBConfig: dbc, enable: true})
		assert.False(t, (chainFreezerOf(dbm).f != nil), "DBType %s, single %v", dbc.DBType, dbc.SingleDB)
		dbm.Close()
	}
}

// TestFreezer_DerivedHeaders checks that the freeze loop stores headers in the
// derived format and reads them back.
func TestFreezer_DerivedHeaders(t *testing.T) {
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(t.TempDir(), true, 2))
	defer dbm.Close()
	blocks := writeFreezerTestChain(t, dbm, 8)
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(6), FrozenBlocks(dbm))

	for _, b := range blocks[:6] {
		number := b.header.Number.Uint64()
		item, err := chainFreezerOf(dbm).f.Ancient(freezerHeaderTable, number)
		require.NoError(t, err)
		if number == 0 {
			assert.NotEqual(t, byte(0x02), item[0])
			continue
		}
		assert.Equal(t, byte(0x02), item[0], "header %d", number)
		want, _ := rlp.EncodeToBytes(b.header)
		got, _ := readTable(dbm, database.Headers, numHashKey(number, b.hash()))
		assert.Equal(t, want, got, "header %d", number)
		assert.Equal(t, b.hash(), NewChainDB(dbm).readHeader(b.hash(), number).Hash(), "header %d", number)
	}
}

// TestFreezer_RestoreFormats checks that after Unfreeze the total blockscores,
// the receipts in their storage form, the tx lookup entries with their block
// hash are written again, as a
// version without the freezer reads them.
func TestFreezer_RestoreFormats(t *testing.T) {
	dir := t.TempDir()
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(dir, true, 2))
	defer dbm.Close()
	blocks := writeFreezerTestChain(t, dbm, 10)
	var want []types.Receipts
	for _, b := range blocks {
		block := types.NewBlockWithHeader(b.header).WithBody(b.body.Transactions)
		NewChainDB(dbm).writeBlockReceipts(block, b.receipts) // the slim form of this version
		NewChainDB(dbm).writeTxLookupEntries(block)
		want = append(want, NewChainDB(dbm).readReceipts(b.hash(), b.header.Number.Uint64()))
	}
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(8), FrozenBlocks(dbm))

	require.Error(t, RestoreFreezerFormats(dbm, nil), "not before unfreezing")
	require.NoError(t, Unfreeze(dbm, nil))
	stages := make(map[string]uint64)
	require.NoError(t, RestoreFreezerFormats(dbm, func(stage string, n uint64) { stages[stage] = n }))
	assert.Equal(t, uint64(10), stages["total blockscores"])
	assert.Equal(t, uint64(10), stages["receipts"])
	assert.Equal(t, uint64(10), stages["tx lookup entries"]) // one transaction in every test block

	misc := dbm.Table(database.TotalBlockScores)
	for i, b := range blocks {
		hash, n := b.hash(), b.header.Number.Uint64()
		data, err := misc.Get(numHashKey(n, hash))
		require.NoError(t, err, "td %d", n)
		var td big.Int
		require.NoError(t, rlp.DecodeBytes(data, &td))
		assert.Equal(t, n+1, td.Uint64(), "td %d", n)

		raw, _ := dbm.Table(database.Receipts).Get(numHashKey(n, hash))
		require.NotEmpty(t, raw)
		assert.GreaterOrEqual(t, raw[0], byte(0xc0), "receipts %d in their storage form", n)
		var storage []*types.ReceiptForStorage
		require.NoError(t, rlp.DecodeBytes(raw, &storage), "receipts %d", n)
		assert.Equal(t, len(want[i]), len(NewChainDB(dbm).readReceipts(hash, n)))
		for j, r := range NewChainDB(dbm).readReceipts(hash, n) {
			assert.Equal(t, want[i][j].TxHash, r.TxHash)
			assert.Equal(t, want[i][j].GasUsed, r.GasUsed)
			assert.Equal(t, want[i][j].Status, r.Status)
		}
		for _, tx := range b.body.Transactions {
			full, _ := readTxLookupRaw(t, dbm, tx.Hash())
			assert.True(t, full, "tx lookup entry of block %d with its block hash", n)
		}
	}

	// Once more, as after a crash.
	require.NoError(t, RestoreFreezerFormats(dbm, nil))
}

// TestFreezer_DerivedTd checks that the freezer deletes the total blockscores
// an older version stored, of the genesis once it starts and of the blocks it
// freezes, and that the total blockscore of a block is still that of the
// genesis plus the number.
func TestFreezer_DerivedTd(t *testing.T) {
	dir := t.TempDir()
	// The keys of an older version.
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(dir, false, 0))
	blocks := writeFreezerTestChain(t, dbm, 8)
	misc := dbm.Table(database.TotalBlockScores)
	for _, b := range blocks {
		number := b.header.Number.Uint64()
		data, err := rlp.EncodeToBytes(new(big.Int).SetUint64(number + 1))
		require.NoError(t, err)
		require.NoError(t, misc.Put(numHashKey(number, b.hash()), data))
	}
	dbm.Close()

	dbm = openFreezerTestDBM(t, newFreezerTestConfig(dir, true, 2))
	defer dbm.Close()
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(6), FrozenBlocks(dbm))

	for _, b := range blocks {
		hash, number := b.hash(), b.header.Number.Uint64()
		assert.Equal(t, number >= 6, hasKV(dbm, database.TotalBlockScores, numHashKey(number, hash)), "kv td %d", number)
		assert.Equal(t, new(big.Int).SetUint64(number+1), NewChainDB(dbm).readTd(hash, number), "td %d", number)
	}
	// Not for another hash at a frozen height.
	assert.Nil(t, NewChainDB(dbm).readTd(common.HexToHash("0x01"), 4))
}

func readTxLookupRaw(t *testing.T, dbm database.DBManager, txHash common.Hash) (full bool, slim bool) {
	data, _ := dbm.Table(database.TxLookups).Get(txHash[:])
	require.NotEmpty(t, data)
	var entry txLookupEntry
	if rlp.DecodeBytes(data, &entry) == nil {
		return true, false
	}
	var s slimTxLookupEntry
	require.NoError(t, rlp.DecodeBytes(data, &s))
	return false, true
}

// TestFreezer_SlimTxLookups checks that tx lookup entries are written without
// the block hash, that the freezer rewrites the full entries an older version
// wrote for the blocks it freezes, and that both kinds resolve.
func TestFreezer_SlimTxLookups(t *testing.T) {
	dir := t.TempDir()
	// Full entries, as an older version wrote them.
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(dir, false, 0))
	blocks := writeFreezerTestChain(t, dbm, 8)
	for _, b := range blocks {
		block := types.NewBlockWithHeader(b.header).WithBody(b.body.Transactions)
		for i, tx := range block.Transactions() {
			data, err := rlp.EncodeToBytes(txLookupEntry{BlockHash: block.Hash(), BlockIndex: block.NumberU64(), Index: uint64(i)})
			require.NoError(t, err)
			require.NoError(t, dbm.Table(database.TxLookups).Put(tx.Hash().Bytes(), data))
		}
		full, _ := readTxLookupRaw(t, dbm, b.body.Transactions[0].Hash())
		require.True(t, full)
	}
	dbm.Close()

	// New entries are slim, and the frozen blocks' entries are rewritten.
	dbm = openFreezerTestDBM(t, newFreezerTestConfig(dir, true, 2))
	defer dbm.Close()
	parent := blocks[len(blocks)-1].hash()
	for i := 8; i < 10; i++ {
		b := genFreezerTestBlock(t, uint64(i), parent, "canonical")
		writeFreezerTestBlock(dbm, b, true)
		NewChainDB(dbm).writeTxLookupEntries(types.NewBlockWithHeader(b.header).WithBody(b.body.Transactions))
		blocks = append(blocks, b)
		parent = b.hash()
	}
	NewChainDB(dbm).writeHeadBlockHash(parent)
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(8), FrozenBlocks(dbm))

	for _, b := range blocks[1:] {
		hash, number := b.hash(), b.header.Number.Uint64()
		txHash := b.body.Transactions[0].Hash()
		_, slim := readTxLookupRaw(t, dbm, txHash)
		// Blocks 1-7 were frozen and rewritten; 8 and 9 were written slim.
		assert.True(t, slim, "slim entry %d", number)

		gotHash, gotNumber, index := NewChainDB(dbm).readTxLookupEntry(txHash)
		assert.Equal(t, hash, gotHash, "block hash %d", number)
		assert.Equal(t, number, gotNumber)
		assert.Equal(t, uint64(0), index)
		tx, _, _, _ := NewChainDB(dbm).readTxAndLookupInfo(txHash)
		if assert.NotNil(t, tx, "tx %d", number) {
			assert.Equal(t, txHash, tx.Hash())
		}
	}

	// A slim entry whose block does not hold the transaction resolves to nothing.
	stale := common.HexToHash("0x5a1e")
	data, _ := rlp.EncodeToBytes(slimTxLookupEntry{BlockIndex: 3, Index: 0})
	require.NoError(t, dbm.Table(database.TxLookups).Put(stale[:], data))
	gotHash, _, _ := NewChainDB(dbm).readTxLookupEntry(stale)
	assert.Equal(t, common.Hash{}, gotHash)
}

// TestFreezer_SlimReceipts checks that the freeze loop stores receipts in the
// derived format when they match their block, in the slim format otherwise,
// and that both read back as they were written.
func TestFreezer_SlimReceipts(t *testing.T) {
	dir := t.TempDir()
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(dir, true, 2))
	defer dbm.Close()

	blocks := writeFreezerTestChain(t, dbm, 6)
	// The logs of the test chain carry another block number, so they are frozen
	// in the slim format. Block 2 gets receipts that match it.
	b := blocks[2]
	receipts := genDerivableReceipts(b.hash(), 2, b.body.Transactions)
	NewChainDB(dbm).writeReceipts(b.hash(), 2, receipts)
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(4), FrozenBlocks(dbm))

	for _, fb := range blocks[1:4] {
		number := fb.header.Number.Uint64()
		item, err := chainFreezerOf(dbm).f.Ancient(freezerReceiptTable, number)
		require.NoError(t, err)
		want, wantReceipts := byte(slimReceiptsPrefix), fb.receipts
		if number == 2 {
			want, wantReceipts = derivedReceiptsPrefix, receipts
		}
		assert.Equal(t, want, item[0], "receipts %d", number)
		assert.Equal(t, wantReceipts, NewChainDB(dbm).readReceipts(fb.hash(), number), "receipts %d", number)
	}
	assert.Equal(t, receipts, NewChainDB(dbm).readReceiptsByBlockHash(b.hash()))
}

// TestFreezer_MovesSlimReceipts checks that freezing moves receipts written in
// a slim format as they are.
func TestFreezer_MovesSlimReceipts(t *testing.T) {
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(t.TempDir(), true, 2))
	defer dbm.Close()

	blocks := writeFreezerTestChain(t, dbm, 6)
	wantPrefix := map[uint64]byte{}
	for _, fb := range blocks[1:4] {
		number := fb.header.Number.Uint64()
		block := types.NewBlockWithHeader(fb.header).WithBody(fb.body.Transactions)
		wantPrefix[number] = slimReceiptsPrefix // the logs carry another block number
		if number == 2 {
			fb.receipts = genDerivableReceipts(fb.hash(), number, fb.body.Transactions)
			wantPrefix[number] = derivedReceiptsPrefix
		}
		NewChainDB(dbm).writeBlockReceipts(block, fb.receipts)
	}
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(4), FrozenBlocks(dbm))
	for _, fb := range blocks[1:4] {
		number := fb.header.Number.Uint64()
		item, err := chainFreezerOf(dbm).f.Ancient(freezerReceiptTable, number)
		require.NoError(t, err)
		assert.Equal(t, wantPrefix[number], item[0], "frozen receipts %d", number)
		assert.Equal(t, fb.receipts, NewChainDB(dbm).readReceipts(fb.hash(), number), "frozen receipts %d", number)
	}
}

// TestFreezer_Unfreeze checks that the frozen blocks
// move back into the key-value store, that the database then opens
// without the freezer, and that they can be frozen again.
func TestFreezer_Unfreeze(t *testing.T) {
	dir := t.TempDir()
	dbm := openFreezerTestDBM(t, newFreezerTestConfig(dir, true, 2))
	blocks := writeFreezerTestChain(t, dbm, 10)
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(8), FrozenBlocks(dbm))
	assertBlockFrozen(t, dbm, blocks[3])

	var last uint64
	require.NoError(t, Unfreeze(dbm, func(next, frozen uint64) { last = next }))
	require.Equal(t, uint64(8), last)
	require.Equal(t, uint64(0), FrozenBlocks(dbm))
	check := func(dbm database.DBManager) {
		for _, b := range blocks {
			assertBlockInKV(t, dbm, b)
			assertBlockReadable(t, dbm, b)
		}
	}
	check(dbm)
	// It does not freeze again on its own.
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(0), FrozenBlocks(dbm))
	dbm.Close()

	// Without the freezer, as a version from before it.
	dbm = openFreezerTestDBM(t, newFreezerTestConfig(dir, false, 0))
	check(dbm)
	dbm.Close()

	// And frozen again.
	dbm = openFreezerTestDBM(t, newFreezerTestConfig(dir, true, 2))
	defer dbm.Close()
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(8), FrozenBlocks(dbm))
	for _, b := range blocks[1:8] {
		assertBlockFrozen(t, dbm, b)
		assertBlockReadable(t, dbm, b)
	}
}

// genDerivableReceipts makes receipts for the transactions of block (hash,
// number) whose derived fields are set as block processing sets them. Receipt
// i has i logs with up to three topics each, and receipt 1 created a contract.
func genDerivableReceipts(hash common.Hash, number uint64, txs types.Transactions) types.Receipts {
	var receipts types.Receipts
	logIndex := uint(0)
	for i, tx := range txs {
		r := &types.Receipt{
			Status:  types.ReceiptStatusSuccessful,
			TxHash:  tx.Hash(),
			GasUsed: uint64(21000 + i),
			Logs:    []*types.Log{}, // decoded receipts have an empty slice
		}
		if i == 1 {
			r.ContractAddress = common.BytesToAddress([]byte{0xcc, byte(i)})
		}
		for j := 0; j < i; j++ {
			log := &types.Log{
				Address:     common.BytesToAddress([]byte{byte(j), 0xbb}),
				Topics:      []common.Hash{},
				Data:        []byte{byte(i), byte(j)},
				BlockNumber: number,
				TxHash:      r.TxHash,
				TxIndex:     uint(i),
				BlockHash:   hash,
				Index:       logIndex,
			}
			for k := 0; k <= j && k < 3; k++ {
				log.Topics = append(log.Topics, common.BytesToHash([]byte{byte(i), byte(j), byte(k)}))
			}
			r.Logs = append(r.Logs, log)
			logIndex++
		}
		r.Bloom = types.CreateBloom(types.Receipts{r})
		receipts = append(receipts, r)
	}
	return receipts
}

func genReceiptTestTxs(t *testing.T, n int) types.Transactions {
	var txs types.Transactions
	for i := 0; i < n; i++ {
		tx, err := genTransaction(uint64(i + 1))
		require.NoError(t, err)
		txs = append(txs, tx)
	}
	return txs
}

func bodyOf(txs types.Transactions) func() *types.Body {
	return func() *types.Body { return &types.Body{Transactions: txs} }
}

// TestFrozenHeader_Derived checks that the derived format restores headers
// with and without the optional fields, and that a header whose parent or
// number differ is stored unchanged.
func TestFrozenHeader_Derived(t *testing.T) {
	parent := common.HexToHash("0xabcd")
	blobGas := uint64(7)
	for name, h := range map[string]*types.Header{
		"legacy": {
			ParentHash: parent, Number: big.NewInt(300), BlockScore: big.NewInt(1), Time: big.NewInt(9),
			Extra: []byte("extra"), Governance: []byte{}, Vote: []byte{},
		},
		"randao": {
			ParentHash: parent, Number: big.NewInt(1 << 40), BlockScore: big.NewInt(1), Time: big.NewInt(9),
			Extra: []byte("extra"), Governance: []byte{1}, Vote: []byte{2}, BaseFee: big.NewInt(25),
			RandomReveal: make([]byte, 96), MixHash: make([]byte, 32), BlobGasUsed: &blobGas,
		},
	} {
		t.Run(name, func(t *testing.T) {
			number := h.Number.Uint64()
			data, err := rlp.EncodeToBytes(h)
			require.NoError(t, err)

			frozen := frozenHeader(number, parent, data)
			require.Equal(t, byte(derivedHeaderPrefix), frozen[0])
			assert.Less(t, len(frozen), len(data)-common.HashLength)
			restored, err := decodeDerivedHeader(frozen[1:], number, parent)
			require.NoError(t, err)
			assert.Equal(t, data, restored)

			// Another parent or number keeps the header.
			assert.Equal(t, data, frozenHeader(number, common.HexToHash("0x01"), data))
			assert.Equal(t, data, frozenHeader(number+1, parent, data))
		})
	}
	// The genesis is kept.
	genesis, _ := rlp.EncodeToBytes(&types.Header{Number: big.NewInt(0), BlockScore: big.NewInt(1), Time: big.NewInt(0)})
	assert.Equal(t, genesis, frozenHeader(0, common.Hash{}, genesis))
}

// TestReceipts_Derived checks that the derived format leaves out the
// blooms and every field derived from the block, and restores the receipts
// exactly.
func TestReceipts_Derived(t *testing.T) {
	var (
		hash   = common.HexToHash("0xb10c")
		number = uint64(7)
		txs    = genReceiptTestTxs(t, 4)
	)
	receipts := genDerivableReceipts(hash, number, txs)
	data := encodeStorageReceipts(receipts)

	frozen := receiptsItemOf(t, hash, number, txs, data)
	require.Equal(t, byte(derivedReceiptsPrefix), frozen[0])
	var stored []*types.ReceiptForStorage
	require.NoError(t, rlp.DecodeBytes(data, &stored))
	slim, err := encodeSlimReceipts(stored)
	require.NoError(t, err)
	t.Logf("4 receipts, 6 logs: key-value %d bytes, slim %d, derived %d", len(data), len(slim), len(frozen))
	assert.Less(t, len(frozen), len(slim))
	assert.Less(t, len(slim), len(data))

	decoded, err := decodeReceipts(frozen, hash, number, bodyOf(txs))
	require.NoError(t, err)
	assert.Equal(t, receipts, decoded)

	// The slim and key-value formats still decode, without the body.
	noBody := func() *types.Body { t.Fatal("body read"); return nil }
	for _, item := range [][]byte{slim, data} {
		decoded, err = decodeReceipts(item, hash, number, noBody)
		require.NoError(t, err)
		assert.Equal(t, receipts, decoded)
	}

	// The derived format needs the body.
	_, err = decodeReceipts(frozen, hash, number, func() *types.Body { return nil })
	assert.Error(t, err)

	// A block without transactions.
	empty := receiptsItemOf(t, hash, number, nil, encodeStorageReceipts(types.Receipts{}))
	assert.Equal(t, byte(derivedReceiptsPrefix), empty[0])
	decoded, err = decodeReceipts(empty, hash, number, bodyOf(nil))
	require.NoError(t, err)
	assert.Empty(t, decoded)
}

// TestReceipts_Fallback checks that receipts whose stored fields differ from
// the derived ones are stored in a format that keeps them.
func TestReceipts_Fallback(t *testing.T) {
	var (
		hash   = common.HexToHash("0xb10c")
		number = uint64(7)
		txs    = genReceiptTestTxs(t, 4)
	)
	for name, tc := range map[string]struct {
		modify func(types.Receipts)
		txs    types.Transactions
		prefix byte
	}{
		"log block hash": {func(r types.Receipts) { r[2].Logs[0].BlockHash = common.Hash{} }, txs, slimReceiptsPrefix},
		"log index":      {func(r types.Receipts) { r[3].Logs[1].Index = 9 }, txs, slimReceiptsPrefix},
		"tx hash":        {func(r types.Receipts) { r[0].TxHash = common.Hash{1} }, txs, slimReceiptsPrefix},
		"tx count":       {func(types.Receipts) {}, txs[:3], slimReceiptsPrefix},
		"bloom":          {func(r types.Receipts) { r[2].Bloom[0] ^= 0x80 }, txs, 0}, // unchanged
	} {
		t.Run(name, func(t *testing.T) {
			receipts := genDerivableReceipts(hash, number, txs)
			tc.modify(receipts)
			data := encodeStorageReceipts(receipts)
			frozen := receiptsItemOf(t, hash, number, tc.txs, data)
			if tc.prefix == 0 {
				assert.Equal(t, data, frozen)
			} else {
				assert.Equal(t, tc.prefix, frozen[0])
			}
			decoded, err := decodeReceipts(frozen, hash, number, bodyOf(tc.txs))
			require.NoError(t, err)
			assert.Equal(t, receipts, decoded)
		})
	}
}

// receiptsItemOf converts a receipts item in the key-value format like
// blockReceiptsItem.
func receiptsItemOf(t *testing.T, hash common.Hash, number uint64, txs types.Transactions, data []byte) []byte {
	var receipts []*types.ReceiptForStorage
	require.NoError(t, rlp.DecodeBytes(data, &receipts))
	return slimReceiptsItem(hash, number, txs, receipts, data)
}

// TestWriteBlockReceipts checks that receipts are written in the derived
// format when they match their block and in the slim format otherwise, and
// that they read back as they were written.
func TestWriteBlockReceipts(t *testing.T) {
	dbm := database.NewMemoryDBManager()
	txs := genReceiptTestTxs(t, 3)
	for number, derivable := range map[uint64]bool{1: true, 2: false} {
		block := types.NewBlockWithHeader(&types.Header{Number: new(big.Int).SetUint64(number)}).WithBody(txs)
		NewChainDB(dbm).writeBlock(block)
		receipts := genDerivableReceipts(block.Hash(), number, txs)
		want := byte(derivedReceiptsPrefix)
		if !derivable {
			receipts[1].Logs[0].BlockNumber = number + 1
			want = slimReceiptsPrefix
		}
		NewChainDB(dbm).writeBlockReceipts(block, receipts)

		item, err := dbm.Table(database.Receipts).Get(numHashKey(number, block.Hash()))
		require.NoError(t, err)
		assert.Equal(t, want, item[0], "receipts %d", number)
		assert.Equal(t, receipts, NewChainDB(dbm).readReceipts(block.Hash(), number), "receipts %d", number)
	}
}

// TestFreezer_SlimTxLookupsPass checks that the pass over the tx lookup store
// rewrites the full entries without the block hash a batch at a time, resumes
// where it stopped, leaves the slim ones as they are, and stops once done.
func TestFreezer_SlimTxLookupsPass(t *testing.T) {
	old := slimTxLookupsBatch
	slimTxLookupsBatch = 7
	t.Cleanup(func() { slimTxLookupsBatch = old })

	dbm := openFreezerTestDBM(t, newFreezerTestConfig(t.TempDir(), false, 0))
	defer dbm.Close()
	db := dbm.Table(database.TxLookups)

	const n = 50
	want := make(map[common.Hash]slimTxLookupEntry, n)
	for i := 0; i < n; i++ {
		hash := crypto.Keccak256Hash([]byte{byte(i)})
		entry := slimTxLookupEntry{BlockIndex: uint64(100 + i), Index: uint64(i % 3)}
		var data []byte
		var err error
		if i%5 == 0 { // Already slim.
			data, err = rlp.EncodeToBytes(entry)
		} else {
			data, err = rlp.EncodeToBytes(txLookupEntry{BlockHash: common.HexToHash("0x0b"), BlockIndex: entry.BlockIndex, Index: entry.Index})
		}
		require.NoError(t, err)
		require.NoError(t, db.Put(hash[:], data))
		want[hash] = entry
	}

	// One batch, then the rest from where it stopped.
	require.True(t, slimTxLookups(dbm, func() bool { return false }))
	from, _ := dbm.Table(database.SlimTxLookups).Get(nil)
	require.Len(t, from, common.HashLength, "the pass stores where it stopped")
	full := 0
	for hash := range want {
		if f, _ := readTxLookupRaw(t, dbm, hash); f {
			full++
		}
	}
	require.Equal(t, n-n/5-slimTxLookupsBatch+1, full, "one batch of %d entries, one of them already slim, is rewritten", slimTxLookupsBatch)

	calls := 2 // the first one and the last one, which finds none left
	for slimTxLookups(dbm, func() bool { return false }) {
		calls++
	}
	require.Equal(t, (n+slimTxLookupsBatch-1)/slimTxLookupsBatch, calls, "one call per batch")
	for hash, entry := range want {
		_, slim := readTxLookupRaw(t, dbm, hash)
		require.True(t, slim)
		data, _ := db.Get(hash[:])
		var got slimTxLookupEntry
		require.NoError(t, rlp.DecodeBytes(data, &got))
		require.Equal(t, entry, got)
	}

	// Done: a new full entry is left as it is.
	late := crypto.Keccak256Hash([]byte("late"))
	data, err := rlp.EncodeToBytes(txLookupEntry{BlockHash: common.HexToHash("0x0c"), BlockIndex: 1, Index: 0})
	require.NoError(t, err)
	require.NoError(t, db.Put(late[:], data))
	require.False(t, slimTxLookups(dbm, func() bool { return false }))
	f, _ := readTxLookupRaw(t, dbm, late)
	require.True(t, f)
}

// hasKV reports whether table id has a row under key in the key-value store:
// the iterators of a table do not read the freezer.
func hasKV(dbm database.DBManager, id database.TableID, key []byte) bool {
	it := dbm.Table(id).NewIterator(key, nil)
	defer it.Release()
	return it.Next() && bytes.Equal(it.Key(), key)
}

func u64p(n uint64) *uint64 { return &n }

// TestFreezer_ReadAhead checks that the blocks read ahead come back in order,
// that an error is returned for its block, and that stop ends the reads early.
func TestFreezer_ReadAhead(t *testing.T) {
	read := func(i int) (frozenBlock, error) {
		if i == 700 {
			return frozenBlock{}, errors.New("missing")
		}
		return frozenBlock{hash: common.BigToHash(big.NewInt(int64(i)))}, nil
	}
	get, stop := readAhead(1000, 4, 16, read)
	for i := range 700 {
		b, err := get(i)
		require.NoError(t, err)
		require.Equal(t, common.BigToHash(big.NewInt(int64(i))), b.hash)
	}
	_, err := get(700)
	assert.Error(t, err)
	stop()
}
