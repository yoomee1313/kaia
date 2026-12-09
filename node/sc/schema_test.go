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

package sc

import (
	"fmt"
	"math/big"
	"os"
	"testing"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/log"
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
)

func init() {
	database.GetOpenFilesLimit()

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

const testDirPat = "kaia-test-child-chain-data-"

func TestChildChainData_ReadAndWrite_ChildChainTxHash(t *testing.T) {
	dir, err := os.MkdirTemp("", testDirPat)
	if err != nil {
		t.Fatalf("cannot create temporary directory: %v", err)
	}
	defer os.RemoveAll(dir)

	dbc := &database.DBConfig{Dir: dir, DBType: database.LevelDB, LevelDBCacheSize: 32, PebbleDBCacheSize: 32, OpenFilesLimit: 32}
	dbm := database.NewDBManager(dbc)
	defer dbm.Close()

	ccBlockHash := common.HexToHash("0x0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e")
	ccTxHash := common.HexToHash("0x0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f")

	// Before writing the data into DB, nil should be returned.
	ccTxHashFromDB := convertChildChainBlockHashToParentChainTxHash(dbm, ccBlockHash)
	assert.Equal(t, common.Hash{}, ccTxHashFromDB)

	// After writing the data into DB, data should be returned.
	writeChildChainTxHash(dbm, ccBlockHash, ccTxHash)
	ccTxHashFromDB = convertChildChainBlockHashToParentChainTxHash(dbm, ccBlockHash)
	assert.NotNil(t, ccTxHashFromDB)
	assert.Equal(t, ccTxHash, ccTxHashFromDB)

	ccBlockHashFake := common.HexToHash("0x0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a")
	// Invalid information should not return the data.
	ccTxHashFromDB = convertChildChainBlockHashToParentChainTxHash(dbm, ccBlockHashFake)
	assert.Equal(t, common.Hash{}, ccTxHashFromDB)
}

func TestLastIndexedBlockData_ReadAndWrite_AnchoredBlockNumber(t *testing.T) {
	dir, err := os.MkdirTemp("", testDirPat)
	if err != nil {
		t.Fatalf("cannot create temporary directory: %v", err)
	}
	defer os.RemoveAll(dir)

	dbc := &database.DBConfig{Dir: dir, DBType: database.LevelDB, LevelDBCacheSize: 32, PebbleDBCacheSize: 32, OpenFilesLimit: 32}
	dbm := database.NewDBManager(dbc)
	defer dbm.Close()

	blockNum := uint64(123)

	blockNumFromDB := getLastIndexedBlockNumber(dbm)
	assert.Equal(t, uint64(0), blockNumFromDB)

	writeLastIndexedBlockNumber(dbm, blockNum)
	blockNumFromDB = getLastIndexedBlockNumber(dbm)
	assert.Equal(t, blockNum, blockNumFromDB)

	newBlockNum := uint64(321)
	writeLastIndexedBlockNumber(dbm, newBlockNum)
	blockNumFromDB = getLastIndexedBlockNumber(dbm)
	assert.Equal(t, newBlockNum, blockNumFromDB)
}

func TestChildChainData_ReadAndWrite_ReceiptFromParentChain(t *testing.T) {
	dir, err := os.MkdirTemp("", testDirPat)
	if err != nil {
		t.Fatalf("cannot create temporary directory: %v", err)
	}
	defer os.RemoveAll(dir)

	dbc := &database.DBConfig{Dir: dir, DBType: database.LevelDB, LevelDBCacheSize: 32, PebbleDBCacheSize: 32, OpenFilesLimit: 32}
	dbm := database.NewDBManager(dbc)
	defer dbm.Close()

	blockHash := common.HexToHash("0x0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e")
	rct := &types.Receipt{}
	rct.TxHash = common.BigToHash(big.NewInt(12345))
	rct.GasUsed = uint64(12345)
	rct.Status = types.ReceiptStatusSuccessful

	rctFromDB := readReceiptFromParentChain(dbm, blockHash)
	assert.Nil(t, rctFromDB)

	writeReceiptFromParentChain(dbm, blockHash, rct)
	rctFromDB = readReceiptFromParentChain(dbm, blockHash)

	assert.Equal(t, rct.Status, rctFromDB.Status)
	assert.Equal(t, rct.GasUsed, rctFromDB.GasUsed)
	assert.Equal(t, rct.TxHash, rctFromDB.TxHash)

	newBlockHash := common.HexToHash("0x0f0f0e0e0e0e0e0e0e0e0e0e0e0e0f0f")
	rctFromDB = readReceiptFromParentChain(dbm, newBlockHash)
	assert.Nil(t, rctFromDB)
}

func TestChildChainData_ReadAndWrite_ValueTransferTxHash(t *testing.T) {
	dir, err := os.MkdirTemp("", testDirPat)
	if err != nil {
		t.Fatalf("cannot create temporary directory: %v", err)
	}
	defer os.RemoveAll(dir)

	dbc := &database.DBConfig{Dir: dir, DBType: database.LevelDB, LevelDBCacheSize: 32, PebbleDBCacheSize: 32, OpenFilesLimit: 32}
	dbm := database.NewDBManager(dbc)
	defer dbm.Close()

	rTxHash := common.HexToHash("0x0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e")
	hTxHash := common.HexToHash("0x0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f")

	// Before writing the data into DB, nil should be returned.
	hTxHashFromDB := readHandleTxHashFromRequestTxHash(dbm, rTxHash)
	assert.Equal(t, common.Hash{}, hTxHashFromDB)

	// After writing the data into DB, data should be returned.
	writeHandleTxHashFromRequestTxHash(dbm, rTxHash, hTxHash)
	hTxHashFromDB = readHandleTxHashFromRequestTxHash(dbm, rTxHash)
	assert.NotNil(t, hTxHashFromDB)
	assert.Equal(t, hTxHash, hTxHashFromDB)

	ccBlockHashFake := common.HexToHash("0x0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a")
	// Invalid information should not return the data.
	hTxHashFromDB = readHandleTxHashFromRequestTxHash(dbm, ccBlockHashFake)
	assert.Equal(t, common.Hash{}, hTxHashFromDB)
}

// TestDBManager_ParentChain tests service chain related database operations, used in the parent chain.
func TestDBManager_ParentChain(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		// 1. Read/Write SerivceChainTxHash
		assert.Equal(t, common.Hash{}, convertChildChainBlockHashToParentChainTxHash(dbm, schemaHash1))

		writeChildChainTxHash(dbm, schemaHash1, schemaHash1)
		assert.Equal(t, schemaHash1, convertChildChainBlockHashToParentChainTxHash(dbm, schemaHash1))

		writeChildChainTxHash(dbm, schemaHash1, schemaHash2)
		assert.Equal(t, schemaHash2, convertChildChainBlockHashToParentChainTxHash(dbm, schemaHash1))

		// 2. Read/Write LastIndexedBlockNumber
		assert.Equal(t, uint64(0), getLastIndexedBlockNumber(dbm))

		writeLastIndexedBlockNumber(dbm, schemaNum1)
		assert.Equal(t, schemaNum1, getLastIndexedBlockNumber(dbm))

		writeLastIndexedBlockNumber(dbm, schemaNum2)
		assert.Equal(t, schemaNum2, getLastIndexedBlockNumber(dbm))
	}
}

