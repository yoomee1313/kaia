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
	db    database.DBManager
	cache *chainCache
}

// NewChainDB returns the chain data in db.
func NewChainDB(db database.DBManager) *ChainDB {
	return &ChainDB{db: db, cache: cacheOf(db)}
}

// Keys of the chain tables. Data item prefixes use a single byte to avoid
// mixing data types; `i` is avoided, as it is used for indexes.
var (
	// HeaderDB
	headerPrefix       = []byte("h") // headerPrefix + num (uint64 big endian) + hash -> header
	headerTDSuffix     = []byte("t") // headerPrefix + num (uint64 big endian) + hash + headerTDSuffix -> td
	headerHashSuffix   = []byte("n") // headerPrefix + num (uint64 big endian) + headerHashSuffix -> hash
	headerNumberPrefix = []byte("H") // headerNumberPrefix + hash -> num (uint64 big endian)

	headHeaderKey          = []byte("LastHeader")      // hash of the latest known header
	headBlockKey           = []byte("LastBlock")       // hash of the latest known full block
	headBlockBackupKey     = []byte("LastBlockBackup") // headBlockKey of backupHashCnt writes ago
	headFastBlockKey       = []byte("LastFast")        // hash of the latest known incomplete block during fast sync
	headFastBlockBackupKey = []byte("LastFastBackup")  // headFastBlockKey of backupHashCnt writes ago

	// BodyDB
	blockBodyPrefix = []byte("b") // blockBodyPrefix + num (uint64 big endian) + hash -> block body

	// ReceiptsDB
	blockReceiptsPrefix = []byte("r") // blockReceiptsPrefix + num (uint64 big endian) + hash -> block receipts

	// TxLookUpEntryDB
	txLookupPrefix = []byte("l") // txLookupPrefix + hash -> transaction/receipt lookup metadata

	// MiscDB
	senderTxHashToTxHashPrefix = []byte("SenderTxHash") // senderTxHashToTxHashPrefix + sender tx hash -> tx hash
	badBlockKey                = []byte("InvalidBlock") // list of bad blocks seen by local
	configPrefix               = []byte("klay-config-") // configPrefix + genesis hash -> chain config
	databaseVerisionKey        = []byte("DatabaseVersion")
)

// headerKey = headerPrefix + num (uint64 big endian) + hash
func headerKey(number uint64, hash common.Hash) []byte {
	return append(append(headerPrefix, common.Int64ToByteBigEndian(number)...), hash.Bytes()...)
}

// headerTDKey = headerPrefix + num (uint64 big endian) + hash + headerTDSuffix
func headerTDKey(number uint64, hash common.Hash) []byte {
	return append(headerKey(number, hash), headerTDSuffix...)
}

// headerHashKey = headerPrefix + num (uint64 big endian) + headerHashSuffix
func headerHashKey(number uint64) []byte {
	return append(append(headerPrefix, common.Int64ToByteBigEndian(number)...), headerHashSuffix...)
}

// headerNumberKey = headerNumberPrefix + hash
func headerNumberKey(hash common.Hash) []byte {
	return append(headerNumberPrefix, hash.Bytes()...)
}

// blockBodyKey = blockBodyPrefix + num (uint64 big endian) + hash
func blockBodyKey(number uint64, hash common.Hash) []byte {
	return append(append(blockBodyPrefix, common.Int64ToByteBigEndian(number)...), hash.Bytes()...)
}

// blockReceiptsKey = blockReceiptsPrefix + num (uint64 big endian) + hash
func blockReceiptsKey(number uint64, hash common.Hash) []byte {
	return append(append(blockReceiptsPrefix, common.Int64ToByteBigEndian(number)...), hash.Bytes()...)
}

// txLookupKey = txLookupPrefix + hash
func txLookupKey(hash common.Hash) []byte {
	return append(txLookupPrefix, hash.Bytes()...)
}

// senderTxHashToTxHashKey = senderTxHashToTxHashPrefix + sender tx hash
func senderTxHashToTxHashKey(senderTxHash common.Hash) []byte {
	return append(senderTxHashToTxHashPrefix, senderTxHash.Bytes()...)
}

// configKey = configPrefix + hash
func configKey(hash common.Hash) []byte {
	return append(configPrefix, hash.Bytes()...)
}

