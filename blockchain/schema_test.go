// Modifications Copyright 2024 The Kaia Authors
// Copyright 2019 The klaytn Authors
// This file is part of the klaytn library.
//
// The klaytn library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The klaytn library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the klaytn library. If not, see <http://www.gnu.org/licenses/>.
// Modified and improved for the Kaia development.

package blockchain

import (
	"crypto/ecdsa"
	"fmt"
	"math/big"
	"math/rand"
	"os"
	"strconv"
	"testing"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/log"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
)

// The tests below, moved from storage/database, run on databases of the types
// and layouts below.
var (
	schemaDBs       []database.DBManager
	schemaDBConfigs []*database.DBConfig

	schemaNum1 = uint64(20190815)
	schemaNum2 = uint64(20199999)

	schemaHash1 = common.HexToHash("1341655") // 20190805 in hexadecimal
	schemaHash2 = common.HexToHash("1343A3F") // 20199999 in hexadecimal

	schemaKey    *ecdsa.PrivateKey
	schemaAddr   common.Address
	schemaSigner types.Signer
)

func init() {
	database.GetOpenFilesLimit()

	schemaKey, _ = crypto.GenerateKey()
	schemaAddr = crypto.PubkeyToAddress(schemaKey.PublicKey)
	schemaSigner = types.LatestSignerForChainID(big.NewInt(18))

	for _, dbType := range []database.DBType{database.LevelDB, database.PebbleDB, database.BadgerDB, database.MemoryDB} {
		for _, single := range []bool{false, true} {
			for _, shards := range []uint{1, 4} {
				for _, parallel := range []bool{false, true} {
					dir, _ := os.MkdirTemp(os.TempDir(), fmt.Sprintf("test-schema-%v", len(schemaDBs)))
					c := &database.DBConfig{Dir: dir, DBType: dbType, SingleDB: single, NumStateTrieShards: shards, ParallelDBWrite: parallel}
					schemaDBConfigs = append(schemaDBConfigs, c)
					schemaDBs = append(schemaDBs, database.NewDBManager(c))
				}
			}
		}
	}
}

func schemaGenTransaction(val uint64) (*types.Transaction, error) {
	return types.SignTx(
		types.NewTransaction(0, schemaAddr,
			big.NewInt(int64(val)), 0, big.NewInt(int64(val)), nil), schemaSigner, schemaKey)
}

// TestDBManager_HeadHeaderHash tests read and write operations of head header hash.
func TestDBManager_HeadHeaderHash(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		cdb := NewChainDB(dbm)
		assert.Equal(t, common.Hash{}, cdb.readHeadHeaderHash())

		cdb.writeHeadHeaderHash(schemaHash1)
		assert.Equal(t, schemaHash1, cdb.readHeadHeaderHash())

		cdb.writeHeadHeaderHash(schemaHash2)
		assert.Equal(t, schemaHash2, cdb.readHeadHeaderHash())
	}
}

// TestDBManager_HeadBlockHash tests read and write operations of head block hash.
func TestDBManager_HeadBlockHash(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		cdb := NewChainDB(dbm)
		assert.Equal(t, common.Hash{}, cdb.ReadHeadBlockHash())

		cdb.writeHeadBlockHash(schemaHash1)
		assert.Equal(t, schemaHash1, cdb.ReadHeadBlockHash())

		cdb.writeHeadBlockHash(schemaHash2)
		assert.Equal(t, schemaHash2, cdb.ReadHeadBlockHash())
	}
}

// TestDBManager_HeadFastBlockHash tests read and write operations of head fast block hash.
func TestDBManager_HeadFastBlockHash(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		cdb := NewChainDB(dbm)
		assert.Equal(t, common.Hash{}, cdb.readHeadFastBlockHash())

		cdb.writeHeadFastBlockHash(schemaHash1)
		assert.Equal(t, schemaHash1, cdb.readHeadFastBlockHash())

		cdb.writeHeadFastBlockHash(schemaHash2)
		assert.Equal(t, schemaHash2, cdb.readHeadFastBlockHash())
	}
}

