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

package blockchain

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
)

// ChainDB is the chain data in a database.
type ChainDB struct {
	db    database.Tables
	cache *cacheManager
}

// NewChainDB returns the chain data in db.
func NewChainDB(db database.Tables) *ChainDB {
	return &ChainDB{db: db, cache: cacheOf(db)}
}

// tryCatchUpWithPrimary makes the secondary database catch up with the primary.
func (c *ChainDB) tryCatchUpWithPrimary() error { return c.db.TryCatchUpWithPrimary() }

// Canonical Hash operations.
// ReadCanonicalHash retrieves the hash assigned to a canonical block number.
func (c *ChainDB) ReadCanonicalHash(number uint64) common.Hash {
	hash, _ := c.cache.canonicalHash.read(c.db, common.CacheKeyUint64(number), database.CanonicalHashes, numberKey(number), decodeHash)
	return hash
}

// writeCanonicalHash stores the hash assigned to a canonical block number.
func (c *ChainDB) writeCanonicalHash(hash common.Hash, number uint64) {
	writeTable(c.db, database.CanonicalHashes, numberKey(number), hash.Bytes())
	c.cache.canonicalHash.add(common.CacheKeyUint64(number), hash)
}

// deleteCanonicalHash removes the number to hash canonical mapping.
func (c *ChainDB) deleteCanonicalHash(number uint64) {
	deleteTable(c.db, database.CanonicalHashes, numberKey(number))
	c.cache.canonicalHash.remove(common.CacheKeyUint64(number))
}

// The functions below read and write a table by its TableID and the variable
// part of the key: nil for a table that holds one value. A failed write stops
// the node.

// readTable returns the value under key in table id. ok is false if there is
// none. A frozen block is read from the chain freezer.
func readTable(db database.Tables, id database.TableID, key []byte) ([]byte, bool) {
	v, err := db.Table(id).Get(key)
	if err != nil {
		if v = readFrozen(db, id, key); v != nil {
			return v, true
		}
	}
	return v, err == nil
}

// hasTable reports whether table id has a value under key, in the key-value
// store or the chain freezer.
func hasTable(db database.Tables, id database.TableID, key []byte) bool {
	if ok, err := db.Table(id).Has(key); ok && err == nil {
		return true
	}
	return readFrozen(db, id, key) != nil
}

// writeTable stores value under key in table id.
func writeTable(db database.Tables, id database.TableID, key, value []byte) {
	if err := db.Table(id).Put(key, value); err != nil {
		logger.Crit("Failed to store", "table", id, "err", err)
	}
}

// deleteTable removes the value under key in table id.
func deleteTable(db database.Tables, id database.TableID, key []byte) {
	if err := db.Table(id).Delete(key); err != nil {
		logger.Crit("Failed to delete", "table", id, "err", err)
	}
}

// readHash returns the hash under key in table id, or the zero hash if there
// is none.
func readHash(db database.Tables, id database.TableID, key []byte) common.Hash {
	v, _ := readTable(db, id, key)
	return common.BytesToHash(v)
}

// Head Header Hash operations.
// readHeadHeaderHash retrieves the hash of the current canonical head header.
func (c *ChainDB) readHeadHeaderHash() common.Hash {
	return readHash(c.db, database.HeadHeaderHash, nil)
}

// writeHeadHeaderHash stores the hash of the current canonical head header.
func (c *ChainDB) writeHeadHeaderHash(hash common.Hash) {
	writeTable(c.db, database.HeadHeaderHash, nil, hash.Bytes())
}

// Block Hash operations.
func (c *ChainDB) ReadHeadBlockHash() common.Hash {
	return readHash(c.db, database.HeadBlockHash, nil)
}

// writeHeadBlockHash stores the head block's hash.
func (c *ChainDB) writeHeadBlockHash(hash common.Hash) {
	c.cache.headBlockQ.push(hash)

	writeTable(c.db, database.HeadBlockHash, nil, hash.Bytes())

	backupHash := c.cache.headBlockQ.pop()
	if backupHash == (common.Hash{}) {
		return
	}
	writeTable(c.db, database.HeadBlockBackupHash, nil, backupHash.Bytes())
}