// Head Header Hash operations.
// readHeadHeaderHash retrieves the hash of the current canonical head header.
func (c *ChainDB) readHeadHeaderHash() common.Hash {
	data, _ := c.db.Table(database.HeaderDB).Get(headHeaderKey)
	if len(data) == 0 {
		return common.Hash{}
	}
	return common.BytesToHash(data)
}

// writeHeadHeaderHash stores the hash of the current canonical head header.
func (c *ChainDB) writeHeadHeaderHash(hash common.Hash) {
	if err := c.db.Table(database.HeaderDB).Put(headHeaderKey, hash.Bytes()); err != nil {
		logger.Crit("Failed to store last header's hash", "err", err)
	}
}

// Block Hash operations.
func (c *ChainDB) ReadHeadBlockHash() common.Hash {
	data, _ := c.db.Table(database.HeaderDB).Get(headBlockKey)
	if len(data) == 0 {
		return common.Hash{}
	}
	return common.BytesToHash(data)
}

// Block Backup Hash operations.
func (c *ChainDB) readHeadBlockBackupHash() common.Hash {
	data, _ := c.db.Table(database.HeaderDB).Get(headBlockBackupKey)
	if len(data) == 0 {
		return common.Hash{}
	}
	return common.BytesToHash(data)
}

// writeHeadBlockHash stores the head block's hash.
func (c *ChainDB) writeHeadBlockHash(hash common.Hash) {
	c.cache.headBlockQ.push(hash)

	if err := c.db.Table(database.HeaderDB).Put(headBlockKey, hash.Bytes()); err != nil {
		logger.Crit("Failed to store last block's hash", "err", err)
	}

	backupHash := c.cache.headBlockQ.pop()
	if backupHash == (common.Hash{}) {
		return
	}
	if err := c.db.Table(database.HeaderDB).Put(headBlockBackupKey, backupHash.Bytes()); err != nil {
		logger.Crit("Failed to store last block's backup hash", "err", err)
	}
}

// Head Fast Block Hash operations.
// readHeadFastBlockHash retrieves the hash of the current fast-sync head block.
func (c *ChainDB) readHeadFastBlockHash() common.Hash {
	data, _ := c.db.Table(database.HeaderDB).Get(headFastBlockKey)
	if len(data) == 0 {
		return common.Hash{}
	}
	return common.BytesToHash(data)
}

// Head Fast Block Backup Hash operations.
// readHeadFastBlockBackupHash retrieves the hash of the current fast-sync head block.
func (c *ChainDB) readHeadFastBlockBackupHash() common.Hash {
	data, _ := c.db.Table(database.HeaderDB).Get(headFastBlockBackupKey)
	if len(data) == 0 {
		return common.Hash{}
	}
	return common.BytesToHash(data)
}

// writeHeadFastBlockHash stores the hash of the current fast-sync head block.
func (c *ChainDB) writeHeadFastBlockHash(hash common.Hash) {
	c.cache.headFastBlockQ.push(hash)

	if err := c.db.Table(database.HeaderDB).Put(headFastBlockKey, hash.Bytes()); err != nil {
		logger.Crit("Failed to store last fast block's hash", "err", err)
	}

	backupHash := c.cache.headFastBlockQ.pop()
	if backupHash == (common.Hash{}) {
		return
	}
	if err := c.db.Table(database.HeaderDB).Put(headFastBlockBackupKey, backupHash.Bytes()); err != nil {
		logger.Crit("Failed to store last fast block's backup hash", "err", err)
	}
}

// writeTxLookupEntries stores a positional metadata for every transaction from
// a block, enabling hash based transaction and receipt lookups.
func (c *ChainDB) writeTxLookupEntries(block *types.Block) {
	putTxLookupEntries(c.db.Table(database.TxLookUpEntryDB), block)
}

// putTxLookupEntries puts the lookup entry of every transaction in block to w.
func putTxLookupEntries(w database.KeyValueWriter, block *types.Block) {
	for i, tx := range block.Transactions() {
		entry := txLookupEntry{
			BlockHash:  block.Hash(),
			BlockIndex: block.NumberU64(),
			Index:      uint64(i),
		}
		data, err := rlp.EncodeToBytes(entry)
		if err != nil {
			logger.Crit("Failed to encode transaction lookup entry", "err", err)
		}
		if err := w.Put(txLookupKey(tx.Hash()), data); err != nil {
			logger.Crit("Failed to store transaction lookup entry", "err", err)
		}
	}
}

