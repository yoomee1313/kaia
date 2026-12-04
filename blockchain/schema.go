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

// The chain data of the blockchain, read and written by table (storage/database).

// Canonical Hash operations.
// ReadCanonicalHash retrieves the hash assigned to a canonical block number.
func ReadCanonicalHash(db database.Tables, number uint64) common.Hash {
	if cached := cacheOf(db).readCanonicalHashCache(number); !common.EmptyHash(cached) {
		return cached
	}

	hash, ok, _ := read(db, database.CanonicalHashes, numberKey(number), decodeHash)
	if !ok {
		return common.Hash{}
	}
	cacheOf(db).writeCanonicalHashCache(number, hash)
	return hash
}

// WriteCanonicalHash stores the hash assigned to a canonical block number.
func WriteCanonicalHash(db database.Tables, hash common.Hash, number uint64) {
	if err := put(db, database.CanonicalHashes, numberKey(number), hash.Bytes()); err != nil {
		logger.Crit("Failed to store number to hash mapping", "err", err)
	}
	cacheOf(db).writeCanonicalHashCache(number, hash)
}

// DeleteCanonicalHash removes the number to hash canonical mapping.
func DeleteCanonicalHash(db database.Tables, number uint64) {
	if err := del(db, database.CanonicalHashes, numberKey(number)); err != nil {
		logger.Crit("Failed to delete number to hash mapping", "err", err)
	}
	cacheOf(db).writeCanonicalHashCache(number, common.Hash{})
}

// Head Header Hash operations.
// ReadHeadHeaderHash retrieves the hash of the current canonical head header.
func ReadHeadHeaderHash(db database.Tables) common.Hash {
	hash, _, _ := read(db, database.HeadHeaderHash, nil, decodeHash)
	return hash
}

// WriteHeadHeaderHash stores the hash of the current canonical head header.
func WriteHeadHeaderHash(db database.Tables, hash common.Hash) {
	if err := put(db, database.HeadHeaderHash, nil, hash.Bytes()); err != nil {
		logger.Crit("Failed to store last header's hash", "err", err)
	}
}

// Block Hash operations.
func ReadHeadBlockHash(db database.Tables) common.Hash {
	hash, _, _ := read(db, database.HeadBlockHash, nil, decodeHash)
	return hash
}

// Block Backup Hash operations.
func ReadHeadBlockBackupHash(db database.Tables) common.Hash {
	hash, _, _ := read(db, database.HeadBlockBackupHash, nil, decodeHash)
	return hash
}

// WriteHeadBlockHash stores the head block's hash.
func WriteHeadBlockHash(db database.Tables, hash common.Hash) {
	HeadBlockQ.push(hash)

	if err := put(db, database.HeadBlockHash, nil, hash.Bytes()); err != nil {
		logger.Crit("Failed to store last block's hash", "err", err)
	}

	backupHash := HeadBlockQ.pop()
	if backupHash == (common.Hash{}) {
		return
	}
	if err := put(db, database.HeadBlockBackupHash, nil, backupHash.Bytes()); err != nil {
		logger.Crit("Failed to store last block's backup hash", "err", err)
	}
}

// Head Fast Block Hash operations.
// ReadHeadFastBlockHash retrieves the hash of the current fast-sync head block.
func ReadHeadFastBlockHash(db database.Tables) common.Hash {
	hash, _, _ := read(db, database.HeadFastBlockHash, nil, decodeHash)
	return hash
}

// Head Fast Block Backup Hash operations.
// ReadHeadFastBlockBackupHash retrieves the hash of the current fast-sync head block.
func ReadHeadFastBlockBackupHash(db database.Tables) common.Hash {
	hash, _, _ := read(db, database.HeadFastBlockBackupHash, nil, decodeHash)
	return hash
}

// WriteHeadFastBlockHash stores the hash of the current fast-sync head block.
func WriteHeadFastBlockHash(db database.Tables, hash common.Hash) {
	FastBlockQ.push(hash)

	if err := put(db, database.HeadFastBlockHash, nil, hash.Bytes()); err != nil {
		logger.Crit("Failed to store last fast block's hash", "err", err)
	}

	backupHash := FastBlockQ.pop()
	if backupHash == (common.Hash{}) {
		return
	}
	if err := put(db, database.HeadFastBlockBackupHash, nil, backupHash.Bytes()); err != nil {
		logger.Crit("Failed to store last fast block's backup hash", "err", err)
	}
}

// Fast Trie Progress operations.
// ReadFastTrieProgress retrieves the number of tries nodes fast synced to allow
// reporting correct numbers across restarts.
func ReadFastTrieProgress(db database.Tables) uint64 {
	count, _, _ := read(db, database.FastTrieProgress, nil, decodeBigUint64)
	return count
}

