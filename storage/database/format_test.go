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

package database

import (
	"flag"
	"sync"
	"testing"

	"github.com/kaiachain/kaia/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var updateDiskFormat = flag.Bool("update", false, "rewrite testdata/disk-format.txt")

const diskFormatFile = "testdata/disk-format.txt"

var (
	formatNumber = uint64(20190815)
	formatHash1  = common.HexToHash("0x1341655")
)

// TestDiskFormat writes one value through each writing accessor and compares
// every stored pair, in every database, with testdata/disk-format.txt. The
// file is the disk format: a change to it is a change of the format.
func TestDiskFormat(t *testing.T) {
	dir := t.TempDir()
	writeFormatFixture(t, NewDBManager(&DBConfig{Dir: dir, DBType: LevelDB}))

	got, want, err := CheckDiskFormatForTest(dir, diskFormatFile, *updateDiskFormat)
	require.NoError(t, err)
	assert.Equal(t, want, got, "the disk format changed; if on purpose, run with -update")
}

func writeFormatFixture(t *testing.T, dbm DBManager) {
	var (
		n  = formatNumber
		h1 = formatHash1
	)
	// State
	dbm.WriteMerkleProof(h1.Bytes(), []byte{0xc0})
	// Metadata
	require.NoError(t, dbm.CreateMigrationDBAndSetStatus(n, &sync.Mutex{}, func() {}))
	dbm.Close()
}