// deleteTxLookupEntry removes all transaction data associated with a hash.
func (c *ChainDB) deleteTxLookupEntry(hash common.Hash) {
	if err := c.db.Table(database.TxLookUpEntryDB).Delete(txLookupKey(hash)); err != nil {
		logger.Crit("Failed to delete tx lookup key", "err", err)
	}
}

// NewSenderTxHashToTxHashBatch returns a batch to write senderTxHash to txHash mapping information.
func (c *ChainDB) NewSenderTxHashToTxHashBatch() database.Batch {
	return c.db.NewBatch(database.MiscDB) // batch.Release should be called from caller
}

// readDatabaseVersion retrieves the version number of the database.
func (c *ChainDB) readDatabaseVersion() *uint64 {
	var version uint64

	enc, _ := c.db.Table(database.MiscDB).Get(databaseVerisionKey)
	if len(enc) == 0 {
		return nil
	}

	if err := rlp.DecodeBytes(enc, &version); err != nil {
		logger.Error("Failed to decode database version", "err", err)
		return nil
	}

	return &version
}

// writeDatabaseVersion stores the version number of the database
func (c *ChainDB) writeDatabaseVersion(version uint64) {
	enc, err := rlp.EncodeToBytes(version)
	if err != nil {
		logger.Crit("Failed to encode database version", "err", err)
	}
	if err := c.db.Table(database.MiscDB).Put(databaseVerisionKey, enc); err != nil {
		logger.Crit("Failed to store the database version", "err", err)
	}
}

// ReadChainConfig retrieves the consensus settings based on the given genesis hash.
func (c *ChainDB) ReadChainConfig(hash common.Hash) (*params.ChainConfig, error) {
	data, _ := c.db.Table(database.MiscDB).Get(configKey(hash))
	if len(data) == 0 {
		return nil, nil
	}
	var config params.ChainConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	return &config, nil
}

func (c *ChainDB) WriteChainConfig(hash common.Hash, cfg *params.ChainConfig) {
	if cfg == nil {
		return
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		logger.Crit("Failed to JSON encode chain config", "err", err)
	}
	if err := c.db.Table(database.MiscDB).Put(configKey(hash), data); err != nil {
		logger.Crit("Failed to store chain config", "err", err)
	}
}

// Canonical Hash operations.
// ReadCanonicalHash retrieves the hash assigned to a canonical block number.
func (c *ChainDB) ReadCanonicalHash(number uint64) common.Hash {
	if cached := c.cache.readCanonicalHashCache(number); !common.EmptyHash(cached) {
		return cached
	}

	data, _ := c.db.Table(database.HeaderDB).Get(headerHashKey(number))
	if len(data) == 0 {
		return common.Hash{}
	}

	hash := common.BytesToHash(data)
	c.cache.writeCanonicalHashCache(number, hash)
	return hash
}

// writeCanonicalHash stores the hash assigned to a canonical block number.
func (c *ChainDB) writeCanonicalHash(hash common.Hash, number uint64) {
	if err := c.db.Table(database.HeaderDB).Put(headerHashKey(number), hash.Bytes()); err != nil {
		logger.Crit("Failed to store number to hash mapping", "err", err)
	}
	c.cache.writeCanonicalHashCache(number, hash)
}

// deleteCanonicalHash removes the number to hash canonical mapping.
func (c *ChainDB) deleteCanonicalHash(number uint64) {
	if err := c.db.Table(database.HeaderDB).Delete(headerHashKey(number)); err != nil {
		logger.Crit("Failed to delete number to hash mapping", "err", err)
	}
	c.cache.writeCanonicalHashCache(number, common.Hash{})
}

// (Block)Header operations.
// hasHeader verifies the existence of a block header corresponding to the hash.
func (c *ChainDB) hasHeader(hash common.Hash, number uint64) bool {
	if c.cache.hasHeaderInCache(hash) {
		return true
	}

	if has, err := c.db.Table(database.HeaderDB).Has(headerKey(number, hash)); !has || err != nil {
		return false
	}
	return true
}