// Head Fast Block Hash operations.
// readHeadFastBlockHash retrieves the hash of the current fast-sync head block.
func (c *ChainDB) readHeadFastBlockHash() common.Hash {
	return readHash(c.db, database.HeadFastBlockHash, nil)
}

// writeHeadFastBlockHash stores the hash of the current fast-sync head block.
func (c *ChainDB) writeHeadFastBlockHash(hash common.Hash) {
	c.cache.headFastBlockQ.push(hash)

	writeTable(c.db, database.HeadFastBlockHash, nil, hash.Bytes())

	backupHash := c.cache.headFastBlockQ.pop()
	if backupHash == (common.Hash{}) {
		return
	}
	writeTable(c.db, database.HeadFastBlockBackupHash, nil, backupHash.Bytes())
}

// Block Backup Hash operations.
func (c *ChainDB) readHeadBlockBackupHash() common.Hash {
	return readHash(c.db, database.HeadBlockBackupHash, nil)
}

// Head Fast Block Backup Hash operations.
// readHeadFastBlockBackupHash retrieves the hash of the current fast-sync head block.
func (c *ChainDB) readHeadFastBlockBackupHash() common.Hash {
	return readHash(c.db, database.HeadFastBlockBackupHash, nil)
}

// readDatabaseVersion returns the version of the database, or nil if none is
// stored.
func (c *ChainDB) readDatabaseVersion() *uint64 {
	version, ok := read(c.db, database.DatabaseVersion, nil, decodeRLP[uint64])
	if !ok {
		return nil
	}
	return &version
}

// writeDatabaseVersion stores the version number of the database
func (c *ChainDB) writeDatabaseVersion(version uint64) {
	writeTable(c.db, database.DatabaseVersion, nil, encodeRLP(version))
}

// (Block)Header operations.
// hasHeader verifies the existence of a block header corresponding to the hash.
func (c *ChainDB) hasHeader(hash common.Hash, number uint64) bool {
	if c.cache.header.has(hash) {
		return true
	}
	return hasTable(c.db, database.Headers, numHashKey(number, hash))
}

// readHeader retrieves the block header corresponding to the hash.
func (c *ChainDB) readHeader(hash common.Hash, number uint64) *types.Header {
	header, _ := c.cache.header.read(c.db, hash, database.Headers, numHashKey(number, hash), decodeRLP[*types.Header])
	return header
}

// writeHeader stores a block header into the database and also stores the hash-
// to-number mapping.
func (c *ChainDB) writeHeader(header *types.Header) {
	hash, number := header.Hash(), header.Number.Uint64()
	writeTable(c.db, database.HeaderNumbers, hash.Bytes(), common.Int64ToByteBigEndian(number))
	writeTable(c.db, database.Headers, numHashKey(number, hash), encodeRLP(header))
	c.cache.header.add(hash, header)
	c.cache.blockNumber.add(hash, number)
}

// deleteHeader removes all block header data associated with a hash.
func (c *ChainDB) deleteHeader(hash common.Hash, number uint64) {
	deleteTable(c.db, database.Headers, numHashKey(number, hash))
	deleteTable(c.db, database.HeaderNumbers, hash.Bytes())
	c.cache.header.remove(hash)
	c.cache.blockNumber.remove(hash)
}

// newBatch returns a batch of table id.
func (c *ChainDB) newBatch(id database.TableID) database.Batch {
	return c.db.Table(id).NewBatch()
}

// deleteTxLookupEntry removes all transaction data associated with a hash.
func (c *ChainDB) deleteTxLookupEntry(hash common.Hash) {
	deleteTable(c.db, database.TxLookups, hash.Bytes())
	c.cache.txAndLookup.remove(hash)
}

// Head Number operations.
// readHeaderNumber returns the header number assigned to a hash.
func (c *ChainDB) readHeaderNumber(hash common.Hash) *uint64 {
	number, ok := c.cache.blockNumber.read(c.db, hash, database.HeaderNumbers, hash.Bytes(), decodeUint64BE)
	if !ok {
		return nil
	}
	return &number
}

// (Block)Body operations.
// hasBody verifies the existence of a block body corresponding to the hash.
func (c *ChainDB) hasBody(hash common.Hash, number uint64) bool {
	return hasTable(c.db, database.Bodies, numHashKey(number, hash))
}