// WriteFastTrieProgress stores the fast sync trie process counter to support
// retrieving it across restarts.
func WriteFastTrieProgress(db database.Tables, count uint64) {
	if err := put(db, database.FastTrieProgress, nil, new(big.Int).SetUint64(count).Bytes()); err != nil {
		logger.Crit("Failed to store fast sync trie progress", "err", err)
	}
}

// (Block)Header operations.
// HasHeader verifies the existence of a block header corresponding to the hash.
func HasHeader(db database.Tables, hash common.Hash, number uint64) bool {
	if cacheOf(db).hasHeaderInCache(hash) {
		return true
	}

	if ok, err := has(db, database.Headers, numHashKey(number, hash)); !ok || err != nil {
		return false
	}
	return true
}

// ReadHeader retrieves the block header corresponding to the hash.
func ReadHeader(db database.Tables, hash common.Hash, number uint64) *types.Header {
	if cachedHeader := cacheOf(db).readHeaderCache(hash); cachedHeader != nil {
		return cachedHeader
	}

	data := readHeaderRLP(db, hash, number)
	if len(data) == 0 {
		return nil
	}
	header := new(types.Header)
	if err := rlp.Decode(bytes.NewReader(data), header); err != nil {
		logger.Error("Invalid block header RLP", "hash", hash, "err", err)
		return nil
	}

	// Write to cache before returning found value.
	cacheOf(db).writeHeaderCache(hash, header)
	return header
}

// readHeaderRLP retrieves a block header in its raw RLP database encoding.
func readHeaderRLP(db database.Tables, hash common.Hash, number uint64) rlp.RawValue {
	data, _, _ := get(db, database.Headers, numHashKey(number, hash))
	return data
}

// WriteHeader stores a block header into the database and also stores the hash-
// to-number mapping.
func WriteHeader(db database.Tables, header *types.Header) {
	// Write the hash -> number mapping
	var (
		hash   = header.Hash()
		number = header.Number.Uint64()
	)
	if err := put(db, database.HeaderNumbers, hash.Bytes(), common.Int64ToByteBigEndian(number)); err != nil {
		logger.Crit("Failed to store hash to number mapping", "err", err)
	}
	// Write the encoded header
	data, err := rlp.EncodeToBytes(header)
	if err != nil {
		logger.Crit("Failed to RLP encode header", "err", err)
	}
	if err := put(db, database.Headers, numHashKey(number, hash), data); err != nil {
		logger.Crit("Failed to store header", "err", err)
	}

	// Write to cache at the end of successful write.
	cacheOf(db).writeHeaderCache(hash, header)
	cacheOf(db).writeBlockNumberCache(hash, number)
}

// DeleteHeader removes all block header data associated with a hash.
func DeleteHeader(db database.Tables, hash common.Hash, number uint64) {
	if err := del(db, database.Headers, numHashKey(number, hash)); err != nil {
		logger.Crit("Failed to delete header", "err", err)
	}
	if err := del(db, database.HeaderNumbers, hash.Bytes()); err != nil {
		logger.Crit("Failed to delete hash to number mapping", "err", err)
	}

	// Delete cache at the end of successful delete.
	cacheOf(db).deleteHeaderCache(hash)
	cacheOf(db).deleteBlockNumberCache(hash)
}

// Head Number operations.
// ReadHeaderNumber returns the header number assigned to a hash.
func ReadHeaderNumber(db database.Tables, hash common.Hash) *uint64 {
	if cachedHeaderNumber := cacheOf(db).readBlockNumberCache(hash); cachedHeaderNumber != nil {
		return cachedHeaderNumber
	}

	number, ok, _ := read(db, database.HeaderNumbers, hash.Bytes(), decodeUint64BE)
	if !ok {
		return nil
	}

	// Write to cache before returning found value.
	cacheOf(db).writeBlockNumberCache(hash, number)
	return &number
}

// (Block)Body operations.
// hasBody verifies the existence of a block body corresponding to the hash.
func hasBody(db database.Tables, hash common.Hash, number uint64) bool {
	if ok, err := has(db, database.Bodies, numHashKey(number, hash)); !ok || err != nil {
		return false
	}
	return true
}

// readBody retrieves the block body corresponding to the hash.
func readBody(db database.Tables, hash common.Hash, number uint64) *types.Body {
	if cachedBody := cacheOf(db).readBodyCache(hash); cachedBody != nil {
		return cachedBody
	}

	data := readBodyRLP(db, hash, number)
	if len(data) == 0 {
		return nil
	}
	body := new(types.Body)
	if err := rlp.Decode(bytes.NewReader(data), body); err != nil {
		logger.Error("Invalid block body RLP", "hash", hash, "err", err)
		return nil
	}

	// Write to cache at the end of successful read.
	cacheOf(db).writeBodyCache(hash, body)
	return body
}