// TestDBManager_TxLookupEntry tests read, write and delete operations of TxLookupEntries.
func TestDBManager_TxLookupEntry(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	tx, err := schemaGenTransaction(schemaNum1)
	assert.NoError(t, err, "Failed to generate a transaction")

	body := &types.Body{Transactions: types.Transactions{tx}}
	for _, dbm := range schemaDBs {
		cdb := NewChainDB(dbm)
		blockHash, blockIndex, entryIndex := cdb.readTxLookupEntry(tx.Hash())
		assert.Equal(t, common.Hash{}, blockHash)
		assert.Equal(t, uint64(0), blockIndex)
		assert.Equal(t, uint64(0), entryIndex)

		header := &types.Header{Number: big.NewInt(int64(schemaNum1))}
		block := types.NewBlockWithHeader(header)
		block = block.WithBody(body.Transactions)

		cdb.writeTxLookupEntries(block)

		blockHash, blockIndex, entryIndex = cdb.readTxLookupEntry(tx.Hash())
		assert.Equal(t, block.Hash(), blockHash)
		assert.Equal(t, block.NumberU64(), blockIndex)
		assert.Equal(t, uint64(0), entryIndex)

		cdb.deleteTxLookupEntry(tx.Hash())

		blockHash, blockIndex, entryIndex = cdb.readTxLookupEntry(tx.Hash())
		assert.Equal(t, common.Hash{}, blockHash)
		assert.Equal(t, uint64(0), blockIndex)
		assert.Equal(t, uint64(0), entryIndex)

		cdb.writeAndCacheTxLookupEntries(block)
		blockHash, blockIndex, entryIndex = cdb.readTxLookupEntry(tx.Hash())
		assert.Equal(t, block.Hash(), blockHash)
		assert.Equal(t, block.NumberU64(), blockIndex)
		assert.Equal(t, uint64(0), entryIndex)

		batch := cdb.NewSenderTxHashToTxHashBatch()
		cdb.PutSenderTxHashToTxHashToBatch(batch, schemaHash1, schemaHash2)

		if err := batch.Write(); err != nil {
			t.Fatal("Failed writing SenderTxHashToTxHashToBatch", "err", err)
		}

		assert.Equal(t, schemaHash2, cdb.ReadTxHashFromSenderTxHash(schemaHash1))
	}
}

// TestDBManager_Sections tests read, write and delete operations of ValidSections and SectionHead.
func TestDBManager_Sections(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		// ValidSections
		vs, _ := readValidSections(dbm)
		assert.Nil(t, vs)

		writeValidSections(dbm, schemaHash1[:])

		vs, _ = readValidSections(dbm)
		assert.Equal(t, schemaHash1[:], vs)

		// SectionHead
		sh, _ := readSectionHead(dbm, schemaHash1[:])
		assert.Nil(t, sh)

		writeSectionHead(dbm, schemaHash1[:], schemaHash1)

		sh, _ = readSectionHead(dbm, schemaHash1[:])
		assert.Equal(t, schemaHash1[:], sh)

		deleteSectionHead(dbm, schemaHash1[:])

		sh, _ = readSectionHead(dbm, schemaHash1[:])
		assert.Nil(t, sh)
	}
}

// TestDBManager_DatabaseVersion tests read/write operations of database version.
func TestDBManager_DatabaseVersion(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		cdb := NewChainDB(dbm)
		_, ok := cdb.readDatabaseVersion()
		assert.False(t, ok)

		cdb.writeDatabaseVersion(uint64(1))
		version, ok := cdb.readDatabaseVersion()
		assert.True(t, ok)
		assert.Equal(t, uint64(1), version)

		cdb.writeDatabaseVersion(uint64(2))
		version, ok = cdb.readDatabaseVersion()
		assert.True(t, ok)
		assert.Equal(t, uint64(2), version)
	}
}

// TestDBManager_ChainConfig tests read/write operations of chain configuration.
func TestDBManager_ChainConfig(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		cdb := NewChainDB(dbm)
		cfg, err := cdb.ReadChainConfig(schemaHash1)
		assert.NoError(t, err)
		assert.Nil(t, cfg)

		cc1 := &params.ChainConfig{UnitPrice: 12345}
		cc2 := &params.ChainConfig{UnitPrice: 54321}

		cdb.WriteChainConfig(schemaHash1, cc1)
		cfg, err = cdb.ReadChainConfig(schemaHash1)
		assert.NoError(t, err)
		assert.Equal(t, cc1, cfg)
		cfg, err = cdb.ReadChainConfig(schemaHash1)
		assert.NoError(t, err)
		assert.NotEqual(t, cc2, cfg)

		cdb.WriteChainConfig(schemaHash1, cc2)
		cfg, err = cdb.ReadChainConfig(schemaHash1)
		assert.NoError(t, err)
		assert.NotEqual(t, cc1, cfg)
		cfg, err = cdb.ReadChainConfig(schemaHash1)
		assert.NoError(t, err)
		assert.Equal(t, cc2, cfg)
	}
}