// readHeader retrieves the block header corresponding to the hash.
func (c *ChainDB) readHeader(hash common.Hash, number uint64) *types.Header {
	if cachedHeader := c.cache.readHeaderCache(hash); cachedHeader != nil {
		return cachedHeader
	}

	data := c.readHeaderRLP(hash, number)
	if len(data) == 0 {
		return nil
	}
	header := new(types.Header)
	if err := rlp.Decode(bytes.NewReader(data), header); err != nil {
		logger.Error("Invalid block header RLP", "hash", hash, "err", err)
		return nil
	}

	// Write to cache before returning found value.
	c.cache.writeHeaderCache(hash, header)
	return header
}

// readHeaderRLP retrieves a block header in its raw RLP database encoding.
func (c *ChainDB) readHeaderRLP(hash common.Hash, number uint64) rlp.RawValue {
	data, _ := c.db.Table(database.HeaderDB).Get(headerKey(number, hash))
	return data
}

// writeHeader stores a block header into the database and also stores the hash-
// to-number mapping.
func (c *ChainDB) writeHeader(header *types.Header) {
	// Write the hash -> number mapping
	var (
		hash    = header.Hash()
		number  = header.Number.Uint64()
		encoded = common.Int64ToByteBigEndian(number)
	)
	key := headerNumberKey(hash)
	if err := c.db.Table(database.HeaderDB).Put(key, encoded); err != nil {
		logger.Crit("Failed to store hash to number mapping", "err", err)
	}
	// Write the encoded header
	data, err := rlp.EncodeToBytes(header)
	if err != nil {
		logger.Crit("Failed to RLP encode header", "err", err)
	}
	key = headerKey(number, hash)
	if err := c.db.Table(database.HeaderDB).Put(key, data); err != nil {
		logger.Crit("Failed to store header", "err", err)
	}

	// Write to cache at the end of successful write.
	c.cache.writeHeaderCache(hash, header)
	c.cache.writeBlockNumberCache(hash, number)
}

// deleteHeader removes all block header data associated with a hash.
func (c *ChainDB) deleteHeader(hash common.Hash, number uint64) {
	if err := c.db.Table(database.HeaderDB).Delete(headerKey(number, hash)); err != nil {
		logger.Crit("Failed to delete header", "err", err)
	}
	if err := c.db.Table(database.HeaderDB).Delete(headerNumberKey(hash)); err != nil {
		logger.Crit("Failed to delete hash to number mapping", "err", err)
	}

	// Delete cache at the end of successful delete.
	c.cache.deleteHeaderCache(hash)
	c.cache.deleteBlockNumberCache(hash)
}

// Head Number operations.
// readHeaderNumber returns the header number assigned to a hash.
func (c *ChainDB) readHeaderNumber(hash common.Hash) *uint64 {
	if cachedHeaderNumber := c.cache.readBlockNumberCache(hash); cachedHeaderNumber != nil {
		return cachedHeaderNumber
	}

	data, _ := c.db.Table(database.HeaderDB).Get(headerNumberKey(hash))
	if len(data) != 8 {
		return nil
	}
	number := binary.BigEndian.Uint64(data)

	// Write to cache before returning found value.
	c.cache.writeBlockNumberCache(hash, number)
	return &number
}

// (Block)Body operations.
// hasBody verifies the existence of a block body corresponding to the hash.
func (c *ChainDB) hasBody(hash common.Hash, number uint64) bool {
	if has, err := c.db.Table(database.BodyDB).Has(blockBodyKey(number, hash)); !has || err != nil {
		return false
	}
	return true
}

// readBody retrieves the block body corresponding to the hash.
func (c *ChainDB) readBody(hash common.Hash, number uint64) *types.Body {
	if cachedBody := c.cache.readBodyCache(hash); cachedBody != nil {
		return cachedBody
	}

	data := c.readBodyRLP(hash, number)
	if len(data) == 0 {
		return nil
	}
	body := new(types.Body)
	if err := rlp.Decode(bytes.NewReader(data), body); err != nil {
		logger.Error("Invalid block body RLP", "hash", hash, "err", err)
		return nil
	}

	// Write to cache at the end of successful read.
	c.cache.writeBodyCache(hash, body)
	return body
}

