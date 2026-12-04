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

package sc

import (
	"math/big"
	"testing"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBridgeTables_Hashes(t *testing.T) {
	tb := openBridgeTables(database.NewMemoryDBManager())
	key := common.HexToHash("0x0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e")
	value := common.HexToHash("0x0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f")

	for _, db := range []database.Database{tb.childChainTxHashes, tb.handleTxHashes} {
		assert.Equal(t, common.Hash{}, readHash(db, key))
		writeHash(db, key, value)
		assert.Equal(t, value, readHash(db, key))
		writeHash(db, key, key)
		assert.Equal(t, key, readHash(db, key))
		assert.Equal(t, common.Hash{}, readHash(db, value))
	}
}

func TestBridgeTables_BlockNumbers(t *testing.T) {
	tb := openBridgeTables(database.NewMemoryDBManager())
	for _, db := range []database.Database{tb.lastIndexedBlock, tb.anchoredBlock} {
		assert.Equal(t, uint64(0), readBlockNumber(db))
		writeBlockNumber(db, 123)
		assert.Equal(t, uint64(123), readBlockNumber(db))
		writeBlockNumber(db, 321)
		assert.Equal(t, uint64(321), readBlockNumber(db))
	}
}

func TestBridgeTables_ReceiptFromParentChain(t *testing.T) {
	db := openBridgeTables(database.NewMemoryDBManager()).receiptsFromParentChain
	blockHash := common.HexToHash("0x0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e")
	rct := &types.Receipt{TxHash: common.BigToHash(big.NewInt(12345)), GasUsed: 12345, Status: types.ReceiptStatusSuccessful}

	assert.Nil(t, readReceiptFromParentChain(db, blockHash))
	writeReceiptFromParentChain(db, blockHash, rct)
	got := readReceiptFromParentChain(db, blockHash)
	require.NotNil(t, got)
	assert.Equal(t, rct.Status, got.Status)
	assert.Equal(t, rct.GasUsed, got.GasUsed)
	assert.Equal(t, rct.TxHash, got.TxHash)
	assert.Nil(t, readReceiptFromParentChain(db, common.HexToHash("0x0f0f")))
}

func TestBridgeTables_FeePayers(t *testing.T) {
	tb := openBridgeTables(database.NewMemoryDBManager())
	assert.Equal(t, common.Address{}, readFeePayer(tb.parentFeePayer))
	assert.Equal(t, common.Address{}, readFeePayer(tb.childFeePayer))
	writeFeePayer(tb.parentFeePayer, common.HexToAddress("0x1"))
	writeFeePayer(tb.childFeePayer, common.HexToAddress("0x2"))
	assert.Equal(t, common.HexToAddress("0x1"), readFeePayer(tb.parentFeePayer))
	assert.Equal(t, common.HexToAddress("0x2"), readFeePayer(tb.childFeePayer))
}

func TestBridgeTables_Keys(t *testing.T) {
	dbm := database.NewMemoryDBManager()
	tb := openBridgeTables(dbm)
	hash := common.HexToHash("0x0e")
	writeHash(tb.childChainTxHashes, hash, hash)
	writeBlockNumber(tb.lastIndexedBlock, 1)
	writeBlockNumber(tb.anchoredBlock, 1)
	writeReceiptFromParentChain(tb.receiptsFromParentChain, hash, &types.Receipt{})
	writeHash(tb.handleTxHashes, hash, hash)
	writeFeePayer(tb.parentFeePayer, common.HexToAddress("0x1"))
	writeFeePayer(tb.childFeePayer, common.HexToAddress("0x1"))

	// stored under the keys from before the tables
	for _, key := range [][]byte{
		append([]byte("ccTxHash"), hash[:]...),
		[]byte("LastIndexedBlockKey"),
		[]byte("LastServiceChainTxReceipt"),
		append([]byte("receiptFromParentChain"), hash[:]...),
		append([]byte("vt-tx-hash-key-"), hash[:]...),
		[]byte("parentOperatorFeePayer"),
		[]byte("childOperatorFeePayer"),
	} {
		ok, err := dbm.GetMemDB().Has(key)
		require.NoError(t, err)
		assert.True(t, ok, "%q", key)
	}
}
