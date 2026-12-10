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

package cn

import (
	"fmt"
	"os"
	"testing"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/bitutil"
	"github.com/kaiachain/kaia/log"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
)

// The tests below, moved from storage/database, run on databases of the types
// and layouts below.
var (
	schemaDBs       []database.DBManager
	schemaDBConfigs []*database.DBConfig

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

// TestDBManager_BloomBits tests read, write and delete operations of bloom bits
func TestDBManager_BloomBits(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)
	for _, dbm := range schemaDBs {
		schemaHash1 := common.HexToHash("123456")
		schemaHash2 := common.HexToHash("654321")

		sh, _ := readBloomBits(dbm, schemaHash1[:])
		assert.Nil(t, sh)

		writeBloomBits(dbm, schemaHash1[:], schemaHash1[:])

		sh, err := readBloomBits(dbm, schemaHash1[:])
		if err != nil {
			t.Fatal("Failed to read bloom bits", "err", err)
		}
		assert.Equal(t, schemaHash1[:], sh)

		writeBloomBits(dbm, schemaHash1[:], schemaHash2[:])

		sh, err = readBloomBits(dbm, schemaHash1[:])
		if err != nil {
			t.Fatal("Failed to read bloom bits", "err", err)
		}
		assert.Equal(t, schemaHash2[:], sh)

		// the bits of a bit set in no block compress to nothing
		writeBloomBits(dbm, schemaHash1[:], bitutil.CompressBytes(make([]byte, 512)))

		sh, err = readBloomBits(dbm, schemaHash1[:])
		if err != nil {
			t.Fatal("Failed to read bloom bits", "err", err)
		}
		bits, err := bitutil.DecompressBytes(sh, 512)
		assert.NoError(t, err)
		assert.Equal(t, make([]byte, 512), bits)
	}
}