// TestDBManager_CanonicalHash tests read, write and delete operations of canonical hash.
func TestDBManager_CanonicalHash(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		cdb := NewChainDB(dbm)
		// 1. Read from empty database, shouldn't be found.
		assert.Equal(t, common.Hash{}, cdb.ReadCanonicalHash(0))
		assert.Equal(t, common.Hash{}, cdb.ReadCanonicalHash(100))

		// 2. Write a row to the database.
		cdb.writeCanonicalHash(schemaHash1, schemaNum1)

		// 3. Read from the database, only written key-value pair should be found.
		assert.Equal(t, common.Hash{}, cdb.ReadCanonicalHash(0))
		assert.Equal(t, common.Hash{}, cdb.ReadCanonicalHash(100))
		assert.Equal(t, schemaHash1, cdb.ReadCanonicalHash(schemaNum1)) // should be found

		// 4. Overwrite existing key with different value, value should be changed.
		schemaHash2 := common.HexToHash("1343A3F")                      // 20199999 in hexadecimal
		cdb.writeCanonicalHash(schemaHash2, schemaNum1)                 // overwrite schemaHash1 by schemaHash2 with same key
		assert.Equal(t, schemaHash2, cdb.ReadCanonicalHash(schemaNum1)) // should be schemaHash2

		// 5. Delete non-existing value.
		cdb.deleteCanonicalHash(schemaNum2)
		assert.Equal(t, schemaHash2, cdb.ReadCanonicalHash(schemaNum1)) // should be schemaHash2, not deleted

		// 6. Delete existing value.
		cdb.deleteCanonicalHash(schemaNum1)
		assert.Equal(t, common.Hash{}, cdb.ReadCanonicalHash(schemaNum1)) // shouldn't be found
	}
}

// TestDBManager_Header tests read, write and delete operations of blockchain headers.
func TestDBManager_Header(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	header := &types.Header{Number: big.NewInt(int64(schemaNum1))}
	headerHash := header.Hash()

	encodedHeader, err := rlp.EncodeToBytes(header)
	if err != nil {
		t.Fatal("Failed to encode header!", "err", err)
	}

	for _, dbm := range schemaDBs {
		cdb := NewChainDB(dbm)
		assert.False(t, cdb.hasHeader(headerHash, schemaNum1))
		assert.Nil(t, cdb.readHeader(headerHash, schemaNum1))
		assert.Nil(t, cdb.readHeaderNumber(headerHash))

		cdb.writeHeader(header)

		assert.True(t, cdb.hasHeader(headerHash, schemaNum1))
		assert.Equal(t, header, cdb.readHeader(headerHash, schemaNum1))
		headerRLP, _ := cdb.readHeaderRLP(headerHash, schemaNum1)
		assert.Equal(t, encodedHeader, headerRLP)
		assert.Equal(t, schemaNum1, *cdb.readHeaderNumber(headerHash))

		cdb.deleteHeader(headerHash, schemaNum1)

		assert.False(t, cdb.hasHeader(headerHash, schemaNum1))
		assert.Nil(t, cdb.readHeader(headerHash, schemaNum1))
		assert.Nil(t, cdb.readHeaderNumber(headerHash))
	}
}

func cachedBody(db database.Tables, hash common.Hash) *types.Body {
	body, _ := cacheOf(db).body.get(hash)
	return body
}

