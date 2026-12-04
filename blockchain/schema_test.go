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

// The chain data tests, moved from storage/database, run on databases of the
// types and layouts below.
var (
	schemaDBs []database.DBManager

	schemaNum1 = uint64(20190815)
	schemaNum2 = uint64(20199999)
	schemaNum3 = uint64(12345678)
	schemaNum4 = uint64(87654321)

	schemaHash1 = common.HexToHash("1341655") // 20190805 in hexadecimal
	schemaHash2 = common.HexToHash("1343A3F") // 20199999 in hexadecimal
	schemaHash3 = common.HexToHash("BC614E")  // 12345678 in hexadecimal
	schemaHash4 = common.HexToHash("5397FB1") // 87654321 in hexadecimal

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
					dir, _ := os.MkdirTemp(os.TempDir(), fmt.Sprintf("test-chain-schema-%v", len(schemaDBs)))
					schemaDBs = append(schemaDBs, database.NewDBManager(&database.DBConfig{
						Dir: dir, DBType: dbType, SingleDB: single, NumStateTrieShards: shards, ParallelDBWrite: parallel,
					}))
				}
			}
		}
	}
}

// TestDBManager_CanonicalHash tests read, write and delete operations of canonical hash.
func TestDBManager_CanonicalHash(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		// 1. Read from empty database, shouldn't be found.
		assert.Equal(t, common.Hash{}, ReadCanonicalHash(dbm, 0))
		assert.Equal(t, common.Hash{}, ReadCanonicalHash(dbm, 100))

		// 2. Write a row to the database.
		WriteCanonicalHash(dbm, schemaHash1, schemaNum1)

		// 3. Read from the database, only written schemaKey-value pair should be found.
		assert.Equal(t, common.Hash{}, ReadCanonicalHash(dbm, 0))
		assert.Equal(t, common.Hash{}, ReadCanonicalHash(dbm, 100))
		assert.Equal(t, schemaHash1, ReadCanonicalHash(dbm, schemaNum1)) // should be found

		// 4. Overwrite existing schemaKey with different value, value should be changed.
		schemaHash2 := common.HexToHash("1343A3F")                       // 20199999 in hexadecimal
		WriteCanonicalHash(dbm, schemaHash2, schemaNum1)                 // overwrite schemaHash1 by schemaHash2 with same schemaKey
		assert.Equal(t, schemaHash2, ReadCanonicalHash(dbm, schemaNum1)) // should be schemaHash2

		// 5. Delete non-existing value.
		DeleteCanonicalHash(dbm, schemaNum2)
		assert.Equal(t, schemaHash2, ReadCanonicalHash(dbm, schemaNum1)) // should be schemaHash2, not deleted

		// 6. Delete existing value.
		DeleteCanonicalHash(dbm, schemaNum1)
		assert.Equal(t, common.Hash{}, ReadCanonicalHash(dbm, schemaNum1)) // shouldn't be found
	}
}

// TestDBManager_HeadHeaderHash tests read and write operations of head header hash.
func TestDBManager_HeadHeaderHash(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		assert.Equal(t, common.Hash{}, ReadHeadHeaderHash(dbm))

		WriteHeadHeaderHash(dbm, schemaHash1)
		assert.Equal(t, schemaHash1, ReadHeadHeaderHash(dbm))

		WriteHeadHeaderHash(dbm, schemaHash2)
		assert.Equal(t, schemaHash2, ReadHeadHeaderHash(dbm))
	}
}

// TestDBManager_HeadBlockHash tests read and write operations of head block hash.
func TestDBManager_HeadBlockHash(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		assert.Equal(t, common.Hash{}, ReadHeadBlockHash(dbm))

		WriteHeadBlockHash(dbm, schemaHash1)
		assert.Equal(t, schemaHash1, ReadHeadBlockHash(dbm))

		WriteHeadBlockHash(dbm, schemaHash2)
		assert.Equal(t, schemaHash2, ReadHeadBlockHash(dbm))
	}
}

// TestDBManager_HeadFastBlockHash tests read and write operations of head fast block hash.
func TestDBManager_HeadFastBlockHash(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		assert.Equal(t, common.Hash{}, ReadHeadFastBlockHash(dbm))

		WriteHeadFastBlockHash(dbm, schemaHash1)
		assert.Equal(t, schemaHash1, ReadHeadFastBlockHash(dbm))

		WriteHeadFastBlockHash(dbm, schemaHash2)
		assert.Equal(t, schemaHash2, ReadHeadFastBlockHash(dbm))
	}
}