// readBodyInCache retrieves the block body in bodyCache.
// It only searches cache.
func readBodyInCache(db database.Tables, hash common.Hash) *types.Body {
	return cacheOf(db).readBodyCache(hash)
}

// readBodyRLP retrieves the block body (transactions) in RLP encoding.
func readBodyRLP(db database.Tables, hash common.Hash, number uint64) rlp.RawValue {
	// Short circuit if the rlp encoded body's already in the cache, retrieve otherwise
	if cachedBodyRLP := readBodyRLPInCache(db, hash); cachedBodyRLP != nil {
		return cachedBodyRLP
	}

	// find cached body and encode it to return
	if cachedBody := readBodyInCache(db, hash); cachedBody != nil {
		if bodyRLP, err := rlp.EncodeToBytes(cachedBody); err != nil {
			cacheOf(db).writeBodyRLPCache(hash, bodyRLP)
			return bodyRLP
		}
	}

	// not found in cache, find body in database
	data, _, _ := get(db, database.Bodies, numHashKey(number, hash))

	// Write to cache at the end of successful read.
	cacheOf(db).writeBodyRLPCache(hash, data)
	return data
}

// ReadBodyRLPByHash retrieves the block body (transactions) in RLP encoding.
func ReadBodyRLPByHash(db database.Tables, hash common.Hash) rlp.RawValue {
	// Short circuit if the rlp encoded body's already in the cache, retrieve otherwise
	if cachedBodyRLP := readBodyRLPInCache(db, hash); cachedBodyRLP != nil {
		return cachedBodyRLP
	}

	// find cached body and encode it to return
	if cachedBody := readBodyInCache(db, hash); cachedBody != nil {
		if bodyRLP, err := rlp.EncodeToBytes(cachedBody); err != nil {
			cacheOf(db).writeBodyRLPCache(hash, bodyRLP)
			return bodyRLP
		}
	}

	// not found in cache, find body in database
	number := ReadHeaderNumber(db, hash)
	if number == nil {
		return nil
	}

	data, _, _ := get(db, database.Bodies, numHashKey(*number, hash))

	// Write to cache at the end of successful read.
	cacheOf(db).writeBodyRLPCache(hash, data)
	return data
}

// readBodyRLPInCache retrieves the block body (transactions) in RLP encoding
// in bodyRLPCache. It only searches cache.
func readBodyRLPInCache(db database.Tables, hash common.Hash) rlp.RawValue {
	return cacheOf(db).readBodyRLPCache(hash)
}

// writeBody storea a block body into the database.
func writeBody(db database.Tables, hash common.Hash, number uint64, body *types.Body) {
	data, err := rlp.EncodeToBytes(body)
	if err != nil {
		logger.Crit("Failed to RLP encode body", "err", err)
	}
	writeBodyRLP(db, hash, number, data)
}

func PutBodyToBatch(db database.Tables, batch database.Batch, hash common.Hash, number uint64, body *types.Body) {
	data, err := rlp.EncodeToBytes(body)
	if err != nil {
		logger.Crit("Failed to RLP encode body", "err", err)
	}
	if err := batch.Put(numHashKey(number, hash), data); err != nil {
		logger.Crit("Failed to store block body", "err", err)
	}
}

// writeBodyRLP stores an RLP encoded block body into the database.
func writeBodyRLP(db database.Tables, hash common.Hash, number uint64, rlp rlp.RawValue) {
	cacheOf(db).writeBodyRLPCache(hash, rlp)

	if err := put(db, database.Bodies, numHashKey(number, hash), rlp); err != nil {
		logger.Crit("Failed to store block body", "err", err)
	}
}

// DeleteBody removes all block body data associated with a hash.
func DeleteBody(db database.Tables, hash common.Hash, number uint64) {
	if err := del(db, database.Bodies, numHashKey(number, hash)); err != nil {
		logger.Crit("Failed to delete block body", "err", err)
	}
	cacheOf(db).deleteBodyCache(hash)
}

// TotalDifficulty operations.
// ReadTd retrieves a block's total blockscore corresponding to the hash.
func ReadTd(db database.Tables, hash common.Hash, number uint64) *big.Int {
	if cachedTd := cacheOf(db).readTdCache(hash); cachedTd != nil {
		return cachedTd
	}

	td, ok, err := read(db, database.TotalBlockScores, numHashKey(number, hash), decodeRLPPtr[big.Int])
	if isDecodeError(err) {
		logger.Error("Invalid block total blockscore RLP", "hash", hash, "err", err)
		return nil
	}
	if !ok {
		return nil
	}

	// Write to cache before returning found value.
	cacheOf(db).writeTdCache(hash, td)
	return td
}

