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

package database_test

import (
	"encoding/hex"
	"flag"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/kaiachain/kaia/blockchain"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/statedb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var updateDiskFormat = flag.Bool("update", false, "rewrite testdata/disk-format.txt")

const diskFormatFile = "testdata/disk-format.txt"

var (
	formatNumber = uint64(20190815)
	formatHash1  = common.HexToHash("0x1341655")
	formatHash2  = common.HexToHash("0x1343a3f")
	formatAddr   = common.HexToAddress("0x1234")
	formatExt    = common.BytesToExtHash(append(formatHash1.Bytes(), 1, 2, 3, 4, 5, 6, 7))
)

// TestDiskFormat writes one value through each writing accessor and compares
// every stored pair, in every database, with testdata/disk-format.txt. The
// file is the disk format: a change to it is a change of the format.
func TestDiskFormat(t *testing.T) {
	dir := t.TempDir()
	writeFormatFixture(t, database.NewDBManager(&database.DBConfig{Dir: dir, DBType: database.LevelDB}))

	var lines []string
	for i := database.DBEntryType(0); i < database.DatabaseEntryTypeSize; i++ {
		d := i.String()
		if d == "" {
			continue
		}
		path := filepath.Join(dir, d)
		if i == database.StateTrieMigrationDB {
			path += "_" + strconv.FormatUint(formatNumber, 10)
		}
		db, err := database.NewLevelDB(&database.DBConfig{Dir: path, DBType: database.LevelDB}, database.MiscDB)
		require.NoError(t, err)
		it := db.NewIterator(nil, nil)
		for it.Next() {
			v := hex.EncodeToString(it.Value())
			if v == "" {
				v = "-"
			}
			lines = append(lines, fmt.Sprintf("%s %x %s", d, it.Key(), v))
		}
		it.Release()
		require.NoError(t, it.Error())
		db.Close()
	}
	sort.Strings(lines)
	got := strings.Join(lines, "\n") + "\n"

	if *updateDiskFormat {
		require.NoError(t, os.WriteFile(diskFormatFile, []byte(got), 0o644))
	}
	want, err := os.ReadFile(diskFormatFile)
	require.NoError(t, err)
	assert.Equal(t, string(want), got, "the disk format changed; if on purpose, run with -update")
}

func writeFormatFixture(t *testing.T, dbm database.DBManager) {
	var (
		n     = formatNumber
		h1    = formatHash1
		h2    = formatHash2
		addr  = formatAddr
		ext   = formatExt
		tx    = formatSignedTx(t)
		block = types.NewBlockWithHeader(&types.Header{Number: new(big.Int).SetUint64(n)}).WithBody(types.Transactions{tx})
		rs    = types.Receipts{{Status: types.ReceiptStatusSuccessful, TxHash: tx.Hash(), GasUsed: 21000, Logs: []*types.Log{}}}
	)
	// Chain
	blockchain.WriteHeader(dbm, block.Header())
	blockchain.WriteCanonicalHash(dbm, block.Hash(), n)
	blockchain.WriteBlock(dbm, block) // the body; the header is the same
	blockchain.WriteReceipts(dbm, block.Hash(), n, rs)
	blockchain.WriteTd(dbm, block.Hash(), n, big.NewInt(77))
	// State
	// the state tables, as written by statedb
	require.NoError(t, dbm.Table(database.TrieNodes).Put(h2.Bytes(), []byte{0xc0})) // a legacy 32-byte key
	require.NoError(t, dbm.Table(database.TrieNodes).Put(ext.Bytes(), []byte{0xc1, 0x80}))
	require.NoError(t, dbm.Table(database.Codes).Put(h1.Bytes(), []byte{0x60, 0x00}))
	require.NoError(t, dbm.Table(database.Preimages).Put(h2.Bytes(), []byte("preimage")))
	// the snapshot tables, as written by snapshot
	require.NoError(t, dbm.Table(database.AccountSnapshots).Put(h1.Bytes(), []byte{0xc1, 0x01}))
	require.NoError(t, dbm.Table(database.StorageSnapshots).Put(append(h1.Bytes(), h2.Bytes()...), []byte{0x02}))
	require.NoError(t, dbm.Table(database.SnapshotRoot).Put(nil, h2.Bytes()))
	require.NoError(t, dbm.Table(database.SnapshotJournal).Put(nil, []byte("journal")))
	require.NoError(t, dbm.Table(database.SnapshotGenerator).Put(nil, []byte("generator")))
	require.NoError(t, dbm.Table(database.SnapshotDisabled).Put(nil, []byte("42")))
	require.NoError(t, dbm.Table(database.SnapshotRecovery).Put(nil, common.Int64ToByteBigEndian(n)))
	require.NoError(t, dbm.Table(database.SnapshotSyncStatus).Put(nil, []byte("status")))
	require.NoError(t, dbm.Table(database.PruningEnabled).Put(nil, []byte("42")))
	require.NoError(t, dbm.Table(database.PruningMarks).Put(append(common.Int64ToByteBigEndian(n), ext.Bytes()...), []byte{0x01}))
	require.NoError(t, dbm.Table(database.LastPrunedBlock).Put(nil, common.Int64ToByteLittleEndian(n)))
	require.NoError(t, dbm.Table(database.MerkleProofNodes).Put(h1.Bytes(), []byte{0xc0}))
	// Index
	blockchain.WriteTxLookupEntries(dbm, block)
	batch := blockchain.NewSenderTxHashToTxHashBatch(dbm)
	blockchain.PutSenderTxHashToTxHashToBatch(dbm, batch, h1, h2)
	require.NoError(t, batch.Write())
	require.NoError(t, dbm.Table(database.BloomBits).Put(blockchain.BloomBitsKey(3, 5, h1), []byte{0x01, 0x02}))
	blockchain.WriteValidSections(dbm, []byte{0x00, 0x05})
	blockchain.WriteSectionHead(dbm, []byte{0x00, 0x05}, h2)
	// Metadata
	blockchain.WriteHeadHeaderHash(dbm, h1)
	blockchain.WriteHeadFastBlockHash(dbm, h2)
	for i := 0; i < 130; i++ { // the backup is the hash written 128 writes earlier
		blockchain.WriteHeadBlockHash(dbm, common.BigToHash(big.NewInt(int64(i+1))))
		blockchain.WriteHeadFastBlockHash(dbm, common.BigToHash(big.NewInt(int64(i+1))))
	}
	blockchain.WriteFastTrieProgress(dbm, 300)
	blockchain.WriteDatabaseVersion(dbm, 3)
	require.NoError(t, statedb.StartMigration(dbm, n))
	blockchain.WriteChainConfig(dbm, h1, params.TestChainConfig)
	blockchain.WriteBadBlock(dbm, block)
	require.NoError(t, dbm.Table(database.IstanbulSnapshots).Put(h1.Bytes(), []byte(`{"number":1}`)))
	require.NoError(t, dbm.Table(database.Governances).Put(common.Int64ToByteLittleEndian(n), []byte(`{"governance.unitprice":25}`)))
	require.NoError(t, dbm.Table(database.GovernanceIdxHistory).Put(nil, []byte(fmt.Sprintf("[%d]", n))))
	require.NoError(t, dbm.Table(database.GovernanceState).Put(nil, []byte("state")))
	// the bridge tables, as written by node/sc
	rct, err := rlp.EncodeToBytes((*types.ReceiptForStorage)(rs[0]))
	require.NoError(t, err)
	require.NoError(t, dbm.Table(database.ChildChainTxHashes).Put(h1.Bytes(), h2.Bytes()))
	require.NoError(t, dbm.Table(database.LastIndexedBlock).Put(nil, common.Int64ToByteBigEndian(n)))
	require.NoError(t, dbm.Table(database.AnchoredBlock).Put(nil, common.Int64ToByteBigEndian(n)))
	require.NoError(t, dbm.Table(database.ReceiptsFromParentChain).Put(h1.Bytes(), rct))
	require.NoError(t, dbm.Table(database.HandleTxHashes).Put(h1.Bytes(), h2.Bytes()))
	require.NoError(t, dbm.Table(database.ParentOperatorFeePayer).Put(nil, addr.Bytes()))
	require.NoError(t, dbm.Table(database.ChildOperatorFeePayer).Put(nil, addr.Bytes()))
	dbm.Close()
}

func formatSignedTx(t *testing.T) *types.Transaction {
	key, err := crypto.HexToECDSA("45a915e4d060149eb4365960e6a7a45f334393093061116b197e3240065ff2d8")
	require.NoError(t, err)
	tx, err := types.SignTx(types.NewTransaction(0, formatAddr, big.NewInt(1), 21000, big.NewInt(1), nil),
		types.LatestSignerForChainID(big.NewInt(18)), key)
	require.NoError(t, err)
	return tx
}
