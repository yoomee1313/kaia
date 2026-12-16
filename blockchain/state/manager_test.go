// Copyright 2025 The Kaia Authors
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
	"testing"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestManager_SetUpPruning tests that the live pruning is enabled only on a
// chain that has not advanced, and stays enabled regardless of the config.
func TestManager_SetUpPruning(t *testing.T) {
	db := database.NewMemoryDBManager()

	m := NewManager(db, ManagerConfig{LivePruning: true, LivePruningRetention: 1})
	assert.Error(t, m.SetUpPruning(1))
	assert.False(t, m.trieDB.LivePruning())

	assert.NoError(t, m.SetUpPruning(0))
	assert.True(t, m.trieDB.LivePruning())

	m = NewManager(db, ManagerConfig{LivePruningRetention: 1})
	assert.NoError(t, m.SetUpPruning(1))
	assert.True(t, m.trieDB.LivePruning())

	m = NewManager(db, ManagerConfig{})
	assert.NoError(t, m.SetUpPruning(1))
	assert.False(t, m.trieDB.LivePruning(), "zero retention")
}

// TestManager_TrieNodesByPath checks that the trie nodes of a state are served
// by path without a snapshot of the state.
func TestManager_TrieNodesByPath(t *testing.T) {
	m := NewManager(database.NewMemoryDBManager(), ManagerConfig{})
	sdb, err := m.StateAt(&types.Header{Number: common.Big0})
	require.NoError(t, err)
	addr := common.HexToAddress("0x1234")
	sdb.CreateSmartContractAccount(addr, params.CodeFormatEVM, params.Rules{})
	sdb.SetState(addr, common.HexToHash("0x1"), common.HexToHash("0x2"))
	root, err := sdb.Commit(false)
	require.NoError(t, err)
	require.NoError(t, m.FlushState(root, 0))

	rootPath := []byte{0} // the compact encoding of the empty path
	nodes, err := m.TrieNodesByPath(root, [][][]byte{
		{rootPath},
		{crypto.Keccak256(addr.Bytes()), rootPath},
	}, func(uint64, int) bool { return false })
	require.NoError(t, err)
	require.Len(t, nodes, 2)
	assert.Equal(t, root, crypto.Keccak256Hash(nodes[0]))

	_, err = m.TrieNodesByPath(root, [][][]byte{{}}, func(uint64, int) bool { return false })
	assert.ErrorIs(t, err, ErrEmptyPathSet)
}