// readBodyInCache retrieves the block body in bodyCache.
// It only searches cache.
func (c *ChainDB) readBodyInCache(hash common.Hash) *types.Body {
	return c.cache.readBodyCache(hash)
}

// readBodyRLP retrieves the block body (transactions) in RLP encoding.
func (c *ChainDB) readBodyRLP(hash common.Hash, number uint64) rlp.RawValue {
	// Short circuit if the rlp encoded body's already in the cache, retrieve otherwise
	if cachedBodyRLP := c.readBodyRLPInCache(hash); cachedBodyRLP != nil {
		return cachedBodyRLP
	}

	// find cached body and encode it to return
	if cachedBody := c.readBodyInCache(hash); cachedBody != nil {
		if bodyRLP, err := rlp.EncodeToBytes(cachedBody); err != nil {
			c.cache.writeBodyRLPCache(hash, bodyRLP)
			return bodyRLP
		}
	}

	// not found in cache, find body in database
	data, _ := c.db.Table(database.BodyDB).Get(blockBodyKey(number, hash))

	// Write to cache at the end of successful read.
	c.cache.writeBodyRLPCache(hash, data)
	return data
}

// readBodyRLPByHash retrieves the block body (transactions) in RLP encoding.
func (c *ChainDB) readBodyRLPByHash(hash common.Hash) rlp.RawValue {
	// Short circuit if the rlp encoded body's already in the cache, retrieve otherwise
	if cachedBodyRLP := c.readBodyRLPInCache(hash); cachedBodyRLP != nil {
		return cachedBodyRLP
	}

	// find cached body and encode it to return
	if cachedBody := c.readBodyInCache(hash); cachedBody != nil {
		if bodyRLP, err := rlp.EncodeToBytes(cachedBody); err != nil {
			c.cache.writeBodyRLPCache(hash, bodyRLP)
			return bodyRLP
		}
	}

	// not found in cache, find body in database
	number := c.readHeaderNumber(hash)
	if number == nil {
		return nil
	}

	data, _ := c.db.Table(database.BodyDB).Get(blockBodyKey(*number, hash))

	// Write to cache at the end of successful read.
	c.cache.writeBodyRLPCache(hash, data)
	return data
}

// readBodyRLPInCache retrieves the block body (transactions) in RLP encoding
// in bodyRLPCache. It only searches cache.
func (c *ChainDB) readBodyRLPInCache(hash common.Hash) rlp.RawValue {
	return c.cache.readBodyRLPCache(hash)
}

// writeBody storea a block body into the database.
func (c *ChainDB) writeBody(hash common.Hash, number uint64, body *types.Body) {
	data, err := rlp.EncodeToBytes(body)
	if err != nil {
		logger.Crit("Failed to RLP encode body", "err", err)
	}
	c.writeBodyRLP(hash, number, data)
}

// writeBodyRLP stores an RLP encoded block body into the database.
func (c *ChainDB) writeBodyRLP(hash common.Hash, number uint64, rlp rlp.RawValue) {
	c.cache.writeBodyRLPCache(hash, rlp)

	if err := c.db.Table(database.BodyDB).Put(blockBodyKey(number, hash), rlp); err != nil {
		logger.Crit("Failed to store block body", "err", err)
	}
}

// deleteBody removes all block body data associated with a hash.
func (c *ChainDB) deleteBody(hash common.Hash, number uint64) {
	if err := c.db.Table(database.BodyDB).Delete(blockBodyKey(number, hash)); err != nil {
		logger.Crit("Failed to delete block body", "err", err)
	}
	c.cache.deleteBodyCache(hash)
}

// TotalDifficulty operations.
// readTd retrieves a block's total blockscore corresponding to the hash.
func (c *ChainDB) readTd(hash common.Hash, number uint64) *big.Int {
	if cachedTd := c.cache.readTdCache(hash); cachedTd != nil {
		return cachedTd
	}

	data, _ := c.db.Table(database.MiscDB).Get(headerTDKey(number, hash))
	if len(data) == 0 {
		return nil
	}
	td := new(big.Int)
	if err := rlp.Decode(bytes.NewReader(data), td); err != nil {
		logger.Error("Invalid block total blockscore RLP", "hash", hash, "err", err)
		return nil
	}

	// Write to cache before returning found value.
	c.cache.writeTdCache(hash, td)
	return td
}

