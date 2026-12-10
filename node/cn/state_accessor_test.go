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
package cn

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/kaiachain/kaia/blockchain"
	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/consensus/faker"
	"github.com/kaiachain/kaia/crypto"
	stakingmock "github.com/kaiachain/kaia/kaiax/staking/mock"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/statedb"
	"github.com/stretchr/testify/assert"
)

func signTransfer(t *testing.T, key *ecdsa.PrivateKey, nonce uint64, signer types.Signer) *types.Transaction {
	tx, err := types.SignTx(types.NewTransaction(nonce, common.HexToAddress("0x1234"), big.NewInt(1), params.TxGas, big.NewInt(25*params.Gkei), nil), signer, key)
	assert.NoError(t, err)
	return tx
}

// newStateAccessorTestCN returns a CN on a non-archive chain of two blocks, each
// with one transfer from key. Only the genesis state is on disk, and the chain
// keeps the states of its last two blocks in memory. advance adds three more
// blocks, so that the chain drops its own reference to the states of the first
// three, and returns the root of the third, the last one dropped.
func newStateAccessorTestCN(t *testing.T, key *ecdsa.PrivateKey) (*CN, *blockchain.BlockChain, func() common.Hash) {
	config := params.TestChainConfig
	signer := types.LatestSignerForChainID(config.ChainID)
	gspec := &blockchain.Genesis{Config: config, Alloc: blockchain.GenesisAlloc{
		crypto.PubkeyToAddress(key.PublicKey): {Balance: big.NewInt(params.KAIA)},
	}}
	db, gendb := database.NewMemoryDBManager(), database.NewMemoryDBManager()
	genesis := gspec.MustCommit(db)
	gspec.MustCommit(gendb)
	blocks, _ := blockchain.GenerateChain(config, genesis, faker.NewFaker(), gendb, 5, func(i int, b *blockchain.BlockGen) {
		b.AddTx(signTransfer(t, key, uint64(i), signer))
	})
	chain, trieDB, err := newTestBlockChain(db, statedb.RetentionConfig{
		CacheSize:     512,
		BlockInterval: blockchain.DefaultBlockInterval,
		TriesInMemory: 2,
	}, config, faker.NewFaker())
	assert.NoError(t, err)
	_, err = chain.InsertChain(blocks[:2])
	assert.NoError(t, err)
	advance := func() common.Hash {
		_, err := chain.InsertChain(blocks[2:])
		assert.NoError(t, err)
		return blocks[2].Root()
	}
	return &CN{blockchain: chain, chainDB: db, trieDB: trieDB, chainConfig: config, config: &Config{}}, chain, advance
}

// inMemory reports whether the state root is still held by the chain's trie
// database. The test chain writes no state to disk, so a root node found is in
// memory.
func inMemory(chain *blockchain.BlockChain, root common.Hash) bool {
	return chain.HasState(root)
}

// dropChainReferences makes the chain drop its own reference to the states of
// its first three blocks, and waits until its garbage collection has.
func dropChainReferences(t *testing.T, chain *blockchain.BlockChain, advance func() common.Hash) {
	last := advance()
	assert.Eventually(t, func() bool { return !inMemory(chain, last) }, 5*time.Second, 10*time.Millisecond, "the chain kept its reference")
}

// TestStateAtTransactionReleasesOnError checks that stateAtTransaction drops its
// reference to the parent state when it fails, so the state can still be
// garbage-collected.
func TestStateAtTransactionReleasesOnError(t *testing.T) {
	key, _ := crypto.GenerateKey()
	setup := func() (*CN, *blockchain.BlockChain, func() common.Hash) { return newStateAccessorTestCN(t, key) }
	// assertReleased checks that stateAtTransaction dropped exactly its own reference to root.
	assertReleased := func(t *testing.T, chain *blockchain.BlockChain, advance func() common.Hash, root common.Hash) {
		assert.True(t, inMemory(chain, root), "the chain's own reference was dropped too")
		dropChainReferences(t, chain, advance)
		assert.False(t, inMemory(chain, root), "the state is still referenced")
	}

	t.Run("tx index out of range", func(t *testing.T) {
		cn, chain, advance := setup()
		head := chain.CurrentBlock()
		_, _, _, _, _, err := cn.stateAtTransaction(context.Background(), head, 99, 0, nil, true, false)
		assert.Error(t, err)
		assertReleased(t, chain, advance, chain.GetBlockByHash(head.ParentHash()).Root())
	})
	t.Run("tx with a bad signature", func(t *testing.T) {
		cn, chain, advance := setup()
		head := chain.CurrentBlock()
		header := types.CopyHeader(head.Header())
		header.ParentHash = head.Hash()
		header.Number = new(big.Int).Add(head.Number(), common.Big1)
		block := types.NewBlock(header, types.Transactions{signTransfer(t, key, 2, types.LatestSignerForChainID(big.NewInt(9999)))}, nil)
		_, _, _, _, _, err := cn.stateAtTransaction(context.Background(), block, 0, 0, nil, true, false)
		assert.Error(t, err)
		assertReleased(t, chain, advance, head.Root())
	})
	t.Run("InitializeState failure", func(t *testing.T) {
		cn, chain, advance := setup()
		module := &failingInitModule{fail: true}
		chain.Processor().(*blockchain.StateProcessor).RegisterBlockStateModule(module)
		head := chain.CurrentBlock()
		_, _, _, _, _, err := cn.stateAtTransaction(context.Background(), head, 0, 0, nil, true, false)
		assert.Error(t, err)
		module.fail = false // let the chain advance
		assertReleased(t, chain, advance, chain.GetBlockByHash(head.ParentHash()).Root())
	})
}

