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
	"crypto/sha256"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/opt"
)

// makeRandomLevelDB writes n random hash-like keys to a new LevelDB with a
// small write buffer, so that compactions rewrite its tables as a node's do.
func makeRandomLevelDB(t *testing.T, dir string, n int) map[string][]byte {
	db, err := leveldb.OpenFile(dir, &opt.Options{WriteBuffer: 64 * opt.KiB, CompactionTableSize: 64 * opt.KiB})
	require.NoError(t, err)
	rnd := rand.New(rand.NewSource(1))
	want := make(map[string][]byte, n)
	for i := 0; i < n; i++ {
		key := sha256.Sum256([]byte{byte(i), byte(i >> 8), byte(i >> 16)})
		value := make([]byte, 50+rnd.Intn(200))
		rnd.Read(value)
		require.NoError(t, db.Put(key[:], value, nil))
		want[string(key[:])] = value
	}
	require.NoError(t, db.Close())
	return want
}

func logCount(t *testing.T, dir, what string) int {
	n := 0
	for _, name := range []string{"LOG", "LOG.old"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			n += strings.Count(string(b), what)
		}
	}
	return n
}

func TestRepackLevelDB(t *testing.T) {
	tmp := t.TempDir()
	src, dst := filepath.Join(tmp, "src"), filepath.Join(tmp, "dst")
	want := makeRandomLevelDB(t, src, 20000)
	require.Greater(t, logCount(t, src, "table@compaction committed"), 0, "the source should have been compacted")

	stat, err := RepackLevelDB(src, dst, opt.NoCompression)
	require.NoError(t, err)
	assert.Equal(t, int64(len(want)), stat.Keys)
	assert.Zero(t, logCount(t, dst, "table@compaction committed"), "a copy in key order needs no compaction")

	db, err := leveldb.OpenFile(dst, &opt.Options{ReadOnly: true})
	require.NoError(t, err)
	defer db.Close()
	for k, v := range want {
		got, err := db.Get([]byte(k), nil)
		require.NoError(t, err)
		require.Equal(t, v, got)
	}

	// The destination must be new.
	_, err = RepackLevelDB(src, dst, opt.NoCompression)
	assert.Error(t, err)
}

func TestRepackChainData(t *testing.T) {
	tmp := t.TempDir()
	src, dst := filepath.Join(tmp, "chaindata"), filepath.Join(tmp, "out")
	makeRandomLevelDB(t, filepath.Join(src, "statetrie", "0"), 3000)
	makeRandomLevelDB(t, filepath.Join(src, "misc"), 1000)
	require.NoError(t, os.MkdirAll(filepath.Join(src, "ancient", "chain"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "ancient", "chain", "headers.0000.cdat"), []byte("frozen"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "ancient", "chain", "FLOCK"), nil, 0o644))

	_, err := RepackChainData(src, dst, "", StateTrieOnlyNoCompression, nil)
	require.NoError(t, err)

	// One directory of it, to the same path.
	part := filepath.Join(tmp, "part")
	_, err = RepackChainData(src, part, "statetrie", StateTrieOnlyNoCompression, nil)
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(part, "statetrie", "0", "CURRENT"))
	assert.NoError(t, err)
	_, err = os.Stat(filepath.Join(part, "misc"))
	assert.True(t, os.IsNotExist(err))

	for _, rel := range []string{"statetrie/0", "misc"} {
		_, err := os.Stat(filepath.Join(dst, rel, "CURRENT"))
		assert.NoError(t, err, rel)
	}
	b, err := os.ReadFile(filepath.Join(dst, "ancient", "chain", "headers.0000.cdat"))
	require.NoError(t, err)
	assert.Equal(t, "frozen", string(b))
	_, err = os.Stat(filepath.Join(dst, "ancient", "chain", "FLOCK"))
	assert.True(t, os.IsNotExist(err), "lock files are not copied")

	assert.Equal(t, StateTrieDB, repackEntryType("statetrie/0"))
	assert.Equal(t, ReceiptsDB, repackEntryType("receipts"))
	assert.Equal(t, StateTrieMigrationDB, repackEntryType("statetrie_migrated_100/1"))
	assert.Equal(t, MiscDB, repackEntryType("balindex"))
}
