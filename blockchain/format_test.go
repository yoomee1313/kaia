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
	"flag"
	"math/big"
	"testing"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var updateDiskFormat = flag.Bool("update", false, "rewrite testdata/disk-format.txt")

// formatChainConfig is copied before any test runs, as other tests of this
// package change params.TestChainConfig.
var formatChainConfig = params.TestChainConfig.Copy()

// TestDiskFormat pins the stored data of this package to testdata/disk-format.txt.
func TestDiskFormat(t *testing.T) {
	dir := t.TempDir()
	db := database.NewDBManager(&database.DBConfig{Dir: dir, DBType: database.LevelDB})
	var (
		n  = uint64(20190815)
		h1 = common.HexToHash("0x1341655")
		h2 = common.HexToHash("0x1343a3f")
	)
	tx := formatSignedTx(t)
	block := types.NewBlockWithHeader(&types.Header{Number: new(big.Int).SetUint64(n)}).WithBody(types.Transactions{tx})
	rs := types.Receipts{{Status: types.ReceiptStatusSuccessful, TxHash: tx.Hash(), GasUsed: 21000, Logs: []*types.Log{}}}
	cdb := NewChainDB(db)
	cdb.writeHeader(block.Header())
	cdb.writeCanonicalHash(block.Hash(), n)
	cdb.writeBody(block.Hash(), n, block.Body())
	cdb.writeReceipts(block.Hash(), n, rs)
	// the total blockscore is derived; an older version stored it
	writeTable(db, database.TotalBlockScores, numHashKey(n, block.Hash()), encodeRLP(big.NewInt(77)))
	// the receipts of the next block in the smallest form this version writes
	next := types.NewBlockWithHeader(&types.Header{Number: new(big.Int).SetUint64(n + 1)}).WithBody(types.Transactions{tx})
	cdb.writeBlockReceipts(next, types.Receipts{{Status: types.ReceiptStatusSuccessful, TxHash: tx.Hash(), GasUsed: 21000, Logs: []*types.Log{}}})
	writeTable(db, database.ChainFreezerDir, nil, []byte("ancient/chain"))
	writeTable(db, database.FrozenCompacted, nil, numberKey(n))
	writeTable(db, database.SlimTxLookups, nil, []byte{0})
	batch := cdb.NewSenderTxHashToTxHashBatch()
	cdb.PutSenderTxHashToTxHashToBatch(batch, h1, h2)
	require.NoError(t, batch.Write())
	cdb.writeBadBlock(block)
	cdb.writeTxLookupEntries(block)
	writeTable(db, database.ValidSections, nil, []byte{0x00, 0x05})
	writeTable(db, database.SectionHeads, []byte{0x00, 0x05}, h2.Bytes())
	cdb.writeHeadHeaderHash(h1)
	cdb.writeHeadFastBlockHash(h2)
	for i := 0; i < 130; i++ { // the backup is the hash written 128 writes earlier
		cdb.writeHeadBlockHash(common.BigToHash(big.NewInt(int64(i + 1))))
		cdb.writeHeadFastBlockHash(common.BigToHash(big.NewInt(int64(i + 1))))
	}
	cdb.writeDatabaseVersion(3)
	cdb.WriteChainConfig(h1, formatChainConfig)
	db.Close()

	got, want, err := database.CheckDiskFormatForTest(dir, "testdata/disk-format.txt", *updateDiskFormat)
	require.NoError(t, err)
	assert.Equal(t, want, got, "the disk format changed; if on purpose, run with -update")
}

func formatSignedTx(t *testing.T) *types.Transaction {
	key, err := crypto.HexToECDSA("45a915e4d060149eb4365960e6a7a45f334393093061116b197e3240065ff2d8")
	require.NoError(t, err)
	tx, err := types.SignTx(types.NewTransaction(0, common.HexToAddress("0x1234"), big.NewInt(1), 21000, big.NewInt(1), nil),
		types.LatestSignerForChainID(big.NewInt(18)), key)
	require.NoError(t, err)
	return tx
}
