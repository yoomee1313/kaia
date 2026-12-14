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
	"testing"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var updateDiskFormat = flag.Bool("update", false, "rewrite testdata/disk-format.txt")

// TestDiskFormat pins the stored data of this package to testdata/disk-format.txt.
func TestDiskFormat(t *testing.T) {
	dir := t.TempDir()
	db := database.NewDBManager(&database.DBConfig{Dir: dir, DBType: database.LevelDB})
	var (
		n  = uint64(20190815)
		h1 = common.HexToHash("0x1341655")
		h2 = common.HexToHash("0x1343a3f")
	)
	rs := types.Receipts{{Status: types.ReceiptStatusSuccessful, TxHash: h2, GasUsed: 21000, Logs: []*types.Log{}}}
	writeHash(db.Table(database.ChildChainTxHashes), h1.Bytes(), h2)
	writeNumber(db.Table(database.LastIndexedBlock), n)
	writeReceiptFromParentChain(db.Table(database.ReceiptsFromParentChain), h1, rs[0])
	writeHash(db.Table(database.HandleTxHashes), h1.Bytes(), h2)
	writeNumber(db.Table(database.AnchoredBlock), n)
	writeAddress(db.Table(database.ParentOperatorFeePayer), common.HexToAddress("0x1234"))
	writeAddress(db.Table(database.ChildOperatorFeePayer), common.HexToAddress("0x1234"))
	db.Close()

	got, want, err := database.CheckDiskFormatForTest(dir, "testdata/disk-format.txt", *updateDiskFormat)
	require.NoError(t, err)
	assert.Equal(t, want, got, "the disk format changed; if on purpose, run with -update")
}
