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
	"flag"
	"math/big"
	"testing"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var updateDiskFormat = flag.Bool("update", false, "rewrite testdata/disk-format.txt")

// TestDiskFormat writes one value through each writing accessor of this
// package and compares every stored pair with testdata/disk-format.txt. The
// file is the disk format: a change to it is a change of the format.
func TestDiskFormat(t *testing.T) {
	dir := t.TempDir()
	db := database.NewDBManager(&database.DBConfig{Dir: dir, DBType: database.LevelDB})
	var (
		n  = uint64(20190815)
		h1 = common.HexToHash("0x1341655")
		h2 = common.HexToHash("0x1343a3f")
	)
	tx := formatSignedTx(t)
	rs := types.Receipts{{Status: types.ReceiptStatusSuccessful, TxHash: tx.Hash(), GasUsed: 21000, Logs: []*types.Log{}}}
	writeChildChainTxHash(db, h1, h2)
	writeLastIndexedBlockNumber(db, n)
	writeReceiptFromParentChain(db, h1, rs[0])
	writeHandleTxHashFromRequestTxHash(db, h1, h2)
	writeAnchoredBlockNumber(db, n)
	writeParentOperatorFeePayer(db, common.HexToAddress("0x1234"))
	writeChildOperatorFeePayer(db, common.HexToAddress("0x1234"))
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
