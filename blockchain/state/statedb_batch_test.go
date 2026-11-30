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
	"math/big"
	"math/rand"
	"testing"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/statedb"
	"github.com/stretchr/testify/require"
)

// TestFinaliseBatch checks that a Finalise of many accounts and slots, whose
// trie updates run in parallel, gives the root of updating them in order:
// changed, new, emptied and self-destructed accounts, and written and cleared
// slots of contracts.
func TestFinaliseBatch(t *testing.T) {
	defer func(w, n int) { TrieUpdateWorkers, statedb.MinParallelBatch = w, n }(TrieUpdateWorkers, statedb.MinParallelBatch)
	statedb.MinParallelBatch = 8

	addr := func(i int) common.Address { return common.BigToAddress(big.NewInt(int64(1000 + i))) }
	slot := func(i int) common.Hash { return common.BigToHash(big.NewInt(int64(i))) }
	db := NewDatabase(database.NewMemoryDBManager())
	base, err := New(common.Hash{}, db, nil, nil)
	require.NoError(t, err)
	for i := range 500 {
		base.AddBalance(addr(i), big.NewInt(int64(i+1)))
	}
	for i := 500; i < 510; i++ {
		base.CreateSmartContractAccount(addr(i), params.CodeFormatEVM, params.Rules{})
		base.SetNonce(addr(i), 1)
		for j := range 300 {
			base.SetState(addr(i), slot(j), common.BigToHash(big.NewInt(int64(j+1))))
		}
	}
	root, err := base.Commit(true)
	require.NoError(t, err)

	run := func(workers int, seed int64, setStorageRoot bool) common.Hash {
		TrieUpdateWorkers = workers
		rng := rand.New(rand.NewSource(seed))
		s, err := New(root, db, nil, nil)
		require.NoError(t, err)
		for range 400 {
			a := addr(rng.Intn(520))
			switch r := rng.Intn(10); {
			case r < 5:
				s.AddBalance(a, big.NewInt(int64(rng.Intn(100))))
			case r < 7:
				s.SetBalance(a, common.Big0)
			case r < 8:
				s.SelfDestruct(a)
			default:
				c := addr(500 + rng.Intn(10))
				for range 50 {
					s.SetState(c, slot(rng.Intn(400)), common.BigToHash(big.NewInt(int64(rng.Intn(3)))))
				}
			}
		}
		s.Finalise(true, setStorageRoot)
		return s.IntermediateRoot(true)
	}
	for seed := range int64(10) {
		for _, setStorageRoot := range []bool{false, true} {
			name := fmt.Sprintf("seed=%d/setStorageRoot=%v", seed, setStorageRoot)
			require.Equal(t, run(1, seed, setStorageRoot), run(8, seed, setStorageRoot), name)
		}
	}
}
