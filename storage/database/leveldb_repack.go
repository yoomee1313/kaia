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
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/filter"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

// A LevelDB written in key order is built by table moves alone: every table a
// memtable flush makes is above the keys of every table before it, so no
// compaction has to merge it with another. RepackLevelDB copies a LevelDB that
// way; the copy holds the same keys and values in a few large tables instead
// of the many small ones compactions leave, and reads faster.

const (
	repackWriteBuffer = 64 * opt.MiB // memtable, and so the size of the tables the copy is made of
	repackBatchSize   = 16 * opt.MiB
)

// RepackStat describes a repacked LevelDB.
type RepackStat struct {
	Keys  int64
	Bytes int64    // of the keys and values
	Sum   [32]byte // sha256 of the keys and values in key order, each prefixed by its length
}

// RepackLevelDB copies the LevelDB at src, opened read-only, into a new LevelDB
// at dst in key order, then reads dst back and checks that it holds the same
// keys and values.
func RepackLevelDB(src, dst string, compression opt.Compression) (RepackStat, error) {
	in, err := leveldb.OpenFile(src, &opt.Options{ReadOnly: true, ErrorIfMissing: true})
	if err != nil {
		return RepackStat{}, fmt.Errorf("open %s: %w", src, err)
	}
	defer in.Close()

	out, err := leveldb.OpenFile(dst, &opt.Options{
		ErrorIfExist:                  true,
		WriteBuffer:                   repackWriteBuffer,
		BlockCacheCapacity:            opt.DefaultBlockCacheCapacity,
		Filter:                        filter.NewBloomFilter(10),
		CompactionTableSize:           2 * opt.MiB,
		CompactionTableSizeMultiplier: 1.0,
		DisableSeeksCompaction:        true,
		Compression:                   compression,
	})
	if err != nil {
		return RepackStat{}, fmt.Errorf("create %s: %w", dst, err)
	}
	stat, err := repackCopy(in, out)
	if cerr := out.Close(); err == nil && cerr != nil {
		err = fmt.Errorf("close %s: %w", dst, cerr)
	}
	if err != nil {
		return stat, err
	}

	check, err := leveldb.OpenFile(dst, &opt.Options{ReadOnly: true, ErrorIfMissing: true})
	if err != nil {
		return stat, fmt.Errorf("reopen %s: %w", dst, err)
	}
	defer check.Close()
	got, err := repackSum(check)
	if err != nil {
		return stat, fmt.Errorf("read %s back: %w", dst, err)
	}
	if got != stat {
		return stat, fmt.Errorf("%s does not hold what was copied: %d keys, %d bytes, sum %x; copied %d keys, %d bytes, sum %x",
			dst, got.Keys, got.Bytes, got.Sum, stat.Keys, stat.Bytes, stat.Sum)
	}
	return stat, nil
}

func repackCopy(in, out *leveldb.DB) (RepackStat, error) {
	it := in.NewIterator(nil, nil)
	defer it.Release()
	h, stat := sha256.New(), RepackStat{}
	batch, prev := new(leveldb.Batch), []byte(nil)
	for it.Next() {
		key, value := it.Key(), it.Value()
		if prev != nil && bytes.Compare(key, prev) <= 0 {
			return stat, fmt.Errorf("source not in key order at key %d", stat.Keys)
		}
		prev = append(prev[:0], key...)
		repackAdd(h, &stat, key, value)
		batch.Put(key, value)
		if len(batch.Dump()) >= repackBatchSize {
			if err := out.Write(batch, nil); err != nil {
				return stat, err
			}
			batch.Reset()
		}
	}
	if err := it.Error(); err != nil {
		return stat, err
	}
	if batch.Len() > 0 {
		if err := out.Write(batch, nil); err != nil {
			return stat, err
		}
	}
	copy(stat.Sum[:], h.Sum(nil))
	return stat, nil
}

func repackSum(db *leveldb.DB) (RepackStat, error) {
	it := db.NewIterator(nil, nil)
	defer it.Release()
	h, stat := sha256.New(), RepackStat{}
	for it.Next() {
		repackAdd(h, &stat, it.Key(), it.Value())
	}
	copy(stat.Sum[:], h.Sum(nil))
	return stat, it.Error()
}

func repackAdd(h hash.Hash, stat *RepackStat, key, value []byte) {
	var n [binary.MaxVarintLen64]byte
	h.Write(n[:binary.PutUvarint(n[:], uint64(len(key)))])
	h.Write(key)
	h.Write(n[:binary.PutUvarint(n[:], uint64(len(value)))])
	h.Write(value)
	stat.Keys++
	stat.Bytes += int64(len(key) + len(value))
}

// RepackChainData copies rel, a path in the chain database directory src ("" for
// all of it), to the same path in dst: every LevelDB in it is repacked with the
// compression a node gives its database, and every other file (a freezer, for
// one) is copied as it is, but LOCK files. It returns the bytes of keys and
// values repacked and of files copied.
func RepackChainData(src, dst, rel string, compression LevelDBCompressionType, w io.Writer) (int64, error) {
	return repackTree(src, dst, rel, compression, w)
}

func repackTree(src, dst, rel string, compression LevelDBCompressionType, w io.Writer) (int64, error) {
	dir := filepath.Join(src, rel)
	if _, err := os.Stat(filepath.Join(dir, "CURRENT")); err == nil {
		ct := getCompressionType(compression, repackEntryType(rel))
		stat, err := RepackLevelDB(dir, filepath.Join(dst, rel), ct)
		if err != nil {
			return 0, err
		}
		if w != nil {
			fmt.Fprintf(w, "repacked %s: %d keys, %.2f GiB, sha256 %x\n", rel, stat.Keys, float64(stat.Bytes)/(1<<30), stat.Sum[:8])
		}
		return stat.Bytes, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(filepath.Join(dst, rel), 0o755); err != nil {
		return 0, err
	}
	var total int64
	for _, e := range entries {
		name := filepath.Join(rel, e.Name())
		switch {
		case e.IsDir():
			n, err := repackTree(src, dst, name, compression, w)
			if err != nil {
				return total, err
			}
			total += n
		case e.Type().IsRegular() && e.Name() != "LOCK" && e.Name() != "FLOCK":
			n, err := repackCopyFile(filepath.Join(src, name), filepath.Join(dst, name))
			if err != nil {
				return total, err
			}
			total += n
		}
	}
	return total, nil
}

// repackEntryType is the entry type of the database at rel, a path inside a
// chain database directory, for its compression.
func repackEntryType(rel string) DBEntryType {
	top := strings.Split(filepath.ToSlash(rel), "/")[0]
	for et, dir := range dbBaseDirs {
		if top == dir {
			return DBEntryType(et)
		}
	}
	if strings.HasPrefix(top, dbBaseDirs[StateTrieMigrationDB]) {
		return StateTrieMigrationDB
	}
	return MiscDB
}

func repackCopyFile(src, dst string) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return n, err
}