// readBody retrieves the block body corresponding to the hash.
func (c *ChainDB) readBody(hash common.Hash, number uint64) *types.Body {
	if body, ok := c.cache.body.get(hash); ok {
		return body
	}
	data := c.readBodyRLP(hash, &number)
	if len(data) == 0 {
		return nil
	}
	body, err := decodeRLP[*types.Body](data)
	if err != nil {
		logger.Error("Invalid block body RLP", "hash", hash, "err", err)
		return nil
	}
	c.cache.body.add(hash, body)
	return body
}

// readBodyRLPByHash retrieves the block body (transactions) in RLP encoding.
func (c *ChainDB) readBodyRLPByHash(hash common.Hash) rlp.RawValue {
	return c.readBodyRLP(hash, nil)
}

// readBodyRLP retrieves the block body (transactions) in RLP encoding. A nil
// number is looked up by hash if the body is not cached.
func (c *ChainDB) readBodyRLP(hash common.Hash, number *uint64) rlp.RawValue {
	cache := c.cache
	if data, ok := cache.bodyRLP.get(hash); ok {
		return data
	}
	if body, ok := cache.body.get(hash); ok {
		if data, err := rlp.EncodeToBytes(body); err == nil {
			cache.bodyRLP.add(hash, data)
			return data
		}
	}
	if number == nil {
		if number = c.readHeaderNumber(hash); number == nil {
			return nil
		}
	}
	data, _ := readTable(c.db, database.Bodies, numHashKey(*number, hash))
	cache.bodyRLP.add(hash, data)
	return data
}

// writeBody stores a block body into the database.
func (c *ChainDB) writeBody(hash common.Hash, number uint64, body *types.Body) {
	data := encodeRLP(body)
	c.cache.bodyRLP.add(hash, data)
	writeTable(c.db, database.Bodies, numHashKey(number, hash), data)
}

// putBody writes a block body to w.
func putBody(w database.KeyValueWriter, hash common.Hash, number uint64, body *types.Body) {
	if err := w.Put(numHashKey(number, hash), encodeRLP(body)); err != nil {
		logger.Crit("Failed to store block body", "err", err)
	}
}

// deleteBody removes all block body data associated with a hash.
func (c *ChainDB) deleteBody(hash common.Hash, number uint64) {
	deleteTable(c.db, database.Bodies, numHashKey(number, hash))
	c.cache.body.remove(hash)
	c.cache.bodyRLP.remove(hash)
}

// readTd returns the total blockscore of a known block, nil for an unknown
// one. It is not stored: every block after the genesis has blockscore 1, so it
// is the blockscore of the genesis plus the number.
func (c *ChainDB) readTd(hash common.Hash, number uint64) *big.Int {
	if n := c.readHeaderNumber(hash); n == nil || *n != number {
		return nil
	}
	if td, ok := c.cache.td.get(hash); ok {
		return td
	}
	genesis := c.readHeader(c.ReadCanonicalHash(0), 0)
	if genesis == nil || genesis.BlockScore == nil {
		return nil
	}
	td := new(big.Int).Add(genesis.BlockScore, new(big.Int).SetUint64(number))
	c.cache.td.add(hash, td)
	return td
}

// deleteTd removes all block total blockscore data associated with a hash.
func (c *ChainDB) deleteTd(hash common.Hash, number uint64) {
	deleteTable(c.db, database.TotalBlockScores, numHashKey(number, hash))
	c.cache.td.remove(hash)
}

// Receipts operations.
// readReceipt retrieves a receipt, blockHash, blockNumber and receiptIndex found by the given txHash.
func (c *ChainDB) readReceipt(txHash common.Hash) (*types.Receipt, common.Hash, uint64, uint64) {
	blockHash, blockNumber, receiptIndex := c.readTxLookupEntry(txHash)
	if blockHash == (common.Hash{}) {
		return nil, common.Hash{}, 0, 0
	}
	receipts := c.readReceipts(blockHash, blockNumber)
	if len(receipts) <= int(receiptIndex) {
		logger.Error("Receipt refereced missing", "number", blockNumber, "txHash", blockHash, "index", receiptIndex)
		return nil, common.Hash{}, 0, 0
	}
	return receipts[receiptIndex], blockHash, blockNumber, receiptIndex
}