// TestDBManager_FastTrieProgress tests read and write operations of fast trie progress.
func TestDBManager_FastTrieProgress(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		assert.Equal(t, uint64(0), ReadFastTrieProgress(dbm))

		WriteFastTrieProgress(dbm, schemaNum1)
		assert.Equal(t, schemaNum1, ReadFastTrieProgress(dbm))

		WriteFastTrieProgress(dbm, schemaNum2)
		assert.Equal(t, schemaNum2, ReadFastTrieProgress(dbm))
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
		assert.False(t, HasHeader(dbm, headerHash, schemaNum1))
		assert.Nil(t, ReadHeader(dbm, headerHash, schemaNum1))
		assert.Nil(t, ReadHeaderNumber(dbm, headerHash))

		WriteHeader(dbm, header)

		assert.True(t, HasHeader(dbm, headerHash, schemaNum1))
		assert.Equal(t, header, ReadHeader(dbm, headerHash, schemaNum1))
		assert.Equal(t, rlp.RawValue(encodedHeader), readHeaderRLP(dbm, headerHash, schemaNum1))
		assert.Equal(t, schemaNum1, *ReadHeaderNumber(dbm, headerHash))

		DeleteHeader(dbm, headerHash, schemaNum1)

		assert.False(t, HasHeader(dbm, headerHash, schemaNum1))
		assert.Nil(t, ReadHeader(dbm, headerHash, schemaNum1))
		assert.Nil(t, ReadHeaderNumber(dbm, headerHash))
	}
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
		assert.False(t, hasBody(dbm, schemaHash1, schemaNum1))
		assert.Nil(t, readBody(dbm, schemaHash1, schemaNum1))
		assert.Nil(t, readBodyInCache(dbm, schemaHash1))
		assert.Nil(t, readBodyRLP(dbm, schemaHash1, schemaNum1))
		assert.Nil(t, ReadBodyRLPByHash(dbm, schemaHash1))

		writeBody(dbm, schemaHash1, schemaNum1, body)

		assert.True(t, hasBody(dbm, schemaHash1, schemaNum1))
		assert.Equal(t, body, readBody(dbm, schemaHash1, schemaNum1))
		assert.Equal(t, body, readBodyInCache(dbm, schemaHash1))
		assert.Equal(t, rlp.RawValue(encodedBody), readBodyRLP(dbm, schemaHash1, schemaNum1))
		assert.Equal(t, rlp.RawValue(encodedBody), ReadBodyRLPByHash(dbm, schemaHash1))

		DeleteBody(dbm, schemaHash1, schemaNum1)

		assert.False(t, hasBody(dbm, schemaHash1, schemaNum1))
		assert.Nil(t, readBody(dbm, schemaHash1, schemaNum1))
		assert.Nil(t, readBodyInCache(dbm, schemaHash1))
		assert.Nil(t, readBodyRLP(dbm, schemaHash1, schemaNum1))
		assert.Nil(t, ReadBodyRLPByHash(dbm, schemaHash1))

		writeBodyRLP(dbm, schemaHash1, schemaNum1, encodedBody)

		assert.True(t, hasBody(dbm, schemaHash1, schemaNum1))
		assert.Equal(t, body, readBody(dbm, schemaHash1, schemaNum1))
		assert.Equal(t, body, readBodyInCache(dbm, schemaHash1))
		assert.Equal(t, rlp.RawValue(encodedBody), readBodyRLP(dbm, schemaHash1, schemaNum1))
		assert.Equal(t, rlp.RawValue(encodedBody), ReadBodyRLPByHash(dbm, schemaHash1))

		bodyBatch := dbm.Table(database.Bodies).NewBatch()
		PutBodyToBatch(dbm, bodyBatch, schemaHash2, schemaNum2, body)
		if err := bodyBatch.Write(); err != nil {
			t.Fatal("Failed to write batch!", "err", err)
		}

		assert.True(t, hasBody(dbm, schemaHash2, schemaNum2))
		assert.Equal(t, body, readBody(dbm, schemaHash2, schemaNum2))
		assert.Equal(t, body, readBodyInCache(dbm, schemaHash2))
		assert.Equal(t, rlp.RawValue(encodedBody), readBodyRLP(dbm, schemaHash2, schemaNum2))
		assert.Equal(t, rlp.RawValue(encodedBody), ReadBodyRLPByHash(dbm, schemaHash2))
	}
}

