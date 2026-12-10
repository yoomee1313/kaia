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

// ChainDB is the chain data in a database. Its unexported methods read and
// write the chain tables for this package; the exported ones are what the
// other packages may use.
type ChainDB struct {
	db    database.Tables
	cache *cacheManager
}

// NewChainDB returns the chain data in db.
func NewChainDB(db database.Tables) *ChainDB {
	return &ChainDB{db: db, cache: cacheOf(db)}
}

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

// The general functions below read and write a table by its TableID and the
// variable part of the key: nil for a table that holds one value. The tables
// without a cache and without a function of their own use them directly in
// the package; the functions further below give them to the other packages. A
// failed write stops the node.

// readTable returns the value under key in table id. ok is false if there is none.
func readTable(db database.Tables, id database.TableID, key []byte) ([]byte, bool) {
	v, err := db.Table(id).Get(key)
	return v, err == nil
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

// writeHash stores hash under key in table id. The head block and the head
// fast block also store, as their backup, the oldest of their recent hashes.
func writeHash(db database.Tables, id database.TableID, key []byte, hash common.Hash) {
	b, ok := headBackups[id]
	if ok {
		b.q.push(hash)
	}
	writeTable(db, id, key, hash.Bytes())
	if !ok {
		return
	}
	if backup := b.q.pop(); backup != (common.Hash{}) {
		writeTable(db, b.id, key, backup.Bytes())
	}
}

// readRLP returns the value under key in table id, RLP decoded. ok is false if
// there is none or it does not decode.
func readRLP[V any](db database.Tables, id database.TableID, key []byte) (V, bool) {
	return read(db, id, key, decodeRLP[V])
}

// writeRLP stores v under key in table id, RLP encoded.
func writeRLP(db database.Tables, id database.TableID, key []byte, v any) {
	writeTable(db, id, key, encodeRLP(v))
}

// Head Header Hash operations.
// readHeadHeaderHash retrieves the hash of the current canonical head header.
func (c *ChainDB) readHeadHeaderHash() common.Hash {
	return readHash(c.db, database.HeadHeaderHash, nil)
}

// writeHeadHeaderHash stores the hash of the current canonical head header.
func (c *ChainDB) writeHeadHeaderHash(hash common.Hash) {
	writeHash(c.db, database.HeadHeaderHash, nil, hash)
}

// Block Hash operations.
func (c *ChainDB) ReadHeadBlockHash() common.Hash {
	return readHash(c.db, database.HeadBlockHash, nil)
}

// writeHeadBlockHash stores the head block's hash.
func (c *ChainDB) writeHeadBlockHash(hash common.Hash) {
	writeHash(c.db, database.HeadBlockHash, nil, hash)
}

// Head Fast Block Hash operations.
// readHeadFastBlockHash retrieves the hash of the current fast-sync head block.
func (c *ChainDB) readHeadFastBlockHash() common.Hash {
	return readHash(c.db, database.HeadFastBlockHash, nil)
}

// writeHeadFastBlockHash stores the hash of the current fast-sync head block.
func (c *ChainDB) writeHeadFastBlockHash(hash common.Hash) {
	writeHash(c.db, database.HeadFastBlockHash, nil, hash)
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

// readDatabaseVersion returns the version of the database, and false if none
// is stored.
func (c *ChainDB) readDatabaseVersion() (uint64, bool) {
	return readRLP[uint64](c.db, database.DatabaseVersion, nil)
}

// writeDatabaseVersion stores the version number of the database
func (c *ChainDB) writeDatabaseVersion(version uint64) {
	writeRLP(c.db, database.DatabaseVersion, nil, version)
}

// (Block)Header operations.
// hasHeader verifies the existence of a block header corresponding to the hash.
func (c *ChainDB) hasHeader(hash common.Hash, number uint64) bool {
	if c.cache.header.has(hash) {
		return true
	}
	ok, err := c.db.Table(database.Headers).Has(numHashKey(number, hash))
	return ok && err == nil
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

// readHeaderRLP returns the RLP of a header, and false if there is none.
func (c *ChainDB) readHeaderRLP(hash common.Hash, number uint64) ([]byte, bool) {
	return readTable(c.db, database.Headers, numHashKey(number, hash))
}

// newBodiesBatch returns a batch to write bodies with PutBodyToBatch.
func (c *ChainDB) newBodiesBatch() database.Batch { return c.db.Table(database.Bodies).NewBatch() }

// newReceiptsBatch returns a batch to write receipts with PutReceiptsToBatch.
func (c *ChainDB) newReceiptsBatch() database.Batch {
	return c.db.Table(database.Receipts).NewBatch()
}

// newTxLookupsBatch returns a batch to write tx lookup entries with
// PutTxLookupEntriesToBatch.
func (c *ChainDB) newTxLookupsBatch() database.Batch {
	return c.db.Table(database.TxLookups).NewBatch()
}

// deleteTxLookupEntry removes all transaction data associated with a hash.
func (c *ChainDB) deleteTxLookupEntry(hash common.Hash) {
	deleteTable(c.db, database.TxLookups, hash.Bytes())
}

func (c *ChainDB) deleteBadBlocks() {
	if err := c.db.Table(database.BadBlocks).Delete(nil); err != nil {
		logger.Crit("Failed to delete bad blocks", "err", err)
	}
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
	ok, err := c.db.Table(database.Bodies).Has(numHashKey(number, hash))
	return ok && err == nil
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
		if data, err := rlp.EncodeToBytes(body); err != nil {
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

// writeBody storea a block body into the database.
func (c *ChainDB) writeBody(hash common.Hash, number uint64, body *types.Body) {
	c.writeBodyRLP(hash, number, encodeRLP(body))
}

func (c *ChainDB) putBodyToBatch(batch database.Batch, hash common.Hash, number uint64, body *types.Body) {
	if err := batch.Put(numHashKey(number, hash), encodeRLP(body)); err != nil {
		logger.Crit("Failed to store block body", "err", err)
	}
}

// writeBodyRLP stores an RLP encoded block body into the database.
func (c *ChainDB) writeBodyRLP(hash common.Hash, number uint64, rlp rlp.RawValue) {
	c.cache.bodyRLP.add(hash, rlp)
	writeTable(c.db, database.Bodies, numHashKey(number, hash), rlp)
}

// deleteBody removes all block body data associated with a hash.
func (c *ChainDB) deleteBody(hash common.Hash, number uint64) {
	deleteTable(c.db, database.Bodies, numHashKey(number, hash))
	c.cache.body.remove(hash)
	c.cache.bodyRLP.remove(hash)
}

// TotalDifficulty operations.
// readTd retrieves a block's total blockscore corresponding to the hash.
func (c *ChainDB) readTd(hash common.Hash, number uint64) *big.Int {
	td, _ := c.cache.td.read(c.db, hash, database.TotalBlockScores, numHashKey(number, hash), decodeRLP[*big.Int])
	return td
}

// writeTd stores the total blockscore of a block into the database.
func (c *ChainDB) writeTd(hash common.Hash, number uint64, td *big.Int) {
	writeTable(c.db, database.TotalBlockScores, numHashKey(number, hash), encodeRLP(td))
	c.cache.td.add(hash, td)
}

// deleteTd removes all block total blockscore data associated with a hash.
func (c *ChainDB) deleteTd(hash common.Hash, number uint64) {
	deleteTable(c.db, database.TotalBlockScores, numHashKey(number, hash))
	c.cache.td.remove(hash)
}

// Receipts operations.
// ReadReceipt retrieves a receipt, blockHash, blockNumber and receiptIndex found by the given txHash.
func (c *ChainDB) ReadReceipt(txHash common.Hash) (*types.Receipt, common.Hash, uint64, uint64) {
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
	rs, _ := read(c.db, database.Receipts, numHashKey(number, blockHash), decodeReceipts)
	return rs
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
	c.putReceiptsToPutter(c.db.Table(database.Receipts), hash, number, receipts, true)
}

func (c *ChainDB) putReceiptsToBatch(batch database.Batch, hash common.Hash, number uint64, receipts types.Receipts) {
	c.putReceiptsToPutter(batch, hash, number, receipts, false)
}

func (c *ChainDB) putReceiptsToPutter(w database.KeyValueWriter, hash common.Hash, number uint64, rs types.Receipts, addToCache bool) {
	if addToCache {
		for _, receipt := range rs {
			c.cache.txReceipt.add(receipt.TxHash, receipt)
		}
	}
	stored := make([]*types.ReceiptForStorage, len(rs))
	for i, r := range rs {
		stored[i] = (*types.ReceiptForStorage)(r)
	}
	if err := w.Put(numHashKey(number, hash), encodeRLP(stored)); err != nil {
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

// readBlock reads the block of hash. A nil number is looked up by hash if the
// block is not cached.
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
	blob, err := c.db.Table(database.BadBlocks).Get(nil)
	if err != nil {
		return nil
	}
	var badBlocks badBlockList
	if err := rlp.DecodeBytes(blob, &badBlocks); err != nil {
		return nil
	}
	for _, bad := range badBlocks {
		if bad.Header.Hash() == hash {
			return types.NewBlockWithHeader(bad.Header).WithBody(bad.Body.Transactions)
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
	entry, ok := read(c.db, database.TxLookups, hash.Bytes(), decodeRLP[*txLookupEntry])
	if !ok {
		return common.Hash{}, 0, 0
	}
	return entry.BlockHash, entry.BlockIndex, entry.Index
}

// writeTxLookupEntries stores a positional metadata for every transaction from
// a block, enabling hash based transaction and receipt lookups.
func (c *ChainDB) writeTxLookupEntries(block *types.Block) {
	putTxLookupEntries(c.db.Table(database.TxLookups), block, nil)
}

func (c *ChainDB) writeAndCacheTxLookupEntries(block *types.Block) error {
	batch := c.db.Table(database.TxLookups).NewBatch()
	defer batch.Release()
	putTxLookupEntries(batch, block, func(tx *types.Transaction, entry *txLookupEntry) {
		c.cache.txAndLookup.add(tx.Hash(), &TransactionLookup{tx, entry})
	})
	if err := batch.Write(); err != nil {
		logger.Crit("Failed to write TxLookupEntries in batch", "err", err, "blockNumber", block.Number())
		return err
	}
	return nil
}

func (c *ChainDB) putTxLookupEntriesToBatch(batch database.Batch, block *types.Block) {
	putTxLookupEntries(batch, block, nil)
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
		if err := w.Put(tx.Hash().Bytes(), encodeRLP(entry)); err != nil {
			logger.Crit("Failed to store transaction lookup entry", "err", err)
		}
		if written != nil {
			written(tx, entry)
		}
	}
}

// ReadTxAndLookupInfo retrieves a specific transaction from the database, along with
// its added positional metadata.
func (c *ChainDB) ReadTxAndLookupInfo(hash common.Hash) (*types.Transaction, common.Hash, uint64, uint64) {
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

// ReadTxHashFromSenderTxHash retrieves a txHash corresponding to the given senderTxHash.
func (c *ChainDB) ReadTxHashFromSenderTxHash(senderTxHash common.Hash) common.Hash {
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

// clearHeaderChainCache calls cacheManager.clearHeaderChainCache to flush out caches of HeaderChain.
func (c *ChainDB) clearHeaderChainCache() {
	c.cache.clearHeaderChainCache()
}

// clearBlockChainCache calls cacheManager.clearBlockChainCache to flush out caches of BlockChain.
func (c *ChainDB) clearBlockChainCache() {
	c.cache.clearBlockChainCache()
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

// headBackups are the head tables that keep a backup: the queue of their recent
// hashes, of which the oldest is stored in the backup table id.
var headBackups = map[database.TableID]struct {
	q  *backupHashQueue
	id database.TableID
}{
	database.HeadBlockHash:     {new(backupHashQueue), database.HeadBlockBackupHash},
	database.HeadFastBlockHash: {new(backupHashQueue), database.HeadFastBlockBackupHash},
}

const backupHashCnt = 128

type backupHashQueue struct {
	backupHashes [backupHashCnt]common.Hash
	idx          int
}

func (b *backupHashQueue) push(h common.Hash) {
	b.backupHashes[b.idx%backupHashCnt] = h
	b.idx = (b.idx + 1) % backupHashCnt
}

func (b *backupHashQueue) pop() common.Hash {
	if b.backupHashes[b.idx] == (common.Hash{}) {
		return common.Hash{}
	}
	return b.backupHashes[b.idx]
}

type chainCacheKey struct{}

// cacheOf returns the chain cache of db, shared by its users.
func cacheOf(db database.Tables) *cacheManager {
	return db.Attach(chainCacheKey{}, func() any { return newCacheManager() }).(*cacheManager)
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

func decodeReceipts(b []byte) (types.Receipts, error) {
	stored, err := decodeRLP[[]*types.ReceiptForStorage](b)
	if err != nil {
		return nil, err
	}
	receipts := make(types.Receipts, len(stored))
	for i, r := range stored {
		receipts[i] = (*types.Receipt)(r)
	}
	return receipts, nil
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