// writeTd stores the total blockscore of a block into the database.
func (c *ChainDB) writeTd(hash common.Hash, number uint64, td *big.Int) {
	data, err := rlp.EncodeToBytes(td)
	if err != nil {
		logger.Crit("Failed to RLP encode block total blockscore", "err", err)
	}
	if err := c.db.Table(database.MiscDB).Put(headerTDKey(number, hash), data); err != nil {
		logger.Crit("Failed to store block total blockscore", "err", err)
	}

	// Write to cache at the end of successful write.
	c.cache.writeTdCache(hash, td)
}

// deleteTd removes all block total blockscore data associated with a hash.
func (c *ChainDB) deleteTd(hash common.Hash, number uint64) {
	if err := c.db.Table(database.MiscDB).Delete(headerTDKey(number, hash)); err != nil {
		logger.Crit("Failed to delete block total blockscore", "err", err)
	}
	// Delete cache at the end of successful delete.
	c.cache.deleteTdCache(hash)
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
	// Retrieve the flattened receipt slice
	data, _ := c.db.Table(database.ReceiptsDB).Get(blockReceiptsKey(number, blockHash))
	if len(data) == 0 {
		return nil
	}
	// Convert the revceipts from their database form to their internal representation
	storageReceipts := []*types.ReceiptForStorage{}
	if err := rlp.DecodeBytes(data, &storageReceipts); err != nil {
		logger.Error("Invalid receipt array RLP", "blockHash", blockHash, "err", err)
		return nil
	}
	receipts := make(types.Receipts, len(storageReceipts))
	for i, receipt := range storageReceipts {
		receipts[i] = (*types.Receipt)(receipt)
	}
	return receipts
}