// TestDBManager_Td tests read, write and delete operations of blockchain headers' total difficulty.
func TestDBManager_Td(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		assert.Nil(t, ReadTd(dbm, schemaHash1, schemaNum1))

		WriteTd(dbm, schemaHash1, schemaNum1, big.NewInt(12345))
		assert.Equal(t, big.NewInt(12345), ReadTd(dbm, schemaHash1, schemaNum1))

		WriteTd(dbm, schemaHash1, schemaNum1, big.NewInt(54321))
		assert.Equal(t, big.NewInt(54321), ReadTd(dbm, schemaHash1, schemaNum1))

		DeleteTd(dbm, schemaHash1, schemaNum1)
		assert.Nil(t, ReadTd(dbm, schemaHash1, schemaNum1))
	}
}

// TestDBManager_Receipts read, write and delete operations of blockchain receipts.
func TestDBManager_Receipts(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	header := &types.Header{Number: big.NewInt(int64(schemaNum1))}
	headerHash := header.Hash()
	receipts := types.Receipts{genSchemaReceipt(111)}

	for _, dbm := range schemaDBs {
		assert.Nil(t, ReadReceipts(dbm, headerHash, schemaNum1))
		assert.Nil(t, ReadReceiptsByBlockHash(dbm, headerHash))

		WriteReceipts(dbm, headerHash, schemaNum1, receipts)
		WriteHeader(dbm, header)

		assert.Equal(t, receipts, ReadReceipts(dbm, headerHash, schemaNum1))
		assert.Equal(t, receipts, ReadReceiptsByBlockHash(dbm, headerHash))

		DeleteReceipts(dbm, headerHash, schemaNum1)

		assert.Nil(t, ReadReceipts(dbm, headerHash, schemaNum1))
		assert.Nil(t, ReadReceiptsByBlockHash(dbm, headerHash))
	}
}

// TestDBManager_Block read, write and delete operations of blockchain blocks.
func TestDBManager_Block(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	header := &types.Header{Number: big.NewInt(int64(schemaNum1))}
	headerHash := header.Hash()
	block := types.NewBlockWithHeader(header)

	for _, dbm := range schemaDBs {
		assert.False(t, HasBlock(dbm, headerHash, schemaNum1))
		assert.Nil(t, ReadBlock(dbm, headerHash, schemaNum1))
		assert.Nil(t, ReadBlockByHash(dbm, headerHash))
		assert.Nil(t, ReadBlockByNumber(dbm, schemaNum1))

		WriteBlock(dbm, block)
		WriteCanonicalHash(dbm, headerHash, schemaNum1)

		assert.True(t, HasBlock(dbm, headerHash, schemaNum1))

		blockFromDB1 := ReadBlock(dbm, headerHash, schemaNum1)
		blockFromDB2 := ReadBlockByHash(dbm, headerHash)
		blockFromDB3 := ReadBlockByNumber(dbm, schemaNum1)

		assert.Equal(t, headerHash, blockFromDB1.Hash())
		assert.Equal(t, headerHash, blockFromDB2.Hash())
		assert.Equal(t, headerHash, blockFromDB3.Hash())

		DeleteHeader(dbm, headerHash, schemaNum1)
		DeleteBody(dbm, headerHash, schemaNum1)
		ClearBlockChainCache(dbm)
		DeleteCanonicalHash(dbm, schemaNum1)

		assert.False(t, HasBlock(dbm, headerHash, schemaNum1))
		assert.Nil(t, ReadBlock(dbm, headerHash, schemaNum1))
		assert.Nil(t, ReadBlockByHash(dbm, headerHash))
		assert.Nil(t, ReadBlockByNumber(dbm, schemaNum1))
	}
}