// TestDBManager_ChildChain tests service chain related database operations, used in the child chain.
func TestDBManager_ChildChain(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		// 1. Read/Write AnchoredBlockNumber
		assert.Equal(t, uint64(0), readAnchoredBlockNumber(dbm))

		writeAnchoredBlockNumber(dbm, schemaNum1)
		assert.Equal(t, schemaNum1, readAnchoredBlockNumber(dbm))

		writeAnchoredBlockNumber(dbm, schemaNum2)
		assert.Equal(t, schemaNum2, readAnchoredBlockNumber(dbm))

		// 2. Read/Write ReceiptFromParentChain
		// TODO-Kaia-Database Implement this!

		// 3. Read/Write HandleTxHashFromRequestTxHash
		assert.Equal(t, common.Hash{}, readHandleTxHashFromRequestTxHash(dbm, schemaHash1))

		writeHandleTxHashFromRequestTxHash(dbm, schemaHash1, schemaHash1)
		assert.Equal(t, schemaHash1, readHandleTxHashFromRequestTxHash(dbm, schemaHash1))

		writeHandleTxHashFromRequestTxHash(dbm, schemaHash1, schemaHash2)
		assert.Equal(t, schemaHash2, readHandleTxHashFromRequestTxHash(dbm, schemaHash1))
	}
}