// WriteTd stores the total blockscore of a block into the database.
func WriteTd(db database.Tables, hash common.Hash, number uint64, td *big.Int) {
	data, err := rlp.EncodeToBytes(td)
	if err != nil {
		logger.Crit("Failed to RLP encode block total blockscore", "err", err)
	}
	if err := put(db, database.TotalBlockScores, numHashKey(number, hash), data); err != nil {
		logger.Crit("Failed to store block total blockscore", "err", err)
	}

	// Write to cache at the end of successful write.
	cacheOf(db).writeTdCache(hash, td)
}

// DeleteTd removes all block total blockscore data associated with a hash.
func DeleteTd(db database.Tables, hash common.Hash, number uint64) {
	if err := del(db, database.TotalBlockScores, numHashKey(number, hash)); err != nil {
		logger.Crit("Failed to delete block total blockscore", "err", err)
	}
	// Delete cache at the end of successful delete.
	cacheOf(db).deleteTdCache(hash)
}

// Receipts operations.
// ReadReceipt retrieves a receipt, blockHash, blockNumber and receiptIndex found by the given txHash.
func ReadReceipt(db database.Tables, txHash common.Hash) (*types.Receipt, common.Hash, uint64, uint64) {
	blockHash, blockNumber, receiptIndex := readTxLookupEntry(db, txHash)
	if blockHash == (common.Hash{}) {
		return nil, common.Hash{}, 0, 0
	}
	receipts := ReadReceipts(db, blockHash, blockNumber)
	if len(receipts) <= int(receiptIndex) {
		logger.Error("Receipt refereced missing", "number", blockNumber, "txHash", blockHash, "index", receiptIndex)
		return nil, common.Hash{}, 0, 0
	}
	return receipts[receiptIndex], blockHash, blockNumber, receiptIndex
}

// ReadReceipts retrieves all the transaction receipts belonging to a block.
func ReadReceipts(db database.Tables, blockHash common.Hash, number uint64) types.Receipts {
	rs, ok, err := read(db, database.Receipts, numHashKey(number, blockHash), decodeReceipts)
	if isDecodeError(err) {
		logger.Error("Invalid receipt array RLP", "blockHash", blockHash, "err", err)
		return nil
	}
	if !ok {
		return nil
	}
	return rs
}

func ReadReceiptsByBlockHash(db database.Tables, hash common.Hash) types.Receipts {
	receipts := ReadBlockReceiptsInCache(db, hash)
	if receipts != nil {
		return receipts
	}
	number := ReadHeaderNumber(db, hash)
	if number == nil {
		return nil
	}
	return ReadReceipts(db, hash, *number)
}

// WriteReceipts stores all the transaction receipts belonging to a block.
func WriteReceipts(db database.Tables, hash common.Hash, number uint64, receipts types.Receipts) {
	cacheOf(db).writeBlockReceiptsCache(hash, receipts)

	// When putReceipts is called from WriteReceipts, txReceipt is cached.
	putReceipts(db, db.Table(database.Receipts), hash, number, receipts, true)
}

func PutReceiptsToBatch(db database.Tables, batch database.Batch, hash common.Hash, number uint64, receipts types.Receipts) {
	// When putReceipts is called from PutReceiptsToBatch, txReceipt is not cached.
	putReceipts(db, batch, hash, number, receipts, false)
}

func putReceipts(db database.Tables, w database.KeyValueWriter, hash common.Hash, number uint64, rs types.Receipts, addToCache bool) {
	if addToCache {
		for _, receipt := range rs {
			cacheOf(db).writeTxReceiptCache(receipt.TxHash, receipt)
		}
	}
	// Store the flattened receipt slice
	data, err := encodeReceipts(rs)
	if err != nil {
		logger.Crit("Failed to encode block receipts", "err", err)
	}
	if err := w.Put(numHashKey(number, hash), data); err != nil {
		logger.Crit("Failed to store block receipts", "err", err)
	}
}

// DeleteReceipts removes all receipt data associated with a block hash.
func DeleteReceipts(db database.Tables, hash common.Hash, number uint64) {
	rs := ReadReceipts(db, hash, number)

	if err := del(db, database.Receipts, numHashKey(number, hash)); err != nil {
		logger.Crit("Failed to delete block receipts", "err", err)
	}

	// Delete blockReceiptsCache and txReceiptCache.
	cacheOf(db).deleteBlockReceiptsCache(hash)
	if rs != nil {
		for _, receipt := range rs {
			cacheOf(db).deleteTxReceiptCache(receipt.TxHash)
		}
	}
}