func TestDBManager_BadBlock(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	header := &types.Header{Number: big.NewInt(int64(schemaNum1))}
	headertwo := &types.Header{Number: big.NewInt(int64(schemaNum2))}
	for _, dbm := range schemaDBs {
		// block #1 test
		block := types.NewBlockWithHeader(header)

		if entry := ReadBadBlock(dbm, block.Hash()); entry != nil {
			t.Fatalf("Non existance block returned, %v", entry)
		}
		WriteBadBlock(dbm, block)
		if entry := ReadBadBlock(dbm, block.Hash()); entry == nil {
			t.Fatalf("Existing bad block didn't returned, %v", entry)
		} else if entry.Hash() != block.Hash() {
			t.Fatalf("retrived block mismatching, have %v, want %v", entry, block)
		}
		if badblocks, _ := ReadAllBadBlocks(dbm); len(badblocks) != 1 {
			for _, b := range badblocks {
				t.Log(b)
			}
			t.Fatalf("bad blocks length mismatching, have %d, want %d", len(badblocks), 1)

		}

		// block #2 test
		blocktwo := types.NewBlockWithHeader(headertwo)
		WriteBadBlock(dbm, blocktwo)
		if entry := ReadBadBlock(dbm, blocktwo.Hash()); entry == nil {
			t.Fatalf("Existing bad block didn't returned, %v", entry)
		} else if entry.Hash() != blocktwo.Hash() {
			t.Fatalf("retrived block mismatching, have %v, want %v", entry, block)
		}

		// block #1 insert again
		WriteBadBlock(dbm, block)
		badBlocks, _ := ReadAllBadBlocks(dbm)
		if len(badBlocks) != 2 {
			t.Fatalf("bad block db len mismatching, have %d, want %d", len(badBlocks), 2)
		}

		// Write a bunch of bad blocks, all the blocks are should sorted
		// in reverse order. The extra blocks should be truncated.
		for _, n := range rand.Perm(110) {
			block := types.NewBlockWithHeader(&types.Header{
				Number: big.NewInt(int64(n)),
			})
			WriteBadBlock(dbm, block)
		}
		badBlocks, _ = ReadAllBadBlocks(dbm)
		if len(badBlocks) != badBlockToKeep {
			t.Fatalf("The number of persised bad blocks in incorrect %d", len(badBlocks))
		}
		for i := 0; i < len(badBlocks)-1; i++ {
			if badBlocks[i].NumberU64() < badBlocks[i+1].NumberU64() {
				t.Fatalf("The bad blocks are not sorted #[%d](%d) < #[%d](%d)", i, i+1, badBlocks[i].NumberU64(), badBlocks[i+1].NumberU64())
			}
		}

		dbm.Table(database.BadBlocks).Delete(nil)
		if badblocks, _ := ReadAllBadBlocks(dbm); len(badblocks) != 0 {
			t.Fatalf("Failed to delete bad blocks")
		}

	}
}

// TestDBManager_TxLookupEntry tests read, write and delete operations of TxLookupEntries.
func TestDBManager_TxLookupEntry(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	tx, err := genSchemaTransaction(schemaNum1)
	assert.NoError(t, err, "Failed to generate a transaction")

	body := &types.Body{Transactions: types.Transactions{tx}}
	for _, dbm := range schemaDBs {
		blockHash, blockIndex, entryIndex := readTxLookupEntry(dbm, tx.Hash())
		assert.Equal(t, common.Hash{}, blockHash)
		assert.Equal(t, uint64(0), blockIndex)
		assert.Equal(t, uint64(0), entryIndex)

		header := &types.Header{Number: big.NewInt(int64(schemaNum1))}
		block := types.NewBlockWithHeader(header)
		block = block.WithBody(body.Transactions)

		WriteTxLookupEntries(dbm, block)

		blockHash, blockIndex, entryIndex = readTxLookupEntry(dbm, tx.Hash())
		assert.Equal(t, block.Hash(), blockHash)
		assert.Equal(t, block.NumberU64(), blockIndex)
		assert.Equal(t, uint64(0), entryIndex)

		DeleteTxLookupEntry(dbm, tx.Hash())

		blockHash, blockIndex, entryIndex = readTxLookupEntry(dbm, tx.Hash())
		assert.Equal(t, common.Hash{}, blockHash)
		assert.Equal(t, uint64(0), blockIndex)
		assert.Equal(t, uint64(0), entryIndex)

		WriteAndCacheTxLookupEntries(dbm, block)
		blockHash, blockIndex, entryIndex = readTxLookupEntry(dbm, tx.Hash())
		assert.Equal(t, block.Hash(), blockHash)
		assert.Equal(t, block.NumberU64(), blockIndex)
		assert.Equal(t, uint64(0), entryIndex)

		batch := NewSenderTxHashToTxHashBatch(dbm)
		PutSenderTxHashToTxHashToBatch(dbm, batch, schemaHash1, schemaHash2)

		if err := batch.Write(); err != nil {
			t.Fatal("Failed writing SenderTxHashToTxHashToBatch", "err", err)
		}

		assert.Equal(t, schemaHash2, ReadTxHashFromSenderTxHash(dbm, schemaHash1))
	}
}