func (c *ChainDB) readReceiptsByBlockHash(hash common.Hash) types.Receipts {
	receipts := c.readBlockReceiptsInCache(hash)
	if receipts != nil {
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
	c.cache.writeBlockReceiptsCache(hash, receipts)

	// When putReceiptsToPutter is called from WriteReceipts, txReceipt is cached.
	c.putReceiptsToPutter(c.db.Table(database.ReceiptsDB), hash, number, receipts, true)
}

func (c *ChainDB) putReceiptsToPutter(putter database.KeyValueWriter, hash common.Hash, number uint64, receipts types.Receipts, addToCache bool) {
	// Convert the receipts into their database form and serialize them
	storageReceipts := make([]*types.ReceiptForStorage, len(receipts))
	for i, receipt := range receipts {
		storageReceipts[i] = (*types.ReceiptForStorage)(receipt)

		if addToCache {
			c.cache.writeTxReceiptCache(receipt.TxHash, receipt)
		}
	}
	bytes, err := rlp.EncodeToBytes(storageReceipts)
	if err != nil {
		logger.Crit("Failed to encode block receipts", "err", err)
	}
	// Store the flattened receipt slice
	if err := putter.Put(blockReceiptsKey(number, hash), bytes); err != nil {
		logger.Crit("Failed to store block receipts", "err", err)
	}
}

// deleteReceipts removes all receipt data associated with a block hash.
func (c *ChainDB) deleteReceipts(hash common.Hash, number uint64) {
	receipts := c.readReceipts(hash, number)

	if err := c.db.Table(database.ReceiptsDB).Delete(blockReceiptsKey(number, hash)); err != nil {
		logger.Crit("Failed to delete block receipts", "err", err)
	}

	// Delete blockReceiptsCache and txReceiptCache.
	c.cache.deleteBlockReceiptsCache(hash)
	if receipts != nil {
		for _, receipt := range receipts {
			c.cache.deleteTxReceiptCache(receipt.TxHash)
		}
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
	if cachedBlock := c.cache.readBlockCache(hash); cachedBlock != nil {
		return cachedBlock
	}

	header := c.readHeader(hash, number)
	if header == nil {
		return nil
	}

	body := c.readBody(hash, number)
	if body == nil {
		return nil
	}

	block := types.NewBlockWithHeader(header).WithBody(body.Transactions)

	// Write to cache at the end of successful write.
	c.cache.writeBlockCache(hash, block)
	return block
}

func (c *ChainDB) ReadBlockByHash(hash common.Hash) *types.Block {
	if cachedBlock := c.cache.readBlockCache(hash); cachedBlock != nil {
		return cachedBlock
	}

	number := c.readHeaderNumber(hash)
	if number == nil {
		return nil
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

	// Write to cache at the end of successful write.
	c.cache.writeBlockCache(hash, block)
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
	if c.cache.hasBlockInCache(hash) {
		return true
	}
	return c.hasBody(hash, number)
}

func (c *ChainDB) writeBlock(block *types.Block) {
	c.cache.writeBodyCache(block.Hash(), block.Body())
	c.cache.blockCache.Add(block.Hash(), block)

	c.writeBody(block.Hash(), block.NumberU64(), block.Body())
	c.writeHeader(block.Header())
}

func (c *ChainDB) deleteBlock(hash common.Hash, number uint64) {
	c.deleteReceipts(hash, number)
	c.deleteHeader(hash, number)
	c.deleteBody(hash, number)
	c.deleteTd(hash, number)
	c.cache.deleteBlockCache(hash)
}

// readBadBlock retrieves the bad block with the corresponding block hash.
func (c *ChainDB) readBadBlock(hash common.Hash) *types.Block {
	blob, err := c.db.Table(database.MiscDB).Get(badBlockKey)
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
	blob, err := c.db.Table(database.MiscDB).Get(badBlockKey)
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
	blob, err := c.db.Table(database.MiscDB).Get(badBlockKey)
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
	data, err := rlp.EncodeToBytes(badBlocks)
	if err != nil {
		logger.Crit("Failed to encode bad blocks", "err", err)
		return
	}
	if err := c.db.Table(database.MiscDB).Put(badBlockKey, data); err != nil {
		logger.Crit("Failed to write bad blocks", "err", err)
		return
	}
}

func (c *ChainDB) deleteBadBlocks() {
	if err := c.db.Table(database.MiscDB).Delete(badBlockKey); err != nil {
		logger.Crit("Failed to delete bad blocks", "err", err)
	}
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

// txLookupEntry is a positional metadata to help looking up the data content of
// a transaction or receipt given only its hash.
type txLookupEntry struct {
	BlockHash  common.Hash
	BlockIndex uint64
	Index      uint64
}

// readTxLookupEntry retrieves the positional metadata associated with a transaction
// hash to allow retrieving the transaction or receipt by hash.
func (c *ChainDB) readTxLookupEntry(hash common.Hash) (common.Hash, uint64, uint64) {
	data, _ := c.db.Table(database.TxLookUpEntryDB).Get(txLookupKey(hash))
	if len(data) == 0 {
		return common.Hash{}, 0, 0
	}
	var entry txLookupEntry
	if err := rlp.DecodeBytes(data, &entry); err != nil {
		logger.Error("Invalid transaction lookup entry RLP", "hash", hash, "err", err)
		return common.Hash{}, 0, 0
	}
	return entry.BlockHash, entry.BlockIndex, entry.Index
}

func (c *ChainDB) writeAndCacheTxLookupEntries(block *types.Block) error {
	batch := c.db.NewBatch(database.TxLookUpEntryDB)
	defer batch.Release()
	putTxLookupEntries(batch, block)

	// Write to cache at the end of successful Put.
	for i, tx := range block.Transactions() {
		entry := &txLookupEntry{
			BlockHash:  block.Hash(),
			BlockIndex: block.NumberU64(),
			Index:      uint64(i),
		}
		c.cache.writeTxAndLookupInfoCache(tx.Hash(), &transactionLookup{tx, entry})
	}
	if err := batch.Write(); err != nil {
		logger.Crit("Failed to write TxLookupEntries in batch", "err", err, "blockNumber", block.Number())
		return err
	}
	return nil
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

// PutSenderTxHashToTxHashToBatch 1) puts the given senderTxHash and txHash to the given batch and
// 2) writes the information to the cache.
func (c *ChainDB) PutSenderTxHashToTxHashToBatch(batch database.Batch, senderTxHash, txHash common.Hash) {
	if err := batch.Put(senderTxHashToTxHashKey(senderTxHash), txHash.Bytes()); err != nil {
		logger.Crit("Failed to write sender tx hash", "err", err)
	}

	c.cache.writeSenderTxHashToTxHashCache(senderTxHash, txHash)

	if batch.ValueSize() > database.IdealBatchSize {
		if err := batch.Write(); err != nil {
			logger.Crit("Failed to write sender tx hash", "err", err)
		}
		batch.Reset()
	}
}

// ReadTxHashFromSenderTxHash retrieves a txHash corresponding to the given senderTxHash.
func (c *ChainDB) ReadTxHashFromSenderTxHash(senderTxHash common.Hash) common.Hash {
	if txHash := c.cache.readSenderTxHashToTxHashCache(senderTxHash); !common.EmptyHash(txHash) {
		return txHash
	}

	data, _ := c.db.Table(database.MiscDB).Get(senderTxHashToTxHashKey(senderTxHash))
	if len(data) == 0 {
		return common.Hash{}
	}

	txHash := common.BytesToHash(data)
	c.cache.writeSenderTxHashToTxHashCache(senderTxHash, txHash)
	return txHash
}

// clearHeaderChainCache calls chainCache.clearHeaderChainCache to flush out caches of HeaderChain.
func (c *ChainDB) clearHeaderChainCache() {
	c.cache.clearHeaderChainCache()
}

// clearBlockChainCache calls chainCache.clearBlockChainCache to flush out caches of BlockChain.
func (c *ChainDB) clearBlockChainCache() {
	c.cache.clearBlockChainCache()
}

func (c *ChainDB) readTxAndLookupInfoInCache(hash common.Hash) (*types.Transaction, common.Hash, uint64, uint64) {
	return c.cache.readTxAndLookupInfoInCache(hash)
}

func (c *ChainDB) readBlockReceiptsInCache(blockHash common.Hash) types.Receipts {
	return c.cache.readBlockReceiptsInCache(blockHash)
}

func (c *ChainDB) readTxReceiptInCache(txHash common.Hash) *types.Receipt {
	return c.cache.readTxReceiptInCache(txHash)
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

// chainBatch collects block bodies, receipts and transaction lookup entries
// to write them together. Release must be called when it is no longer used.
type chainBatch struct {
	c         *ChainDB
	bodies    database.Batch
	receipts  database.Batch
	txLookups database.Batch
}

// newBatch returns a batch of block bodies, receipts and transaction lookup entries.
func (c *ChainDB) newBatch() *chainBatch {
	return &chainBatch{
		c:         c,
		bodies:    c.db.NewBatch(database.BodyDB),
		receipts:  c.db.NewBatch(database.ReceiptsDB),
		txLookups: c.db.NewBatch(database.TxLookUpEntryDB),
	}
}

// putBody puts a block body to the batch.
func (b *chainBatch) putBody(hash common.Hash, number uint64, body *types.Body) {
	data, err := rlp.EncodeToBytes(body)
	if err != nil {
		logger.Crit("Failed to RLP encode body", "err", err)
	}

	if err := b.bodies.Put(blockBodyKey(number, hash), data); err != nil {
		logger.Crit("Failed to store block body", "err", err)
	}
}

// putReceipts puts the receipts of a block to the batch. They are not cached.
func (b *chainBatch) putReceipts(hash common.Hash, number uint64, receipts types.Receipts) {
	b.c.putReceiptsToPutter(b.receipts, hash, number, receipts, false)
}

// putTxLookupEntries puts the lookup entry of every transaction in block to the batch.
func (b *chainBatch) putTxLookupEntries(block *types.Block) {
	putTxLookupEntries(b.txLookups, block)
}

// writeOverThreshold writes the parts of the batch that reached the ideal batch size.
func (b *chainBatch) writeOverThreshold() (int, error) {
	return database.WriteBatchesOverThreshold(b.bodies, b.receipts, b.txLookups)
}

// write writes the whole batch.
func (b *chainBatch) write() (int, error) {
	return database.WriteBatches(b.bodies, b.receipts, b.txLookups)
}

// release releases the batch.
func (b *chainBatch) release() {
	b.bodies.Release()
	b.receipts.Release()
	b.txLookups.Release()
}
