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

package state

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/statedb"
)

// TrieUpdateWorkers is the number of goroutines that update a trie when many
// of its keys change at once, see statedb.Trie.TryUpdateBatch.
var TrieUpdateWorkers = min(runtime.GOMAXPROCS(0), 16)

// batchTrie is a trie whose keys can be updated in parallel.
type batchTrie interface {
	TryUpdateBatch(keys, hashKeys, hexKeys, values [][]byte, workers int) error
}

// accountBatch holds the account trie updates of a Finalise that changes many
// accounts, to apply them at once.
type accountBatch struct {
	trie    batchTrie
	updates []*stateObject
	deletes []*stateObject
}

// newAccountBatch returns a batch for a Finalise of n accounts, or nil if they
// are too few or the trie updates one key at a time.
func (s *StateDB) newAccountBatch(n int) *accountBatch {
	if TrieUpdateWorkers < 2 || n < statedb.MinParallelBatch || s.ReadOnly() {
		return nil
	}
	tr, ok := s.trie.(batchTrie)
	if !ok {
		return nil
	}
	return &accountBatch{trie: tr}
}

// apply encodes the accounts of the batch in parallel and updates the account
// trie with them, as updateStateObject and deleteStateObject do.
func (b *accountBatch) apply(s *StateDB) {
	if EnabledExpensive {
		defer func(start time.Time) { s.AccountUpdates += time.Since(start) }(time.Now())
	}
	objs := append(b.updates, b.deletes...)
	keys := make([][]byte, len(objs))
	hashKeys := make([][]byte, len(objs))
	hexKeys := make([][]byte, len(objs))
	values := make([][]byte, len(objs))
	var (
		wg   sync.WaitGroup
		next atomic.Int64
	)
	for range TrieUpdateWorkers {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < len(objs); i = int(next.Add(1) - 1) {
				so := objs[i]
				addr := so.Address()
				keys[i] = addr[:]
				if i >= len(b.updates) {
					hashKeys[i], hexKeys[i] = statedb.GetHashAndHexKey(addr[:])
					continue
				}
				if data := so.encoded.Load(); data != nil {
					enc := data.(*encodedData)
					if enc.err != nil {
						panic(fmt.Errorf("can't encode object at %x: %v", addr[:], enc.err))
					}
					hashKeys[i], hexKeys[i], values[i] = enc.trieHashKey, enc.trieHexKey, enc.data
					so.encoded = atomic.Value{}
					continue
				}
				data, err := rlp.EncodeToBytes(so)
				if err != nil {
					panic(fmt.Errorf("can't encode object at %x: %v", addr[:], err))
				}
				hashKeys[i], hexKeys[i] = statedb.GetHashAndHexKey(addr[:])
				values[i] = data
			}
		})
	}
	wg.Wait()
	for i, so := range b.updates {
		s.snap.updateAccount(so.addrHash, values[i])
	}
	s.setError(b.trie.TryUpdateBatch(keys, hashKeys, hexKeys, values, TrieUpdateWorkers))
}