// readReceipts retrieves all the transaction receipts belonging to a block.
func (c *ChainDB) readReceipts(blockHash common.Hash, number uint64) types.Receipts {
	data, ok := readTable(c.db, database.Receipts, numHashKey(number, blockHash))
	if !ok {
		return nil
	}
	receipts, err := decodeReceipts(data, blockHash, number, func() *types.Body { return c.readBody(blockHash, number) })
	if err != nil {
		logger.Error("Invalid receipt array RLP", "blockHash", blockHash, "err", err)
		return nil
	}
	return receipts
}

func (c *ChainDB) readReceiptsByBlockHash(hash common.Hash) types.Receipts {
	if receipts := c.readBlockReceiptsInCache(hash); receipts != nil {
		return receipts
	}
	number := c.readHeaderNumber(hash)
	if number == nil {
		return nil
	}
	return c.readReceipts(hash, *number)
}

// writeReceipts stores all the transaction receipts belonging to a block.
func (c *ChainDB) writeReceipts(hash common.Hash, number uint64, receipts types.Receipts) {
	c.cache.blockReceipts.add(hash, receipts)
	for _, receipt := range receipts {
		c.cache.txReceipt.add(receipt.TxHash, receipt)
	}
	putReceipts(c.db.Table(database.Receipts), hash, number, receipts)
}

// putReceipts writes the receipts of a block to w.
func putReceipts(w database.KeyValueWriter, hash common.Hash, number uint64, rs types.Receipts) {
	if err := w.Put(numHashKey(number, hash), encodeStorageReceipts(rs)); err != nil {
		logger.Crit("Failed to store block receipts", "err", err)
	}
}

// writeBlockReceipts stores the receipts of a block like writeReceipts, in the
// smallest format they can be restored from with the block, see
// blockReceiptsItem.
func (c *ChainDB) writeBlockReceipts(block *types.Block, receipts types.Receipts) {
	c.cache.blockReceipts.add(block.Hash(), receipts)
	for _, receipt := range receipts {
		c.cache.txReceipt.add(receipt.TxHash, receipt)
	}
	putBlockReceipts(c.db.Table(database.Receipts), block, receipts)
}

// putBlockReceipts writes the receipts of a block to w like writeBlockReceipts.
func putBlockReceipts(w database.KeyValueWriter, block *types.Block, receipts types.Receipts) {
	item := blockReceiptsItem(block.Hash(), block.NumberU64(), block.Transactions(), receipts)
	if err := w.Put(numHashKey(block.NumberU64(), block.Hash()), item); err != nil {
		logger.Crit("Failed to store block receipts", "err", err)
	}
}

// deleteReceipts removes all receipt data associated with a block hash.
func (c *ChainDB) deleteReceipts(hash common.Hash, number uint64) {
	receipts := c.readReceipts(hash, number)
	deleteTable(c.db, database.Receipts, numHashKey(number, hash))
	c.cache.blockReceipts.remove(hash)
	for _, receipt := range receipts {
		c.cache.txReceipt.remove(receipt.TxHash)
	}
}

// Block operations.
// readBlock retrieves an entire block corresponding to the hash, assembling it
// back from the stored header and body. If either the header or body could not
// be retrieved nil is returned.
//
// Note, due to concurrent download of header and block body the header and thus
// canonical hash can be stored in the database but the body data not (yet).
func (c *ChainDB) readBlock(hash common.Hash, number uint64) *types.Block {
	return c.readBlockOrLookup(hash, &number)
}

func (c *ChainDB) ReadBlockByHash(hash common.Hash) *types.Block {
	return c.readBlockOrLookup(hash, nil)
}

// readBlockOrLookup reads the block of hash. A nil number is looked up by hash
// if the block is not cached.
func (c *ChainDB) readBlockOrLookup(hash common.Hash, number *uint64) *types.Block {
	if block, ok := c.cache.block.get(hash); ok {
		return block
	}
	if number == nil {
		if number = c.readHeaderNumber(hash); number == nil {
			return nil
		}
	}
	header := c.readHeader(hash, *number)
	if header == nil {
		return nil
	}
	body := c.readBody(hash, *number)
	if body == nil {
		return nil
	}
	block := types.NewBlockWithHeader(header).WithBody(body.Transactions)
	c.cache.block.add(hash, block)
	return block
}

