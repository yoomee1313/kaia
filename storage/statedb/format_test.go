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

package statedb

import (
	"flag"
	"testing"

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
	n := uint64(20190815)
	h1 := common.HexToHash("0x1341655")
	h2 := common.HexToHash("0x1343a3f")
	ext := common.BytesToExtHash(append(h1.Bytes(), 1, 2, 3, 4, 5, 6, 7))
	sdb := NewDatabase(db)
	sdb.WriteTrieNode(h2.ExtendZero(), []byte{0xc0}) // a legacy 32-byte key
	sdb.WriteTrieNode(ext, []byte{0xc1, 0x80})
	sdb.WriteCode(h1, []byte{0x60, 0x00})
	sdb.WritePreimages(n, map[common.Hash][]byte{h2: []byte("preimage")})
	require.NoError(t, sdb.StartMigration(n))
	sdb.WritePruningEnabled()
	writePruningMarks(sdb.tables.pruningMarks, []PruningMark{{Number: n, Hash: ext}})
	sdb.WriteLastPrunedBlockNumber(n)
	NewProofDB(db).WriteMerkleProof(h1.Bytes(), []byte{0xc0})
	require.NoError(t, db.Table(database.PruningMarkDir).Put(nil, []byte("ancient/pruning")))
	db.Close()

	got, want, err := database.CheckDiskFormatForTest(dir, "testdata/disk-format.txt", *updateDiskFormat)
	require.NoError(t, err)
	assert.Equal(t, want, got, "the disk format changed; if on purpose, run with -update")
}