func TestChildChainData_ReadAndWrite_AnchoredBlockNumber(t *testing.T) {
	dir, err := os.MkdirTemp("", testDirPat)
	if err != nil {
		t.Fatalf("cannot create temporary directory: %v", err)
	}
	defer os.RemoveAll(dir)

	dbc := &database.DBConfig{Dir: dir, DBType: database.LevelDB, LevelDBCacheSize: 32, PebbleDBCacheSize: 32, OpenFilesLimit: 32}
	dbm := database.NewDBManager(dbc)
	defer dbm.Close()

	blockNum := uint64(123)

	blockNumFromDB := readAnchoredBlockNumber(dbm)
	assert.Equal(t, uint64(0), blockNumFromDB)

	writeAnchoredBlockNumber(dbm, blockNum)
	blockNumFromDB = readAnchoredBlockNumber(dbm)
	assert.Equal(t, blockNum, blockNumFromDB)

	newBlockNum := uint64(321)
	writeAnchoredBlockNumber(dbm, newBlockNum)
	blockNumFromDB = readAnchoredBlockNumber(dbm)
	assert.Equal(t, newBlockNum, blockNumFromDB)
}

func TestChildChainData_ReadAndWrite_OperatorFeePayer(t *testing.T) {
	dir, err := os.MkdirTemp("", testDirPat)
	if err != nil {
		t.Fatalf("cannot create temporary directory: %v", err)
	}
	defer os.RemoveAll(dir)

	firstAddr := common.HexToAddress("0x1")
	secondAddr := common.HexToAddress("0x2")

	dbc := &database.DBConfig{Dir: dir, DBType: database.LevelDB, LevelDBCacheSize: 32, PebbleDBCacheSize: 32, OpenFilesLimit: 32}
	dbm := database.NewDBManager(dbc)
	defer dbm.Close()

	// check initial value
	{
		feePayer := readParentOperatorFeePayer(dbm)
		assert.Equal(t, common.Address{}, feePayer)
	}
	{
		feePayer := readChildOperatorFeePayer(dbm)
		assert.Equal(t, common.Address{}, feePayer)
	}

	// check write/read
	{
		writeParentOperatorFeePayer(dbm, firstAddr)
		feePayer := readParentOperatorFeePayer(dbm)
		assert.Equal(t, firstAddr, feePayer)
	}
	{
		writeChildOperatorFeePayer(dbm, secondAddr)
		feePayer := readChildOperatorFeePayer(dbm)
		assert.Equal(t, secondAddr, feePayer)
	}

	// check write zero address and read
	{
		writeParentOperatorFeePayer(dbm, common.Address{})
		feePayer := readParentOperatorFeePayer(dbm)
		assert.Equal(t, common.Address{}, feePayer)
	}
	{
		writeChildOperatorFeePayer(dbm, common.Address{})
		feePayer := readChildOperatorFeePayer(dbm)
		assert.Equal(t, common.Address{}, feePayer)
	}
}