// TestDBManager_Body tests read, write and delete operations of blockchain bodies.
func TestDBManager_Body(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	body := &types.Body{Transactions: types.Transactions{}}
	encodedBody, err := rlp.EncodeToBytes(body)
	if err != nil {
		t.Fatal("Failed to encode body!", "err", err)
	}

	for _, dbm := range schemaDBs {
		cdb := NewChainDB(dbm)
		assert.False(t, cdb.hasBody(schemaHash1, schemaNum1))
		assert.Nil(t, cdb.readBody(schemaHash1, schemaNum1))
		assert.Nil(t, cachedBody(dbm, schemaHash1))
		assert.Nil(t, cdb.readBodyRLP(schemaHash1, &schemaNum1))
		assert.Nil(t, cdb.readBodyRLPByHash(schemaHash1))

		cdb.writeBody(schemaHash1, schemaNum1, body)

		assert.True(t, cdb.hasBody(schemaHash1, schemaNum1))
		assert.Equal(t, body, cdb.readBody(schemaHash1, schemaNum1))
		assert.Equal(t, body, cachedBody(dbm, schemaHash1))
		assert.Equal(t, rlp.RawValue(encodedBody), cdb.readBodyRLP(schemaHash1, &schemaNum1))
		assert.Equal(t, rlp.RawValue(encodedBody), cdb.readBodyRLPByHash(schemaHash1))

		cdb.deleteBody(schemaHash1, schemaNum1)

		assert.False(t, cdb.hasBody(schemaHash1, schemaNum1))
		assert.Nil(t, cdb.readBody(schemaHash1, schemaNum1))
		assert.Nil(t, cachedBody(dbm, schemaHash1))
		assert.Nil(t, cdb.readBodyRLP(schemaHash1, &schemaNum1))
		assert.Nil(t, cdb.readBodyRLPByHash(schemaHash1))

		cdb.writeBodyRLP(schemaHash1, schemaNum1, encodedBody)

		assert.True(t, cdb.hasBody(schemaHash1, schemaNum1))
		assert.Equal(t, body, cdb.readBody(schemaHash1, schemaNum1))
		assert.Equal(t, body, cachedBody(dbm, schemaHash1))
		assert.Equal(t, rlp.RawValue(encodedBody), cdb.readBodyRLP(schemaHash1, &schemaNum1))
		assert.Equal(t, rlp.RawValue(encodedBody), cdb.readBodyRLPByHash(schemaHash1))

		bodyBatch := cdb.newBodiesBatch()
		cdb.putBodyToBatch(bodyBatch, schemaHash2, schemaNum2, body)
		if err := bodyBatch.Write(); err != nil {
			t.Fatal("Failed to write batch!", "err", err)
		}

		assert.True(t, cdb.hasBody(schemaHash2, schemaNum2))
		assert.Equal(t, body, cdb.readBody(schemaHash2, schemaNum2))
		assert.Equal(t, body, cachedBody(dbm, schemaHash2))
		assert.Equal(t, rlp.RawValue(encodedBody), cdb.readBodyRLP(schemaHash2, &schemaNum2))
		assert.Equal(t, rlp.RawValue(encodedBody), cdb.readBodyRLPByHash(schemaHash2))
	}
}

// TestDBManager_Td tests read, write and delete operations of blockchain headers' total difficulty.
func TestDBManager_Td(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		cdb := NewChainDB(dbm)
		assert.Nil(t, cdb.readTd(schemaHash1, schemaNum1))

		cdb.writeTd(schemaHash1, schemaNum1, big.NewInt(12345))
		assert.Equal(t, big.NewInt(12345), cdb.readTd(schemaHash1, schemaNum1))

		cdb.writeTd(schemaHash1, schemaNum1, big.NewInt(54321))
		assert.Equal(t, big.NewInt(54321), cdb.readTd(schemaHash1, schemaNum1))

		cdb.deleteTd(schemaHash1, schemaNum1)
		assert.Nil(t, cdb.readTd(schemaHash1, schemaNum1))
	}
}

// TestDBManager_Receipts read, write and delete operations of blockchain receipts.
func TestDBManager_Receipts(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	header := &types.Header{Number: big.NewInt(int64(schemaNum1))}
	headerHash := header.Hash()
	receipts := types.Receipts{schemaGenReceipt(111)}

	for _, dbm := range schemaDBs {
		cdb := NewChainDB(dbm)
		assert.Nil(t, cdb.readReceipts(headerHash, schemaNum1))
		assert.Nil(t, cdb.readReceiptsByBlockHash(headerHash))

		cdb.writeReceipts(headerHash, schemaNum1, receipts)
		cdb.writeHeader(header)

		assert.Equal(t, receipts, cdb.readReceipts(headerHash, schemaNum1))
		assert.Equal(t, receipts, cdb.readReceiptsByBlockHash(headerHash))

		cdb.deleteReceipts(headerHash, schemaNum1)

		assert.Nil(t, cdb.readReceipts(headerHash, schemaNum1))
		assert.Nil(t, cdb.readReceiptsByBlockHash(headerHash))
	}
}

