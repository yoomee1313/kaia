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
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/kaiachain/kaia/storage/database/ancient"
)

// A freezer is an append-only file store where item n of a table is the item
// of number n, for data that is only appended and read by number. Its owner
// decides what goes into it and when; storage places it under the ancient root
// of the database, next to the other freezers, and copies it in a DB migration.

// DefaultAncientDirName is the ancient root under the database directory when
// DBConfig.AncientDir is not set.
const DefaultAncientDirName = "ancient"

// checkFreezerSupport reports whether the database can hold freezers. A setup
// without freezer support runs without them.
func checkFreezerSupport(dbc *DBConfig) (bool, string) {
	switch {
	case dbc.SingleDB:
		return false, "a single database"
	case dbc.DBType == MemoryDB || dbc.DBType == DynamoDB:
		return false, "database type " + string(dbc.DBType)
	case dbc.RocksDBConfig != nil && dbc.RocksDBConfig.Secondary:
		return false, "a secondary RocksDB"
	}
	return true, ""
}

// ancientRoot returns the directory the freezers of dbc are placed in.
func ancientRoot(dbc *DBConfig) string {
	root := dbc.AncientDir
	if root == "" {
		root = DefaultAncientDirName
	}
	if !filepath.IsAbs(root) {
		root = filepath.Join(dbc.Dir, root)
	}
	return root
}

// ErrFreezerUnsupported is returned for a database that cannot hold freezers.
var ErrFreezerUnsupported = errors.New("freezers are not supported")

// FreezerDir returns the directory of the freezer name, or an error wrapping
// ErrFreezerUnsupported if the database cannot hold freezers.
func (dbm *databaseManager) FreezerDir(name string) (string, error) {
	if ok, reason := checkFreezerSupport(dbm.config); !ok {
		return "", fmt.Errorf("%w with %s", ErrFreezerUnsupported, reason)
	}
	return filepath.Join(ancientRoot(dbm.config), name), nil
}

// OpenFreezer opens, or creates unless readonly, the freezer at dir with the
// given tables. Its metrics are registered under the name of dir. The caller
// closes it, before the database.
func (dbm *databaseManager) OpenFreezer(dir string, readonly bool, tables map[string]ancient.TableConfig) (*ancient.Freezer, error) {
	return ancient.NewFreezer(dir, dbMetricPrefix+"ancient/"+filepath.Base(dir)+"/", readonly, ancient.DefaultTableSize, tables)
}

// CompactTable compacts the rows of table id whose keys, the variable parts,
// are from start to limit; a nil limit is the end of the table.
func (dbm *databaseManager) CompactTable(id TableID, start, limit []byte) error {
	t := &tables[id]
	from := append([]byte(t.prefix), start...)
	var to []byte
	if limit != nil {
		to = append([]byte(t.prefix), limit...)
	} else if p := []byte(t.prefix); len(p) != 0 {
		to = append(p[:len(p)-1:len(p)-1], p[len(p)-1]+1)
	}
	db := dbm.tableIO(id)
	defer dbm.doneIO(id)
	return db.(kvStore).Compact(from, to)
}

// frozenData returns the freezers under the ancient root that hold data.
func frozenData(dbc *DBConfig) []string {
	entries, err := os.ReadDir(ancientRoot(dbc))
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if files, _ := os.ReadDir(filepath.Join(ancientRoot(dbc), e.Name())); len(files) != 0 {
			names = append(names, e.Name())
		}
	}
	return names
}

// checkFreezerMigration fails if dbm has freezers and the destination of a DB
// migration cannot hold them.
func (dbm *databaseManager) checkFreezerMigration(dstdbm DBManager) error {
	names := frozenData(dbm.config)
	if len(names) == 0 {
		return nil
	}
	if ok, reason := checkFreezerSupport(dstdbm.GetDBConfig()); !ok {
		return fmt.Errorf("the source has the freezers %v, but the destination does not support freezers (%s)", names, reason)
	}
	return nil
}

// migrateFreezer copies the freezers into the default ancient root of the
// migrated database. Their owners find them there by the same names.
func (dbm *databaseManager) migrateFreezer(dstdbm DBManager, quit chan struct{}) error {
	start := time.Now()
	dst := filepath.Join(dstdbm.GetDBConfig().Dir, DefaultAncientDirName)
	for _, name := range frozenData(dbm.config) {
		if err := copyFreezerDir(filepath.Join(ancientRoot(dbm.config), name), filepath.Join(dst, name), quit); err != nil {
			return err
		}
		logger.Info("Finish freezer migration", "freezer", name, "dst", dst, "elapsed", time.Since(start))
	}
	return nil
}

// copyFreezerDir copies the files of a freezer into dst, which must be empty.
func copyFreezerDir(src, dst string, quit chan struct{}) error {
	if entries, _ := os.ReadDir(dst); len(entries) != 0 {
		return fmt.Errorf("freezer directory %s of the destination is not empty", dst)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || e.Name() == "FLOCK" {
			continue
		}
		select {
		case <-quit:
			return ErrDBMigrationInterrupted
		default:
		}
		if err := copyFile(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return fmt.Errorf("failed to copy freezer file %s: %w", e.Name(), err)
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err = io.Copy(out, in); err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}
