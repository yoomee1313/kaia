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
	"bytes"
	"io"
	"math/big"
	"testing"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/consensus/faker"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newFreezerChain(t *testing.T) (database.DBManager, *BlockChain, *types.Block) {
	return newFreezerChainAt(t, t.TempDir())
}

func openFreezerDB(t *testing.T, dir string) database.DBManager {
	dbm := database.NewDBManager(&database.DBConfig{Dir: dir, DBType: database.LevelDB, NumStateTrieShards: 1})
	require.NoError(t, OpenFreezer(dbm, FreezerConfig{Enable: true, Threshold: 5}))
	return dbm
}

func newFreezerChainAt(t *testing.T, dir string) (database.DBManager, *BlockChain, *types.Block) {
	dbm := openFreezerDB(t, dir)
	genesis := new(Genesis).MustCommit(dbm)
	chain, err := NewBlockChain(dbm, nil, params.TestChainConfig, faker.NewFullFaker(), vm.Config{})
	require.NoError(t, err)
	return dbm, chain, genesis
}

// importBlocks inserts the RLP stream like utils.ImportChain does: the genesis
// is skipped, and so are blocks the chain already has (with state from the
// head on).
func importBlocks(t *testing.T, chain *BlockChain, r io.Reader) int {
	var missing types.Blocks
	stream := rlp.NewStream(r, 0)
	for {
		var b types.Block
		if err := stream.Decode(&b); err == io.EOF {
			break
		} else {
			require.NoError(t, err)
		}
		if b.NumberU64() == 0 {
			continue
		}
		if b.NumberU64() < chain.CurrentBlock().NumberU64() && chain.HasBlock(b.Hash(), b.NumberU64()) ||
			chain.HasBlockAndState(b.Hash(), b.NumberU64()) {
			continue
		}
		missing = append(missing, &b)
	}
	if len(missing) > 0 {
		_, err := chain.InsertChain(missing)
		require.NoError(t, err)
	}
	return len(missing)
}

// TestFreezer_ExportImport exports a chain whose old blocks are frozen and
// imports it into a new node and back into the same node.
func TestFreezer_ExportImport(t *testing.T) {
	const numBlocks = 20

	srcDB, src, genesis := newFreezerChain(t)
	defer srcDB.Close()
	defer src.Stop()
	blocks, _ := GenerateChain(params.TestChainConfig, genesis, faker.NewFaker(), srcDB, numBlocks, func(int, *BlockGen) {})
	_, err := src.InsertChain(blocks)
	require.NoError(t, err)
	require.NoError(t, TriggerFreeze(srcDB))
	require.Equal(t, uint64(numBlocks+1-5), FrozenBlocks(srcDB))

	var exported bytes.Buffer
	require.NoError(t, src.Export(&exported))

	// A new node imports every block, and freezes them later.
	dstDB, dst, _ := newFreezerChain(t)
	defer dstDB.Close()
	defer dst.Stop()
	assert.Equal(t, numBlocks, importBlocks(t, dst, bytes.NewReader(exported.Bytes())))
	assert.Equal(t, uint64(numBlocks), dst.CurrentBlock().NumberU64())
	require.NoError(t, TriggerFreeze(dstDB))
	assert.Equal(t, FrozenBlocks(srcDB), FrozenBlocks(dstDB))
	for _, b := range blocks {
		assert.Equal(t, b.Hash(), dst.GetBlockByNumber(b.NumberU64()).Hash())
	}

	// The source node finds the frozen blocks and has nothing to import.
	assert.Equal(t, 0, importBlocks(t, src, bytes.NewReader(exported.Bytes())))
}

// TestFreezer_SetHead rewinds a chain below its frozen blocks, builds a fork on
// the new head, freezes it and reopens the database.
func TestFreezer_SetHead(t *testing.T) {
	const (
		numBlocks = 20
		head      = 8
	)
	dir := t.TempDir()
	dbm, chain, genesis := newFreezerChainAt(t, dir)
	blocks, _ := GenerateChain(params.TestChainConfig, genesis, faker.NewFaker(), dbm, numBlocks, func(int, *BlockGen) {})
	_, err := chain.InsertChain(blocks)
	require.NoError(t, err)
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(numBlocks+1-5), FrozenBlocks(dbm))

	require.NoError(t, chain.SetHead(head))
	assert.Equal(t, uint64(head), chain.CurrentBlock().NumberU64())
	assert.Equal(t, uint64(head+1), FrozenBlocks(dbm))
	for _, b := range blocks[:head] {
		assert.Equal(t, b.Hash(), chain.GetBlockByNumber(b.NumberU64()).Hash(), "block %d", b.NumberU64())
	}
	for _, b := range blocks[head:] {
		assert.Nil(t, chain.GetBlockByNumber(b.NumberU64()), "block %d", b.NumberU64())
		assert.False(t, chain.HasBlock(b.Hash(), b.NumberU64()), "block %d", b.NumberU64())
	}

	// A fork on the new head is inserted and frozen in place of the old blocks.
	fork, _ := GenerateChain(params.TestChainConfig, blocks[head-1], faker.NewFaker(), dbm, numBlocks, func(_ int, b *BlockGen) {
		b.SetExtra([]byte("fork"))
	})
	_, err = chain.InsertChain(fork)
	require.NoError(t, err)
	require.NoError(t, TriggerFreeze(dbm))
	require.Equal(t, uint64(head+numBlocks+1-5), FrozenBlocks(dbm))
	for _, b := range fork {
		assert.Equal(t, b.Hash(), chain.GetBlockByNumber(b.NumberU64()).Hash(), "fork block %d", b.NumberU64())
	}
	chain.Stop()
	dbm.Close()

	// The rewound and refrozen chain opens again.
	dbm = openFreezerDB(t, dir)
	defer dbm.Close()
	chain, err = NewBlockChain(dbm, nil, params.TestChainConfig, faker.NewFullFaker(), vm.Config{})
	require.NoError(t, err)
	defer chain.Stop()
	assert.Equal(t, uint64(head+numBlocks+1-5), FrozenBlocks(dbm))
	assert.Equal(t, fork[len(fork)-1].Hash(), chain.CurrentBlock().Hash())
	for _, b := range append(blocks[:head], fork...) {
		assert.Equal(t, b.Hash(), NewChainDB(dbm).ReadCanonicalHash(b.NumberU64()), "block %d", b.NumberU64())
	}
}