func (c *ChainDB) ReadBlockByNumber(number uint64) *types.Block {
	hash := c.ReadCanonicalHash(number)
	if hash == (common.Hash{}) {
		return nil
	}
	return c.readBlock(hash, number)
}

func (c *ChainDB) hasBlock(hash common.Hash, number uint64) bool {
	if c.cache.block.has(hash) {
		return true
	}
	return c.hasBody(hash, number)
}

func (c *ChainDB) writeBlock(block *types.Block) {
	c.cache.body.add(block.Hash(), block.Body())
	c.cache.block.add(block.Hash(), block)

	c.writeBody(block.Hash(), block.NumberU64(), block.Body())
	c.writeHeader(block.Header())
}

const badBlockToKeep = 100

type badBlock struct {
	Header *types.Header
	Body   *types.Body
}

// badBlockList implements the sort interface to allow sorting a list of
// bad blocks by their number in the reverse order.
type badBlockList []*badBlock

func (s badBlockList) Len() int { return len(s) }
func (s badBlockList) Less(i, j int) bool {
	return s[i].Header.Number.Uint64() < s[j].Header.Number.Uint64()
}
func (s badBlockList) Swap(i, j int) { s[i], s[j] = s[j], s[i] }

// readBadBlock retrieves the bad block with the corresponding block hash.
func (c *ChainDB) readBadBlock(hash common.Hash) *types.Block {
	blocks, _ := c.readAllBadBlocks()
	for _, block := range blocks {
		if block.Hash() == hash {
			return block
		}
	}
	return nil
}

// readAllBadBlocks retrieves all the bad blocks in the database.
// All returned blocks are sorted in reverse order by number.
func (c *ChainDB) readAllBadBlocks() ([]*types.Block, error) {
	var badBlocks badBlockList
	blob, err := c.db.Table(database.BadBlocks).Get(nil)
	if err != nil {
		return nil, err
	}
	if err := rlp.DecodeBytes(blob, &badBlocks); err != nil {
		return nil, err
	}
	blocks := make([]*types.Block, len(badBlocks))
	for i, bad := range badBlocks {
		blocks[i] = types.NewBlockWithHeader(bad.Header).WithBody(bad.Body.Transactions)
	}
	return blocks, nil
}

// writeBadBlock serializes the bad block into the database. If the cumulated
// bad blocks exceed the capacity, the oldest will be dropped.
func (c *ChainDB) writeBadBlock(block *types.Block) {
	blob, err := c.db.Table(database.BadBlocks).Get(nil)
	if err != nil {
		logger.Warn("Failed to load old bad blocks", "error", err)
	}
	var badBlocks badBlockList
	if len(blob) > 0 {
		if err := rlp.DecodeBytes(blob, &badBlocks); err != nil {
			logger.Error("failed to decode old bad blocks")
			return
		}
	}

	for _, badblock := range badBlocks {
		if badblock.Header.Hash() == block.Hash() && badblock.Header.Number.Uint64() == block.NumberU64() {
			logger.Info("There is already corresponding badblock in db.", "badblock number", block.NumberU64())
			return
		}
	}

	badBlocks = append(badBlocks, &badBlock{
		Header: block.Header(),
		Body:   block.Body(),
	})
	sort.Sort(sort.Reverse(badBlocks))
	if len(badBlocks) > badBlockToKeep {
		badBlocks = badBlocks[:badBlockToKeep]
	}
	writeTable(c.db, database.BadBlocks, nil, encodeRLP(badBlocks))
}

// Find Common Ancestor operation
// findCommonAncestor returns the last common ancestor of two block headers
func (c *ChainDB) findCommonAncestor(a, b *types.Header) *types.Header {
	for bn := b.Number.Uint64(); a.Number.Uint64() > bn; {
		a = c.readHeader(a.ParentHash, a.Number.Uint64()-1)
		if a == nil {
			return nil
		}
	}
	for an := a.Number.Uint64(); an < b.Number.Uint64(); {
		b = c.readHeader(b.ParentHash, b.Number.Uint64()-1)
		if b == nil {
			return nil
		}
	}
	for a.Hash() != b.Hash() {
		a = c.readHeader(a.ParentHash, a.Number.Uint64()-1)
		if a == nil {
			return nil
		}
		b = c.readHeader(b.ParentHash, b.Number.Uint64()-1)
		if b == nil {
			return nil
		}
	}
	return a
}