// TestDBManager_Block read, write and delete operations of blockchain blocks.
func TestDBManager_Block(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	header := &types.Header{Number: big.NewInt(int64(schemaNum1))}
	headerHash := header.Hash()
	block := types.NewBlockWithHeader(header)

	for _, dbm := range schemaDBs {
		cdb := NewChainDB(dbm)
		assert.False(t, cdb.hasBlock(headerHash, schemaNum1))
		assert.Nil(t, cdb.readBlock(headerHash, schemaNum1))
		assert.Nil(t, cdb.ReadBlockByHash(headerHash))
		assert.Nil(t, cdb.ReadBlockByNumber(schemaNum1))

		cdb.writeBlock(block)
		cdb.writeCanonicalHash(headerHash, schemaNum1)

		assert.True(t, cdb.hasBlock(headerHash, schemaNum1))

		blockFromDB1 := cdb.readBlock(headerHash, schemaNum1)
		blockFromDB2 := cdb.ReadBlockByHash(headerHash)
		blockFromDB3 := cdb.ReadBlockByNumber(schemaNum1)

		assert.Equal(t, headerHash, blockFromDB1.Hash())
		assert.Equal(t, headerHash, blockFromDB2.Hash())
		assert.Equal(t, headerHash, blockFromDB3.Hash())

		cdb.deleteHeader(headerHash, schemaNum1)
		cdb.deleteBody(headerHash, schemaNum1)
		cdb.clearBlockChainCache()
		cdb.deleteCanonicalHash(schemaNum1)

		assert.False(t, cdb.hasBlock(headerHash, schemaNum1))
		assert.Nil(t, cdb.readBlock(headerHash, schemaNum1))
		assert.Nil(t, cdb.ReadBlockByHash(headerHash))
		assert.Nil(t, cdb.ReadBlockByNumber(schemaNum1))
	}
}

func TestDBManager_BadBlock(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	header := &types.Header{Number: big.NewInt(int64(schemaNum1))}
	headertwo := &types.Header{Number: big.NewInt(int64(schemaNum2))}
	for _, dbm := range schemaDBs {
		cdb := NewChainDB(dbm)
		// block #1 test
		block := types.NewBlockWithHeader(header)

		if entry := cdb.readBadBlock(block.Hash()); entry != nil {
			t.Fatalf("Non existance block returned, %v", entry)
		}
		cdb.writeBadBlock(block)
		if entry := cdb.readBadBlock(block.Hash()); entry == nil {
			t.Fatalf("Existing bad block didn't returned, %v", entry)
		} else if entry.Hash() != block.Hash() {
			t.Fatalf("retrived block mismatching, have %v, want %v", entry, block)
		}
		if badblocks, _ := cdb.readAllBadBlocks(); len(badblocks) != 1 {
			for _, b := range badblocks {
				t.Log(b)
			}
			t.Fatalf("bad blocks length mismatching, have %d, want %d", len(badblocks), 1)

		}

		// block #2 test
		blocktwo := types.NewBlockWithHeader(headertwo)
		cdb.writeBadBlock(blocktwo)
		if entry := cdb.readBadBlock(blocktwo.Hash()); entry == nil {
			t.Fatalf("Existing bad block didn't returned, %v", entry)
		} else if entry.Hash() != blocktwo.Hash() {
			t.Fatalf("retrived block mismatching, have %v, want %v", entry, block)
		}

		// block #1 insert again
		cdb.writeBadBlock(block)
		badBlocks, _ := cdb.readAllBadBlocks()
		if len(badBlocks) != 2 {
			t.Fatalf("bad block db len mismatching, have %d, want %d", len(badBlocks), 2)
		}

		// Write a bunch of bad blocks, all the blocks are should sorted
		// in reverse order. The extra blocks should be truncated.
		for _, n := range rand.Perm(110) {
			block := types.NewBlockWithHeader(&types.Header{
				Number: big.NewInt(int64(n)),
			})
			cdb.writeBadBlock(block)
		}
		badBlocks, _ = cdb.readAllBadBlocks()
		if len(badBlocks) != badBlockToKeep {
			t.Fatalf("The number of persised bad blocks in incorrect %d", len(badBlocks))
		}
		for i := 0; i < len(badBlocks)-1; i++ {
			if badBlocks[i].NumberU64() < badBlocks[i+1].NumberU64() {
				t.Fatalf("The bad blocks are not sorted #[%d](%d) < #[%d](%d)", i, i+1, badBlocks[i].NumberU64(), badBlocks[i+1].NumberU64())
			}
		}

		// DeleteBadBlocks deletes all the bad blocks from the database. Not used anywhere except this testcode.
		cdb.deleteBadBlocks()
		if badblocks, _ := cdb.readAllBadBlocks(); len(badblocks) != 0 {
			t.Fatalf("Failed to delete bad blocks")
		}

	}
}

func schemaGenReceipt(gasUsed int) *types.Receipt {
	log := &types.Log{Topics: []common.Hash{}, Data: []uint8{}, BlockNumber: uint64(gasUsed)}
	log.Topics = append(log.Topics, common.HexToHash(strconv.Itoa(gasUsed)))
	return &types.Receipt{
		TxHash:  common.HexToHash(strconv.Itoa(gasUsed)),
		GasUsed: uint64(gasUsed),
		Status:  types.ReceiptStatusSuccessful,
		Logs:    []*types.Log{log},
	}
}