// TestFreezer_FastSync checks that a fast sync writes the blocks that are more
// than the threshold below the head header straight into the freezer. The
// blocks it wrote to the key-value store while the header chain was not far
// enough ahead are frozen first.
func TestFreezer_FastSync(t *testing.T) {
	const numBlocks = 40 // threshold 5

	var (
		key, _  = crypto.HexToECDSA("b71c71a67e1177ad4e901695e1b4b9ee17ae16c6668d313eac2f96dbcda3f291")
		address = crypto.PubkeyToAddress(key.PublicKey)
		gspec   = &Genesis{
			Config: params.TestChainConfig,
			Alloc:  GenesisAlloc{address: {Balance: big.NewInt(1000000000)}},
		}
		gendb   = database.NewMemoryDBManager()
		genesis = gspec.MustCommit(gendb)
		signer  = types.LatestSignerForChainID(gspec.Config.ChainID)
	)
	blocks, receipts := GenerateChain(gspec.Config, genesis, faker.NewFaker(), gendb, numBlocks, func(i int, block *BlockGen) {
		tx, err := types.SignTx(types.NewTransaction(block.TxNonce(address), common.Address{0x01}, big.NewInt(1000), params.TxGas, nil, nil), signer, key)
		require.NoError(t, err)
		block.AddTx(tx)
	})
	headers := make([]*types.Header, len(blocks))
	for i, block := range blocks {
		headers[i] = block.Header()
	}

	dir := t.TempDir()
	dbm := openFreezerDB(t, dir)
	gspec.MustCommit(dbm)
	chain, err := NewBlockChain(dbm, nil, gspec.Config, faker.NewFaker(), vm.Config{})
	require.NoError(t, err)

	// Head header 20: blocks [1, 15] go to the freezer, [16, 20] to the
	// key-value store.
	_, err = chain.InsertHeaderChain(headers[:20], 1)
	require.NoError(t, err)
	_, err = chain.InsertReceiptChain(blocks[:20], receipts[:20])
	require.NoError(t, err)
	assert.Equal(t, uint64(16), FrozenBlocks(dbm))

	// Head header 40: [16, 20] are moved from the key-value store, [21, 35]
	// go to the freezer, [36, 40] to the key-value store.
	_, err = chain.InsertHeaderChain(headers[20:], 1)
	require.NoError(t, err)
	_, err = chain.InsertReceiptChain(blocks[20:], receipts[20:])
	require.NoError(t, err)
	assert.Equal(t, uint64(36), FrozenBlocks(dbm))
	assert.Equal(t, uint64(numBlocks), chain.CurrentFastBlock().NumberU64())

	check := func(dbm database.DBManager) {
		for i, block := range blocks {
			hash, number := block.Hash(), block.NumberU64()
			assert.Equal(t, hash, NewChainDB(dbm).ReadCanonicalHash(number), "canonical hash %d", number)
			if b := NewChainDB(dbm).readBlock(hash, number); assert.NotNil(t, b, "block %d", number) {
				assert.Equal(t, hash, b.Hash(), "block %d", number)
			}
			got := NewChainDB(dbm).readReceipts(hash, number)
			assert.Equal(t, types.DeriveReceiptsRoot(receipts[i], block.Number()), types.DeriveReceiptsRoot(got, block.Number()), "receipts %d", number)
			txHash := block.Transactions()[0].Hash()
			receipt, blockHash, _, _ := NewChainDB(dbm).readReceipt(txHash)
			if assert.NotNil(t, receipt, "receipt of block %d", number) {
				assert.Equal(t, hash, blockHash)
				assert.Equal(t, txHash, receipt.TxHash)
			}
		}
	}
	check(dbm)
	chain.Stop()
	dbm.Close()

	dbm = openFreezerDB(t, dir)
	defer dbm.Close()
	assert.Equal(t, uint64(36), FrozenBlocks(dbm))
	check(dbm)
}