// readTxLookupEntry retrieves the positional metadata associated with a transaction
// hash to allow retrieving the transaction or receipt by hash.
func (c *ChainDB) readTxLookupEntry(hash common.Hash) (common.Hash, uint64, uint64) {
	data, ok := readTable(c.db, database.TxLookups, hash.Bytes())
	if !ok {
		return common.Hash{}, 0, 0
	}
	return c.decodeTxLookupEntry(hash, data)
}

// writeTxLookupEntries stores a positional metadata for every transaction from
// a block, enabling hash based transaction and receipt lookups.
func (c *ChainDB) writeTxLookupEntries(block *types.Block) {
	putTxLookupEntries(c.db.Table(database.TxLookups), block, func(tx *types.Transaction, _ *txLookupEntry) {
		c.cache.txAndLookup.remove(tx.Hash())
	})
}

func (c *ChainDB) writeAndCacheTxLookupEntries(block *types.Block) error {
	batch := c.db.Table(database.TxLookups).NewBatch()
	defer batch.Release()
	putTxLookupEntries(batch, block, func(tx *types.Transaction, entry *txLookupEntry) {
		c.cache.txAndLookup.add(tx.Hash(), &transactionLookup{tx, entry})
	})
	if err := batch.Write(); err != nil {
		logger.Crit("Failed to write TxLookupEntries in batch", "err", err, "blockNumber", block.Number())
		return err
	}
	return nil
}

// putTxLookupEntries writes the tx lookup entries of block to w and calls
// written, if not nil, after each.
func putTxLookupEntries(w database.KeyValueWriter, block *types.Block, written func(*types.Transaction, *txLookupEntry)) {
	for i, tx := range block.Transactions() {
		entry := &txLookupEntry{
			BlockHash:  block.Hash(),
			BlockIndex: block.NumberU64(),
			Index:      uint64(i),
		}
		if err := w.Put(tx.Hash().Bytes(), encodeTxLookupEntry(block, i)); err != nil {
			logger.Crit("Failed to store transaction lookup entry", "err", err)
		}
		if written != nil {
			written(tx, entry)
		}
	}
}

// readTxAndLookupInfo retrieves a specific transaction from the database, along with
// its added positional metadata.
func (c *ChainDB) readTxAndLookupInfo(hash common.Hash) (*types.Transaction, common.Hash, uint64, uint64) {
	blockHash, blockNumber, txIndex := c.readTxLookupEntry(hash)
	if blockHash == (common.Hash{}) {
		return nil, common.Hash{}, 0, 0
	}
	body := c.readBody(blockHash, blockNumber)
	if body == nil || len(body.Transactions) <= int(txIndex) {
		logger.Error("Transaction referenced missing", "number", blockNumber, "hash", blockHash, "index", txIndex)
		return nil, common.Hash{}, 0, 0
	}
	return body.Transactions[txIndex], blockHash, blockNumber, txIndex
}

// NewSenderTxHashToTxHashBatch returns a batch to write senderTxHash to txHash mapping information.
func (c *ChainDB) NewSenderTxHashToTxHashBatch() database.Batch {
	return c.db.Table(database.SenderTxHashes).NewBatch()
}

// PutSenderTxHashToTxHashToBatch 1) puts the given senderTxHash and txHash to the given batch and
// 2) writes the information to the cache.
func (c *ChainDB) PutSenderTxHashToTxHashToBatch(batch database.Batch, senderTxHash, txHash common.Hash) {
	if err := batch.Put(senderTxHash.Bytes(), txHash.Bytes()); err != nil {
		logger.Crit("Failed to write sender tx hash", "err", err)
	}
	c.cache.senderTxHash.add(senderTxHash, txHash)
	if batch.ValueSize() > database.IdealBatchSize {
		if err := batch.Write(); err != nil {
			logger.Crit("Failed to write sender tx hash", "err", err)
		}
		batch.Reset()
	}
}

