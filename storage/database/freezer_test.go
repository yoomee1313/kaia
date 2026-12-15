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
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestFreezer_Support checks which database setups can hold freezers.
func TestFreezer_Support(t *testing.T) {
	for _, tc := range []struct {
		name string
		dbc  DBConfig
		ok   bool
	}{
		{name: "leveldb", dbc: DBConfig{DBType: LevelDB}, ok: true},
		{name: "memory", dbc: DBConfig{DBType: MemoryDB}},
		{name: "dynamo", dbc: DBConfig{DBType: DynamoDB}},
		{name: "single", dbc: DBConfig{DBType: LevelDB, SingleDB: true}},
		{name: "secondary rocksdb", dbc: DBConfig{DBType: RocksDB, RocksDBConfig: &RocksDBConfig{Secondary: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ok, _ := checkFreezerSupport(&tc.dbc)
			assert.Equal(t, tc.ok, ok)
		})
	}
}
