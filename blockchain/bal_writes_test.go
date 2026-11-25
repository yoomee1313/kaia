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

package blockchain

import (
	"testing"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/rlp"
	"github.com/stretchr/testify/require"
)

// propagatedWrites returns the writes of list as a node propagates them,
// decoded as the node it reaches decodes them.
func propagatedWrites(t *testing.T, header *types.Header, list *types.BlockAccessList) *types.BlockAccessList {
	enc, err := list.Writes().Encode()
	require.NoError(t, err)
	require.Equal(t, *header.BlockAccessListHash, crypto.Keccak256Hash(enc))
	writes, err := types.DecodeBAL(enc)
	require.NoError(t, err)
	return writes
}

// TestInsertChainAccessListWrites checks that the Amber blocks given the
// writes of their lists, as propagated with them, are executed in parallel and
// inserted as executed in order, and that wrong writes fall back to in order.
func TestInsertChainAccessListWrites(t *testing.T) {
	env, chain, blocks, lists := amberParallelChain(t)
	config := chain.Config()

	imported := newImportChain(t, env)
	amber := 0
	for i, block := range blocks {
		if !config.IsAmberForkEnabled(block.Number()) {
			continue
		}
		amber++
		imported.ProvideAccessListWrites(block.Hash(), propagatedWrites(t, block.Header(), lists[i]))
	}
	require.Positive(t, amber)
	parallel, failed := parallelBlockCounter.Count(), parallelFailedCounter.Count()
	_, err := imported.InsertChain(blocks)
	require.NoError(t, err)
	require.Equal(t, int64(amber), parallelBlockCounter.Count()-parallel)
	require.Equal(t, failed, parallelFailedCounter.Count())
	require.Equal(t, blocks[len(blocks)-1].Hash(), imported.CurrentBlock().Hash())
	for i, block := range blocks {
		gotReceipts, err := rlp.EncodeToBytes(imported.GetReceiptsByBlockHash(block.Hash()))
		require.NoError(t, err)
		wantReceipts, err := rlp.EncodeToBytes(chain.GetReceiptsByBlockHash(block.Hash()))
		require.NoError(t, err)
		require.Equal(t, wantReceipts, gotReceipts, "block %d", i+1)
	}

	// A wrong write runs the block in order, which inserts it.
	last := len(blocks) - 1
	writes := propagatedWrites(t, blocks[last].Header(), lists[last])
	findAccess(t, writes, balStoreAddr).StorageChanges[0].Changes[0].NewValue[31] ^= 1
	imported = newImportChain(t, env)
	imported.ProvideAccessListWrites(blocks[last].Hash(), writes)
	parallel, failed = parallelBlockCounter.Count(), parallelFailedCounter.Count()
	_, err = imported.InsertChain(blocks)
	require.NoError(t, err)
	require.Equal(t, blocks[last].Hash(), imported.CurrentBlock().Hash())
	require.Equal(t, parallel, parallelBlockCounter.Count())
	require.Equal(t, failed+1, parallelFailedCounter.Count())
	require.False(t, imported.HasBadBlock(blocks[last].Hash()))
}

// TestRecentBALWrites checks that a node keeps the writes of the lists of the
// live Amber blocks it executed, which match their headers, to send them with
// the blocks.
func TestRecentBALWrites(t *testing.T) {
	env, chain, blocks, _ := amberParallelChain(t)
	config := chain.Config()

	imported := newImportChain(t, env)
	for _, block := range blocks {
		_, err := imported.InsertChain(types.Blocks{block})
		require.NoError(t, err)
		enc := imported.RecentBALWrites(block.Hash())
		if !config.IsAmberForkEnabled(block.Number()) {
			require.Nil(t, enc, "block %d", block.NumberU64())
			continue
		}
		require.NotNil(t, enc, "block %d", block.NumberU64())
		require.Equal(t, *block.Header().BlockAccessListHash, crypto.Keccak256Hash(enc), "block %d", block.NumberU64())
	}

	// Blocks inserted together, as a sync does, are not kept.
	batch := newImportChain(t, env)
	_, err := batch.InsertChain(blocks)
	require.NoError(t, err)
	for _, block := range blocks {
		require.Nil(t, batch.RecentBALWrites(block.Hash()), "block %d", block.NumberU64())
	}
}