// readTxHashFromSenderTxHash retrieves a txHash corresponding to the given senderTxHash.
func (c *ChainDB) readTxHashFromSenderTxHash(senderTxHash common.Hash) common.Hash {
	txHash, _ := c.cache.senderTxHash.read(c.db, senderTxHash, database.SenderTxHashes, senderTxHash.Bytes(), decodeHash)
	return txHash
}

// ReadChainConfig retrieves the consensus settings based on the given genesis hash.
func (c *ChainDB) ReadChainConfig(hash common.Hash) (*params.ChainConfig, error) {
	data, ok := readTable(c.db, database.ChainConfigs, hash.Bytes())
	if !ok {
		return nil, nil
	}
	config := new(params.ChainConfig)
	if err := json.Unmarshal(data, config); err != nil {
		return nil, err
	}
	return config, nil
}

func (c *ChainDB) WriteChainConfig(hash common.Hash, cfg *params.ChainConfig) {
	if cfg == nil {
		return
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		logger.Crit("Failed to JSON encode chain config", "err", err)
	}
	writeTable(c.db, database.ChainConfigs, hash.Bytes(), data)
}

func (c *ChainDB) readTxAndLookupInfoInCache(hash common.Hash) (*types.Transaction, common.Hash, uint64, uint64) {
	if l, ok := c.cache.txAndLookup.get(hash); ok {
		return l.Tx, l.BlockHash, l.BlockIndex, l.Index
	}
	return nil, common.Hash{}, 0, 0
}

func (c *ChainDB) readBlockReceiptsInCache(blockHash common.Hash) types.Receipts {
	receipts, _ := c.cache.blockReceipts.get(blockHash)
	return receipts
}

func (c *ChainDB) readTxReceiptInCache(txHash common.Hash) *types.Receipt {
	receipt, _ := c.cache.txReceipt.get(txHash)
	return receipt
}

// txLookupEntry is a positional metadata to help looking up the data content of
// a transaction or receipt given only its hash.
type txLookupEntry struct {
	BlockHash  common.Hash
	BlockIndex uint64
	Index      uint64
}

// read reads the value under key in table id and decodes it. ok is false if
// there is none or it does not decode.
func read[V any](db database.Tables, id database.TableID, key []byte, decode func([]byte) (V, error)) (V, bool) {
	var zero V
	raw, ok := readTable(db, id, key)
	if !ok {
		return zero, false
	}
	v, err := decode(raw)
	if err != nil {
		logger.Error("Failed to decode", "table", id, "err", err)
		return zero, false
	}
	return v, true
}

// read returns the cached value of k, or reads it from table id by key and
// caches it.
func (c *chainCache[K, V]) read(db database.Tables, k K, id database.TableID, key []byte, decode func([]byte) (V, error)) (V, bool) {
	if v, ok := c.get(k); ok {
		return v, true
	}
	v, ok := read(db, id, key, decode)
	if ok {
		c.add(k, v)
	}
	return v, ok
}

// numberKey is the key of the data of a block number: number (uint64 big
// endian).
func numberKey(number uint64) []byte {
	return common.Int64ToByteBigEndian(number)
}

// numHashKey is the key of the data of one block: number (uint64 big endian) +
// hash.
func numHashKey(number uint64, hash common.Hash) []byte {
	return append(common.Int64ToByteBigEndian(number), hash.Bytes()...)
}

var errValueLength = errors.New("unexpected value length")

func decodeHash(b []byte) (common.Hash, error) { return common.BytesToHash(b), nil }

// decodeUint64BE reads a uint64 stored as 8 bytes, big endian.
func decodeUint64BE(b []byte) (uint64, error) {
	if len(b) != 8 {
		return 0, errValueLength
	}
	return binary.BigEndian.Uint64(b), nil
}

func decodeRLP[V any](b []byte) (V, error) {
	var v V
	err := rlp.Decode(bytes.NewReader(b), &v)
	return v, err
}

// encodeRLP returns the RLP encoding of v, and stops the node if v does not
// encode.
func encodeRLP(v any) []byte {
	data, err := rlp.EncodeToBytes(v)
	if err != nil {
		logger.Crit("Failed to RLP encode", "type", fmt.Sprintf("%T", v), "err", err)
	}
	return data
}
