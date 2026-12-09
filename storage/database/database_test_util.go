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

package database

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/syndtr/goleveldb/leveldb/opt"
)

// NewLevelDBManagerForTest returns a DBManager, consisted of only LevelDB.
// It also accepts LevelDB option, opt.Options.
func NewLevelDBManagerForTest(dbc *DBConfig, levelDBOption *opt.Options) (DBManager, error) {
	dbm := newDatabaseManager(dbc)

	checkDBEntryConfigRatio()

	var ldb *levelDB
	var err error
	for i := range int(databaseEntryTypeSize) {
		if dbm.config.SingleDB {
			if i == 0 {
				ldb, err = NewLevelDBWithOption(dbc.Dir, levelDBOption)
			}
		} else {
			dir := filepath.Join(dbc.Dir, dbBaseDirs[i])
			LDBOption := getLevelDBOptionByDBType(levelDBOption, DBEntryType(i))
			LDBOption.Compression = getCompressionType(dbc.LevelDBCompression, DBEntryType(i))

			ldb, err = NewLevelDBWithOption(dir, LDBOption)

			fmt.Printf("Database: %-15s Compression: %-15s DisableBufferPool: %v \n", dbBaseDirs[i], LDBOption.Compression, levelDBOption.DisableBufferPool)
		}

		if err != nil {
			return nil, fmt.Errorf("failed to create new LevelDB with options. err: %v", err)
		}

		dbm.dbs[i] = ldb
	}

	return dbm, nil
}

// getLevelDBOptionByDBType returns scaled LevelDB option from the given LevelDB option.
// Some settings are not changed since they are not globally shared resources.
// e.g., NoSync or CompactionTableSizeMultiplier
func getLevelDBOptionByDBType(levelDBOption *opt.Options, i DBEntryType) *opt.Options {
	copiedLevelDBOption := *levelDBOption
	ratio := dbConfigRatio[i]
	copiedLevelDBOption.WriteBuffer = levelDBOption.WriteBuffer * ratio / 100

	return &copiedLevelDBOption
}

// CheckDiskFormatForTest compares every pair stored in the databases under dir
// with the file golden, one "<database> <key> <value>" line per pair, sorted.
// With update, it rewrites the file first. It returns the stored and the
// expected lines, for the disk format tests of the packages that own the data.
func CheckDiskFormatForTest(dir, golden string, update bool) (got, want string, err error) {
	var lines []string
	for i := DBEntryType(0); i < databaseEntryTypeSize; i++ {
		d := dbBaseDirs[i]
		if d == "" {
			continue
		}
		paths, _ := filepath.Glob(filepath.Join(dir, d) + "*")
		for _, path := range paths {
			if path != filepath.Join(dir, d) && !(i == StateTrieMigrationDB && strings.HasPrefix(filepath.Base(path), d+"_")) {
				continue
			}
			db, err := NewLevelDB(&DBConfig{Dir: path, DBType: LevelDB}, MiscDB)
			if err != nil {
				return "", "", err
			}
			it := db.NewIterator(nil, nil)
			for it.Next() {
				v := hex.EncodeToString(it.Value())
				if v == "" {
					v = "-"
				}
				lines = append(lines, fmt.Sprintf("%s %x %s", d, it.Key(), v))
			}
			it.Release()
			err = it.Error()
			db.Close()
			if err != nil {
				return "", "", err
			}
		}
	}
	sort.Strings(lines)
	got = strings.Join(lines, "\n") + "\n"
	if update {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			return "", "", err
		}
	}
	b, err := os.ReadFile(golden)
	return got, string(b), err
}