// Block operations.
// ReadBlock retrieves an entire block corresponding to the hash, assembling it
// back from the stored header and body. If either the header or body could not
// be retrieved nil is returned.
//
// Note, due to concurrent download of header and block body the header and thus
// canonical hash can be stored in the database but the body data not (yet).
func ReadBlock(db database.Tables, hash common.Hash, number uint64) *types.Block {
	if cachedBlock := cacheOf(db).readBlockCache(hash); cachedBlock != nil {
		return cachedBlock
	}

	header := ReadHeader(db, hash, number)
	if header == nil {
		return nil
	}

	body := readBody(db, hash, number)
	if body == nil {
		return nil
	}

	block := types.NewBlockWithHeader(header).WithBody(body.Transactions)

	// Write to cache at the end of successful write.
	cacheOf(db).writeBlockCache(hash, block)
	return block
}

func ReadBlockByHash(db database.Tables, hash common.Hash) *types.Block {
	if cachedBlock := cacheOf(db).readBlockCache(hash); cachedBlock != nil {
		return cachedBlock
	}

	number := ReadHeaderNumber(db, hash)
	if number == nil {
		return nil
	}

	header := ReadHeader(db, hash, *number)
	if header == nil {
		return nil
	}

	body := readBody(db, hash, *number)
	if body == nil {
		return nil
	}

	block := types.NewBlockWithHeader(header).WithBody(body.Transactions)

	// Write to cache at the end of successful write.
	cacheOf(db).writeBlockCache(hash, block)
	return block
}

func ReadBlockByNumber(db database.Tables, number uint64) *types.Block {
	hash := ReadCanonicalHash(db, number)
	if hash == (common.Hash{}) {
		return nil
	}
	return ReadBlock(db, hash, number)
}

func HasBlock(db database.Tables, hash common.Hash, number uint64) bool {
	if cacheOf(db).hasBlockInCache(hash) {
		return true
	}
	return hasBody(db, hash, number)
}

