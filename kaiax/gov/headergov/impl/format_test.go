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
package impl

import (
	"flag"
	"fmt"
	"testing"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var updateDiskFormat = flag.Bool("update", false, "rewrite testdata/disk-format.txt")

// TestDiskFormat writes one value to each legacy table of this package, which
// it only reads, and compares every stored pair with testdata/disk-format.txt.
// The file is the disk format: a change to it is a change of the format.
func TestDiskFormat(t *testing.T) {
	dir := t.TempDir()
	db := database.NewDBManager(&database.DBConfig{Dir: dir, DBType: database.LevelDB})
	n := uint64(20190815)
	require.NoError(t, db.Table(database.Governances).Put(common.Int64ToByteLittleEndian(n), []byte(`{"governance.unitprice":25}`)))
	require.NoError(t, db.Table(database.GovernanceIdxHistory).Put(nil, []byte(fmt.Sprintf("[%d]", n))))
	require.NoError(t, db.Table(database.GovernanceState).Put(nil, []byte("state")))
	db.Close()

	got, want, err := database.CheckDiskFormatForTest(dir, "testdata/disk-format.txt", *updateDiskFormat)
	require.NoError(t, err)
	assert.Equal(t, want, got, "the disk format changed; if on purpose, run with -update")
}