// TestStateAtTransactionHandsOverOnSuccess checks that on success stateAtTransaction
// keeps its reference to the parent state until the caller releases it.
func TestStateAtTransactionHandsOverOnSuccess(t *testing.T) {
	key, _ := crypto.GenerateKey()
	// assertHandedOver checks that the caller's release drops the only reference left to root.
	assertHandedOver := func(t *testing.T, chain *blockchain.BlockChain, advance func() common.Hash, root common.Hash, release func()) {
		dropChainReferences(t, chain, advance)
		assert.True(t, inMemory(chain, root), "the state was released before the caller was done")
		release()
		assert.False(t, inMemory(chain, root), "the caller's release did not drop the reference")
	}

	t.Run("tx in the block", func(t *testing.T) {
		cn, chain, advance := newStateAccessorTestCN(t, key)
		head := chain.CurrentBlock()
		_, _, _, _, release, err := cn.stateAtTransaction(context.Background(), head, 0, 0, nil, true, false)
		if assert.NoError(t, err) {
			assertHandedOver(t, chain, advance, chain.GetBlockByHash(head.ParentHash()).Root(), release)
		}
	})
	t.Run("block without txs", func(t *testing.T) {
		cn, chain, advance := newStateAccessorTestCN(t, key)
		head := chain.CurrentBlock()
		header := types.CopyHeader(head.Header())
		header.ParentHash = head.Hash()
		header.Number = new(big.Int).Add(head.Number(), common.Big1)
		_, _, _, _, release, err := cn.stateAtTransaction(context.Background(), types.NewBlock(header, nil, nil), 0, 0, nil, true, false)
		if assert.NoError(t, err) {
			assertHandedOver(t, chain, advance, head.Root(), release)
		}
	})
}

// failingInitModule is a block state module whose InitializeState fails if fail.
type failingInitModule struct{ fail bool }

func (m *failingInitModule) InitializeState(*types.Header, *state.StateDB) error {
	if !m.fail {
		return nil
	}
	return errors.New("initialize state failed")
}

func (*failingInitModule) FinalizeState(*types.Header, *state.StateDB, []*types.Transaction, []*types.Receipt) error {
	return nil
}

// TestStateAtBlockMissingStateWithoutReexec checks that stateAtBlock returns
// an error for a state that is neither in the live database nor regenerated.
func TestStateAtBlockMissingStateWithoutReexec(t *testing.T) {
	key, _ := crypto.GenerateKey()
	cn, chain, advance := newStateAccessorTestCN(t, key)
	head := chain.CurrentBlock()
	dropChainReferences(t, chain, advance)
	assert.False(t, inMemory(chain, head.Root()))

	statedb, release, err := cn.stateAtBlock(context.Background(), head, 0, nil, true, false)
	assert.Error(t, err)
	assert.Nil(t, statedb)
	assert.Nil(t, release)
}

// TestStateAtBlockStopsRegenerationWhenCancelled checks that historical state
// regeneration stops before replaying the next block once ctx is done.
func TestStateAtBlockStopsRegenerationWhenCancelled(t *testing.T) {
	key, _ := crypto.GenerateKey()
	cn, chain, _ := newStateAccessorTestCN(t, key)
	// preloaded counts the blocks regeneration started, and onPreload runs at each start.
	var (
		preloaded int
		onPreload = func() {}
	)
	staking := stakingmock.NewMockStakingModule(gomock.NewController(t))
	staking.EXPECT().AllocPreloadRef().Return(uint64(1)).AnyTimes()
	staking.EXPECT().FreePreloadRef(gomock.Any()).AnyTimes()
	staking.EXPECT().PreloadFromState(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
		func(uint64, *types.Header, *state.StateDB) error { preloaded++; onPreload(); return nil }).AnyTimes()
	cn.stakingModule = staking
	head := chain.CurrentBlock()

	// The head state is not on disk, so it is regenerated from the genesis state.
	statedb, release, err := cn.stateAtBlock(context.Background(), head, 128, nil, false, false)
	assert.NoError(t, err)
	if assert.NotNil(t, statedb) {
		assert.Equal(t, head.Root(), statedb.IntermediateRoot(true))
		release()
	}

	// Cancel while the first block is being replayed.
	ctx, cancel := context.WithCancel(context.Background())
	preloaded, onPreload = 0, cancel
	_, _, err = cn.stateAtBlock(ctx, head, 128, nil, false, false)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 1, preloaded, "regeneration went on to the next block")
}