// TestDBManager_BloomBits tests read, write and delete operations of bloom bits
func TestDBManager_BloomBits(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		schemaHash1 := common.HexToHash("123456")
		schemaHash2 := common.HexToHash("654321")

		sh, _ := ReadBloomBits(dbm, 3, 5, schemaHash1)
		assert.Nil(t, sh)

		dbm.Table(database.BloomBits).Put(BloomBitsKey(3, 5, schemaHash1), schemaHash1[:])

		sh, err := ReadBloomBits(dbm, 3, 5, schemaHash1)
		if err != nil {
			t.Fatal("Failed to read bloom bits", "err", err)
		}
		assert.Equal(t, schemaHash1[:], sh)

		dbm.Table(database.BloomBits).Put(BloomBitsKey(3, 5, schemaHash1), schemaHash2[:])

		sh, err = ReadBloomBits(dbm, 3, 5, schemaHash1)
		if err != nil {
			t.Fatal("Failed to read bloom bits", "err", err)
		}
		assert.Equal(t, schemaHash2[:], sh)
	}
}

// TestDBManager_Sections tests read, write and delete operations of ValidSections and SectionHead.
func TestDBManager_Sections(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		// ValidSections
		vs, _ := ReadValidSections(dbm)
		assert.Nil(t, vs)

		WriteValidSections(dbm, schemaHash1[:])

		vs, _ = ReadValidSections(dbm)
		assert.Equal(t, schemaHash1[:], vs)

		// SectionHead
		sh, _ := ReadSectionHead(dbm, schemaHash1[:])
		assert.Nil(t, sh)

		WriteSectionHead(dbm, schemaHash1[:], schemaHash1)

		sh, _ = ReadSectionHead(dbm, schemaHash1[:])
		assert.Equal(t, schemaHash1[:], sh)

		DeleteSectionHead(dbm, schemaHash1[:])

		sh, _ = ReadSectionHead(dbm, schemaHash1[:])
		assert.Nil(t, sh)
	}
}

// TestDBManager_DatabaseVersion tests read/write operations of database version.
func TestDBManager_DatabaseVersion(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		assert.Nil(t, ReadDatabaseVersion(dbm))

		WriteDatabaseVersion(dbm, uint64(1))
		assert.NotNil(t, ReadDatabaseVersion(dbm))
		assert.Equal(t, uint64(1), *ReadDatabaseVersion(dbm))

		WriteDatabaseVersion(dbm, uint64(2))
		assert.NotNil(t, ReadDatabaseVersion(dbm))
		assert.Equal(t, uint64(2), *ReadDatabaseVersion(dbm))
	}
}

// TestDBManager_ChainConfig tests read/write operations of chain configuration.
func TestDBManager_ChainConfig(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		cfg, err := ReadChainConfig(dbm, schemaHash1)
		assert.NoError(t, err)
		assert.Nil(t, cfg)

		cc1 := &params.ChainConfig{UnitPrice: 12345}
		cc2 := &params.ChainConfig{UnitPrice: 54321}

		WriteChainConfig(dbm, schemaHash1, cc1)
		cfg, err = ReadChainConfig(dbm, schemaHash1)
		assert.NoError(t, err)
		assert.Equal(t, cc1, cfg)
		cfg, err = ReadChainConfig(dbm, schemaHash1)
		assert.NoError(t, err)
		assert.NotEqual(t, cc2, cfg)

		WriteChainConfig(dbm, schemaHash1, cc2)
		cfg, err = ReadChainConfig(dbm, schemaHash1)
		assert.NoError(t, err)
		assert.NotEqual(t, cc1, cfg)
		cfg, err = ReadChainConfig(dbm, schemaHash1)
		assert.NoError(t, err)
		assert.Equal(t, cc2, cfg)
	}
}

func genSchemaReceipt(gasUsed int) *types.Receipt {
	log := &types.Log{Topics: []common.Hash{}, Data: []uint8{}, BlockNumber: uint64(gasUsed)}
	log.Topics = append(log.Topics, common.HexToHash(strconv.Itoa(gasUsed)))
	return &types.Receipt{
		TxHash:  common.HexToHash(strconv.Itoa(gasUsed)),
		GasUsed: uint64(gasUsed),
		Status:  types.ReceiptStatusSuccessful,
		Logs:    []*types.Log{log},
	}
}

func genSchemaTransaction(val uint64) (*types.Transaction, error) {
	return types.SignTx(
		types.NewTransaction(0, schemaAddr,
			big.NewInt(int64(val)), 0, big.NewInt(int64(val)), nil), schemaSigner, schemaKey)
}