func WriteBlock(db database.Tables, block *types.Block) {
	cacheOf(db).writeBodyCache(block.Hash(), block.Body())
	cacheOf(db).blockCache.Add(block.Hash(), block)

	writeBody(db, block.Hash(), block.NumberU64(), block.Body())
	WriteHeader(db, block.Header())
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

// ReadBadBlock retrieves the bad block with the corresponding block hash.
func ReadBadBlock(db database.Tables, hash common.Hash) *types.Block {
	blob, err := db.Table(database.BadBlocks).Get(nil)
	if err != nil {
		return nil
	}
	var list badBlockList
	if err := rlp.DecodeBytes(blob, &list); err != nil {
		return nil
	}
	for _, bad := range list {
		if bad.Header.Hash() == hash {
			return types.NewBlockWithHeader(bad.Header).WithBody(bad.Body.Transactions)
		}
	}
	return nil
}

// ReadAllBadBlocks retrieves all the bad blocks in the database.
// All returned blocks are sorted in reverse order by number.
func ReadAllBadBlocks(db database.Tables) ([]*types.Block, error) {
	var list badBlockList
	blob, err := db.Table(database.BadBlocks).Get(nil)
	if err != nil {
		return nil, err
	}
	if err := rlp.DecodeBytes(blob, &list); err != nil {
		return nil, err
	}
	blocks := make([]*types.Block, len(list))
	for i, bad := range list {
		blocks[i] = types.NewBlockWithHeader(bad.Header).WithBody(bad.Body.Transactions)
	}
	return blocks, nil
}

// WriteBadBlock serializes the bad block into the database. If the cumulated
// bad blocks exceed the capacity, the oldest will be dropped.
func WriteBadBlock(db database.Tables, block *types.Block) {
	blob, err := db.Table(database.BadBlocks).Get(nil)
	if err != nil {
		logger.Warn("Failed to load old bad blocks", "error", err)
	}
	var list badBlockList
	if len(blob) > 0 {
		if err := rlp.DecodeBytes(blob, &list); err != nil {
			logger.Error("failed to decode old bad blocks")
			return
		}
	}

	for _, badblock := range list {
		if badblock.Header.Hash() == block.Hash() && badblock.Header.Number.Uint64() == block.NumberU64() {
			logger.Info("There is already corresponding badblock in db.", "badblock number", block.NumberU64())
			return
		}
	}

	list = append(list, &badBlock{
		Header: block.Header(),
		Body:   block.Body(),
	})
	sort.Sort(sort.Reverse(list))
	if len(list) > badBlockToKeep {
		list = list[:badBlockToKeep]
	}
	data, err := rlp.EncodeToBytes(list)
	if err != nil {
		logger.Crit("Failed to encode bad blocks", "err", err)
		return
	}
	if err := put(db, database.BadBlocks, nil, data); err != nil {
		logger.Crit("Failed to write bad blocks", "err", err)
		return
	}
}

// Find Common Ancestor operation
// FindCommonAncestor returns the last common ancestor of two block headers
func FindCommonAncestor(db database.Tables, a, b *types.Header) *types.Header {
	for bn := b.Number.Uint64(); a.Number.Uint64() > bn; {
		a = ReadHeader(db, a.ParentHash, a.Number.Uint64()-1)
		if a == nil {
			return nil
		}
	}
	for an := a.Number.Uint64(); an < b.Number.Uint64(); {
		b = ReadHeader(db, b.ParentHash, b.Number.Uint64()-1)
		if b == nil {
			return nil
		}
	}
	for a.Hash() != b.Hash() {
		a = ReadHeader(db, a.ParentHash, a.Number.Uint64()-1)
		if a == nil {
			return nil
		}
		b = ReadHeader(db, b.ParentHash, b.Number.Uint64()-1)
		if b == nil {
			return nil
		}
	}
	return a
}

// readTxLookupEntry retrieves the positional metadata associated with a transaction
// hash to allow retrieving the transaction or receipt by hash.
func readTxLookupEntry(db database.Tables, hash common.Hash) (common.Hash, uint64, uint64) {
	entry, ok, err := read(db, database.TxLookups, hash.Bytes(), decodeRLPPtr[TxLookupEntry])
	if isDecodeError(err) {
		logger.Error("Invalid transaction lookup entry RLP", "hash", hash, "err", err)
		return common.Hash{}, 0, 0
	}
	if !ok {
		return common.Hash{}, 0, 0
	}
	return entry.BlockHash, entry.BlockIndex, entry.Index
}

// WriteTxLookupEntries stores a positional metadata for every transaction from
// a block, enabling hash based transaction and receipt lookups.
func WriteTxLookupEntries(db database.Tables, block *types.Block) {
	putTxLookupEntries(db.Table(database.TxLookups), block, nil)
}

func WriteAndCacheTxLookupEntries(db database.Tables, block *types.Block) error {
	batch := db.Table(database.TxLookups).NewBatch()
	defer batch.Release()
	putTxLookupEntries(batch, block, func(tx *types.Transaction, entry *TxLookupEntry) {
		// Write to cache at the end of successful Put.
		cacheOf(db).writeTxAndLookupInfoCache(tx.Hash(), &TransactionLookup{tx, entry})
	})
	if err := batch.Write(); err != nil {
		logger.Crit("Failed to write TxLookupEntries in batch", "err", err, "blockNumber", block.Number())
		return err
	}
	return nil
}

func PutTxLookupEntriesToBatch(db database.Tables, batch database.Batch, block *types.Block) {
	putTxLookupEntries(batch, block, nil)
}

// putTxLookupEntries writes the tx lookup entries of block to w and calls
// written, if not nil, after each.
func putTxLookupEntries(w database.KeyValueWriter, block *types.Block, written func(*types.Transaction, *TxLookupEntry)) {
	for i, tx := range block.Transactions() {
		entry := &TxLookupEntry{
			BlockHash:  block.Hash(),
			BlockIndex: block.NumberU64(),
			Index:      uint64(i),
		}
		data, err := rlp.EncodeToBytes(entry)
		if err != nil {
			logger.Crit("Failed to encode transaction lookup entry", "err", err)
		}
		if err := w.Put(tx.Hash().Bytes(), data); err != nil {
			logger.Crit("Failed to store transaction lookup entry", "err", err)
		}
		if written != nil {
			written(tx, entry)
		}
	}
}

// DeleteTxLookupEntry removes all transaction data associated with a hash.
func DeleteTxLookupEntry(db database.Tables, hash common.Hash) {
	if err := del(db, database.TxLookups, hash.Bytes()); err != nil {
		logger.Crit("Failed to delete tx lookup key", "err", err)
	}
}

// ReadTxAndLookupInfo retrieves a specific transaction from the database, along with
// its added positional metadata.
func ReadTxAndLookupInfo(db database.Tables, hash common.Hash) (*types.Transaction, common.Hash, uint64, uint64) {
	blockHash, blockNumber, txIndex := readTxLookupEntry(db, hash)
	if blockHash == (common.Hash{}) {
		return nil, common.Hash{}, 0, 0
	}
	body := readBody(db, blockHash, blockNumber)
	if body == nil || len(body.Transactions) <= int(txIndex) {
		logger.Error("Transaction referenced missing", "number", blockNumber, "hash", blockHash, "index", txIndex)
		return nil, common.Hash{}, 0, 0
	}
	return body.Transactions[txIndex], blockHash, blockNumber, txIndex
}

// NewSenderTxHashToTxHashBatch returns a batch to write senderTxHash to txHash mapping information.
func NewSenderTxHashToTxHashBatch(db database.Tables) database.Batch {
	return db.Table(database.SenderTxHashes).NewBatch() // batch.Release should be called from caller
}

// PutSenderTxHashToTxHashToBatch 1) puts the given senderTxHash and txHash to the given batch and
// 2) writes the information to the cache.
func PutSenderTxHashToTxHashToBatch(db database.Tables, batch database.Batch, senderTxHash, txHash common.Hash) {
	if err := batch.Put(senderTxHash.Bytes(), txHash.Bytes()); err != nil {
		logger.Crit("Failed to write sender tx hash", "err", err)
	}

	cacheOf(db).writeSenderTxHashToTxHashCache(senderTxHash, txHash)

	if batch.ValueSize() > database.IdealBatchSize {
		if err := batch.Write(); err != nil {
			logger.Crit("Failed to write sender tx hash", "err", err)
		}
		batch.Reset()
	}
}

// ReadTxHashFromSenderTxHash retrieves a txHash corresponding to the given senderTxHash.
func ReadTxHashFromSenderTxHash(db database.Tables, senderTxHash common.Hash) common.Hash {
	if txHash := cacheOf(db).readSenderTxHashToTxHashCache(senderTxHash); !common.EmptyHash(txHash) {
		return txHash
	}

	txHash, ok, _ := read(db, database.SenderTxHashes, senderTxHash.Bytes(), decodeHash)
	if !ok {
		return common.Hash{}
	}
	cacheOf(db).writeSenderTxHashToTxHashCache(senderTxHash, txHash)
	return txHash
}

// BloomBits operations.
// ReadBloomBits retrieves the compressed bloom bit vector belonging to the given
// section and bit index from the.
func ReadBloomBits(db database.Tables, bit uint, section uint64, head common.Hash) ([]byte, error) {
	return db.Table(database.BloomBits).Get(BloomBitsKey(bit, section, head))
}

// ValidSections operation.
func ReadValidSections(db database.Tables) ([]byte, error) {
	return db.Table(database.ValidSections).Get(nil)
}

func WriteValidSections(db database.Tables, encodedSections []byte) {
	if err := put(db, database.ValidSections, nil, encodedSections); err != nil {
		logger.Crit("Failed to write section data", "err", err)
	}
}

// SectionHead operation.
func ReadSectionHead(db database.Tables, encodedSection []byte) ([]byte, error) {
	data, err := db.Table(database.SectionHeads).Get(encodedSection)
	if err != nil {
		return nil, err
	}
	return common.BytesToHash(data).Bytes(), nil
}

func WriteSectionHead(db database.Tables, encodedSection []byte, hash common.Hash) {
	if err := put(db, database.SectionHeads, encodedSection, hash.Bytes()); err != nil {
		logger.Crit("Failed to write section head", "err", err)
	}
}

func DeleteSectionHead(db database.Tables, encodedSection []byte) {
	if err := del(db, database.SectionHeads, encodedSection); err != nil {
		logger.Crit("Failed to delete section head", "err", err)
	}
}

// ReadDatabaseVersion retrieves the version number of the database.
func ReadDatabaseVersion(db database.Tables) *uint64 {
	version, ok, err := read(db, database.DatabaseVersion, nil, decodeRLP[uint64])
	if isDecodeError(err) {
		logger.Error("Failed to decode database version", "err", err)
		return nil
	}
	if !ok {
		return nil
	}
	return &version
}

// WriteDatabaseVersion stores the version number of the database
func WriteDatabaseVersion(db database.Tables, version uint64) {
	data, err := rlp.EncodeToBytes(version)
	if err != nil {
		logger.Crit("Failed to encode the database version", "err", err)
	}
	if err := put(db, database.DatabaseVersion, nil, data); err != nil {
		logger.Crit("Failed to store the database version", "err", err)
	}
}

// ReadChainConfig retrieves the consensus settings based on the given genesis hash.
func ReadChainConfig(db database.Tables, hash common.Hash) (*params.ChainConfig, error) {
	config, _, err := read(db, database.ChainConfigs, hash.Bytes(), decodeJSONPtr[params.ChainConfig])
	if isDecodeError(err) {
		return nil, err
	}
	return config, nil
}

func WriteChainConfig(db database.Tables, hash common.Hash, cfg *params.ChainConfig) {
	if cfg == nil {
		return
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		logger.Crit("Failed to JSON encode chain config", "err", err)
	}
	if err := put(db, database.ChainConfigs, hash.Bytes(), data); err != nil {
		logger.Crit("Failed to store chain config", "err", err)
	}
}

// ClearHeaderChainCache calls cacheManager.clearHeaderChainCache to flush out caches of HeaderChain.
func ClearHeaderChainCache(db database.Tables) {
	cacheOf(db).clearHeaderChainCache()
}

// ClearBlockChainCache calls cacheManager.clearBlockChainCache to flush out caches of BlockChain.
func ClearBlockChainCache(db database.Tables) {
	cacheOf(db).clearBlockChainCache()
}

func ReadTxAndLookupInfoInCache(db database.Tables, hash common.Hash) (*types.Transaction, common.Hash, uint64, uint64) {
	return cacheOf(db).readTxAndLookupInfoInCache(hash)
}

func ReadBlockReceiptsInCache(db database.Tables, blockHash common.Hash) types.Receipts {
	return cacheOf(db).readBlockReceiptsInCache(blockHash)
}

func ReadTxReceiptInCache(db database.Tables, txHash common.Hash) *types.Receipt {
	return cacheOf(db).readTxReceiptInCache(txHash)
}

// TxLookupEntry is a positional metadata to help looking up the data content of
// a transaction or receipt given only its hash.
type TxLookupEntry struct {
	BlockHash  common.Hash
	BlockIndex uint64
	Index      uint64
}

// HeadBlockQ and FastBlockQ keep the recent head block hashes, of which the
// oldest is stored as the backup head.
var (
	HeadBlockQ backupHashQueue
	FastBlockQ backupHashQueue
)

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

// chainCacheKey is the key of the chain cache attached to a database.
type chainCacheKey struct{}

// cacheOf returns the chain cache of db, shared by its users.
func cacheOf(db database.Tables) *cacheManager {
	return db.Attach(chainCacheKey{}, func() any { return newCacheManager() }).(*cacheManager)
}

// The functions below read and write a table of db by the variable part of the
// key, and give a missing or empty value as ok false.

func get(db database.Tables, id database.TableID, key []byte) ([]byte, bool, error) {
	v, err := db.Table(id).Get(key)
	if database.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return v, true, nil
}

func has(db database.Tables, id database.TableID, key []byte) (bool, error) {
	return db.Table(id).Has(key)
}

func put(db database.Tables, id database.TableID, key, value []byte) error {
	return db.Table(id).Put(key, value)
}

func del(db database.Tables, id database.TableID, key []byte) error {
	return db.Table(id).Delete(key)
}

// errDecode marks the errors of read for stored bytes that do not decode.
var errDecode = errors.New("stored value does not decode")

func isDecodeError(err error) bool { return errors.Is(err, errDecode) }

// read gets the value under key in table id and decodes it. ok is false if
// there is none. Stored bytes that do not decode give an error for which
// isDecodeError is true.
func read[V any](db database.Tables, id database.TableID, key []byte, decode func([]byte) (V, error)) (v V, ok bool, err error) {
	raw, ok, err := get(db, id, key)
	if !ok || err != nil {
		return v, false, err
	}
	if v, err = decode(raw); err != nil {
		return v, false, fmt.Errorf("table %d: %w: %w", id, errDecode, err)
	}
	return v, true, nil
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

// BloomBitsKey is the key of bloom bits in database.BloomBits: bit (uint16 big endian) + section
// (uint64 big endian) + hash.
func BloomBitsKey(bit uint, section uint64, hash common.Hash) []byte {
	key := make([]byte, 10, 10+common.HashLength)
	binary.BigEndian.PutUint16(key, uint16(bit))
	binary.BigEndian.PutUint64(key[2:], section)
	return append(key, hash.Bytes()...)
}

var errValueLength = errors.New("unexpected value length")

func decodeHash(b []byte) (common.Hash, error) { return common.BytesToHash(b), nil }

// decodeBigUint64 reads a uint64 stored as a big-endian big.Int.
func decodeBigUint64(b []byte) (uint64, error) { return new(big.Int).SetBytes(b).Uint64(), nil }

// decodeUint64BE reads a uint64 stored as 8 bytes, big endian.
func decodeUint64BE(b []byte) (uint64, error) {
	if len(b) != 8 {
		return 0, errValueLength
	}
	return binary.BigEndian.Uint64(b), nil
}

// encodeReceipts stores the receipts of a block as the RLP list of their
// storage form.
func encodeReceipts(receipts types.Receipts) ([]byte, error) {
	stored := make([]*types.ReceiptForStorage, len(receipts))
	for i, r := range receipts {
		stored[i] = (*types.ReceiptForStorage)(r)
	}
	return rlp.EncodeToBytes(stored)
}

func decodeReceipts(b []byte) (types.Receipts, error) {
	var stored []*types.ReceiptForStorage
	if err := rlp.DecodeBytes(b, &stored); err != nil {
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
	err := rlp.DecodeBytes(b, &v)
	return v, err
}

// decodeRLPPtr decodes into a new V.
func decodeRLPPtr[V any](b []byte) (*V, error) {
	v := new(V)
	if err := rlp.Decode(bytes.NewReader(b), v); err != nil {
		return nil, err
	}
	return v, nil
}

// decodeJSONPtr decodes into a new V.
func decodeJSONPtr[V any](b []byte) (*V, error) {
	v := new(V)
	if err := json.Unmarshal(b, v); err != nil {
		return nil, err
	}
	return v, nil
}
