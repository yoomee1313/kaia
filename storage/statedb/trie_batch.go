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
	"sync"

	"github.com/kaiachain/kaia/common"
)

// MinParallelBatch is the number of keys from which TryUpdateBatch updates the
// subtries of the root in parallel.
var MinParallelBatch = 64

// TryUpdateBatch is TryUpdateWithHexKey for every key in order, with an empty
// value deleting the key. With workers > 1 and at least MinParallelBatch
// keys under a full root node, the keys under each child of the root are
// updated on their own goroutine: the subtries are disjoint, and the trie of
// a set of keys is the same whatever the order of the updates.
func (t *Trie) TryUpdateBatch(hexKeys, values [][]byte, workers int) error {
	if workers > 1 && len(hexKeys) >= MinParallelBatch {
		if ok, err := t.tryUpdateBatchParallel(hexKeys, values, workers); ok || err != nil {
			return err
		}
	}
	for i := range hexKeys {
		if err := t.TryUpdateWithHexKey(hexKeys[i], values[i]); err != nil {
			return err
		}
	}
	return nil
}

// tryUpdateBatchParallel updates the subtries of a full root node in
// parallel. It returns false, leaving the trie as it was, if the root is not
// a full node or keeps fewer than two children, which an update in order
// reduces.
func (t *Trie) tryUpdateBatchParallel(hexKeys, values [][]byte, workers int) (bool, error) {
	root, err := t.resolve(t.root, nil)
	if err != nil {
		return false, err
	}
	full, ok := root.(*fullNode)
	if !ok {
		return false, nil
	}
	var groups [16][]int
	for i, k := range hexKeys {
		if len(k) < 2 || k[0] >= 16 {
			return false, nil
		}
		groups[k[0]] = append(groups[k[0]], i)
	}

	type result struct {
		dirty bool
		child node
		marks map[common.ExtHash]uint64
		err   error
	}
	var (
		results [16]result
		wg      sync.WaitGroup
		next    = make(chan int, 16)
	)
	for nibble := range groups {
		if len(groups[nibble]) > 0 {
			next <- nibble
		}
	}
	close(next)
	for range min(workers, 16) {
		wg.Go(func() {
			for nibble := range next {
				sub := &Trie{TrieOpts: t.TrieOpts, db: t.db, pruning: t.pruning, storage: t.storage, pruningMarksCache: make(map[common.ExtHash]uint64)}
				r := &results[nibble]
				r.child = full.Children[nibble]
				for _, i := range groups[nibble] {
					var (
						dirty  bool
						prefix = []byte{byte(nibble)}
					)
					if len(values[i]) != 0 {
						dirty, r.child, r.err = sub.insert(r.child, prefix, hexKeys[i][1:], valueNode(values[i]))
					} else {
						dirty, r.child, r.err = sub.delete(r.child, prefix, hexKeys[i][1:])
					}
					if r.err != nil {
						return
					}
					r.dirty = r.dirty || dirty
				}
				r.marks = sub.pruningMarksCache
			}
		})
	}
	wg.Wait()

	n := full.copy()
	dirty, children := false, 0
	for nibble := range results {
		r := &results[nibble]
		if r.err != nil {
			return false, r.err
		}
		if r.dirty {
			dirty = true
			n.Children[nibble] = r.child
		}
	}
	for _, c := range &n.Children {
		if c != nil {
			children++
		}
	}
	if children < 2 {
		return false, nil
	}
	if !dirty {
		return true, nil
	}
	t.markPrunableNode(full)
	for nibble := range results {
		for hash, number := range results[nibble].marks {
			t.pruningMarksCache[hash] = number
		}
	}
	n.flags = t.newFlag()
	t.root = n
	return true, nil
}

// TryUpdateBatch is TryUpdateWithKeys for every key in order, with an empty
// value deleting the key, see Trie.TryUpdateBatch.
func (t *SecureTrie) TryUpdateBatch(keys, hashKeys, hexKeys, values [][]byte, workers int) error {
	if err := t.trie.TryUpdateBatch(hexKeys, values, workers); err != nil {
		return err
	}
	cache := t.getSecKeyCache()
	for i := range keys {
		if len(values[i]) != 0 {
			cache[string(hashKeys[i])] = common.CopyBytes(keys[i])
		} else {
			delete(cache, string(hashKeys[i]))
		}
	}
	return nil
}
