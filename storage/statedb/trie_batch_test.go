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
	"fmt"
	"math/rand"
	"testing"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/require"
)

// batchCase is a trie of base keys, committed, and a batch of updates on it:
// new keys, changed and unchanged values, deletions of existing and missing
// keys, and keys updated twice.
type batchCase struct {
	base             [][]byte
	keys, values     [][]byte
	pruning, collect bool
}

func newBatchCase(rng *rand.Rand, baseCount, batchCount int) batchCase {
	key := func() []byte { return crypto.Keccak256(fmt.Appendf(nil, "%d", rng.Int63())) }
	value := func() []byte { return fmt.Appendf(nil, "v%d", rng.Intn(1000)) }
	var c batchCase
	for range baseCount {
		c.base = append(c.base, key())
	}
	for range batchCount {
		var k, v []byte
		switch r := rng.Intn(10); {
		case r < 3 && len(c.base) > 0:
			k, v = c.base[rng.Intn(len(c.base))], nil
		case r < 6 && len(c.base) > 0:
			k, v = c.base[rng.Intn(len(c.base))], value()
		case r < 7 && len(c.keys) > 0:
			i := rng.Intn(len(c.keys))
			k, v = c.keys[i], value()
		case r < 8:
			k, v = key(), nil
		default:
			k, v = key(), value()
		}
		c.keys, c.values = append(c.keys, k), append(c.values, v)
	}
	return c
}

// run applies the batch to a trie opened at the committed base, in order or
// with workers, and returns the root and the nodes marked for pruning, without
// the nonces the hasher gives them.
func (c batchCase) run(t *testing.T, workers int) (common.Hash, map[common.Hash]uint64) {
	dbm := database.NewMemoryDBManager()
	if c.pruning {
		dbm.WritePruningEnabled()
	}
	db := NewDatabase(dbm)
	opts := &TrieOpts{}
	if c.pruning {
		opts.PruningBlockNumber = 1
	}
	base, err := newTrie(common.ExtHash{}, db, opts, false)
	require.NoError(t, err)
	for _, k := range c.base {
		require.NoError(t, base.TryUpdate(k, []byte("base")))
	}
	root, err := base.CommitExt(nil)
	require.NoError(t, err)

	tr, err := newTrie(root, db, opts, false)
	require.NoError(t, err)
	hexKeys := make([][]byte, len(c.keys))
	for i, k := range c.keys {
		hexKeys[i] = keybytesToHex(k)
	}
	require.NoError(t, tr.TryUpdateBatch(hexKeys, c.values, workers))
	marks := make(map[common.Hash]uint64, len(tr.pruningMarksCache))
	for hash, number := range tr.pruningMarksCache {
		marks[hash.Unextend()] = number
	}
	return tr.Hash(), marks
}

// TestTryUpdateBatch checks that updating the subtries of the root in parallel
// gives the root and the pruning marks of updating the keys in order.
func TestTryUpdateBatch(t *testing.T) {
	defer func(n int) { MinParallelBatch = n }(MinParallelBatch)
	MinParallelBatch = 1
	rng := rand.New(rand.NewSource(1))
	sizes := []struct{ base, batch int }{
		{0, 1}, {0, 2}, {0, 100}, {1, 1}, {2, 2}, {3, 10}, {16, 16}, {50, 200}, {500, 100}, {2000, 2000},
	}
	for _, pruning := range []bool{false, true} {
		for _, size := range sizes {
			for seed := range 5 {
				c := newBatchCase(rng, size.base, size.batch)
				c.pruning = pruning
				name := fmt.Sprintf("pruning=%v/base=%d/batch=%d/%d", pruning, size.base, size.batch, seed)
				wantRoot, wantMarks := c.run(t, 1)
				gotRoot, gotMarks := c.run(t, 8)
				require.Equal(t, wantRoot, gotRoot, name)
				require.Equal(t, wantMarks, gotMarks, name)
			}
		}
	}
}

// TestTryUpdateBatchToOneChild deletes all but one subtrie of the root, which
// the update in order reduces.
func TestTryUpdateBatchToOneChild(t *testing.T) {
	defer func(n int) { MinParallelBatch = n }(MinParallelBatch)
	MinParallelBatch = 1
	rng := rand.New(rand.NewSource(2))
	c := newBatchCase(rng, 300, 0)
	first := keybytesToHex(c.base[0])[0]
	for _, k := range c.base {
		if keybytesToHex(k)[0] != first {
			c.keys, c.values = append(c.keys, k), append(c.values, nil)
		}
	}
	for _, pruning := range []bool{false, true} {
		c.pruning = pruning
		wantRoot, wantMarks := c.run(t, 1)
		gotRoot, gotMarks := c.run(t, 8)
		require.Equal(t, wantRoot, gotRoot)
		require.Equal(t, wantMarks, gotMarks)
	}
}
