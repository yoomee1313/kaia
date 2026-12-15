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
	"testing"

	"github.com/kaiachain/kaia/blockchain"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/consensus/faker"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newFrozenBloomChain makes a chain of n blocks after the genesis on a
// database whose freezer keeps the last threshold blocks.
func newFrozenBloomChain(t *testing.T, n int, threshold uint64) (database.DBManager, *blockchain.BlockChain, []common.Hash) {
	db := database.NewDBManager(&database.DBConfig{Dir: t.TempDir(), DBType: database.LevelDB, NumStateTrieShards: 1})
	t.Cleanup(db.Close)
	require.NoError(t, blockchain.OpenFreezer(db, blockchain.FreezerConfig{Enable: true, Threshold: threshold}))
	genesis := new(blockchain.Genesis).MustCommit(db)
	chain, err := blockchain.NewBlockChain(db, nil, params.TestChainConfig, faker.NewFullFaker(), vm.Config{})
	require.NoError(t, err)
	t.Cleanup(chain.Stop)
	blocks, _ := blockchain.GenerateChain(params.TestChainConfig, genesis, faker.NewFaker(), db, n, func(int, *blockchain.BlockGen) {})
	_, err = chain.InsertChain(blocks)
	require.NoError(t, err)
	hashes := []common.Hash{genesis.Hash()}
	for _, b := range blocks {
		hashes = append(hashes, b.Hash())
	}
	return db, chain, hashes
}

func writeBloomSection(t *testing.T, db database.Tables, section uint64, head common.Hash) {
	batch := db.Table(database.BloomBits).NewBatch()
	for bit := uint(0); bit < 3; bit++ {
		require.NoError(t, batch.Put(bloomBitsKey(bit, section, head), []byte{byte(section), byte(bit)}))
	}
	require.NoError(t, batch.Write())
}

func hasBloomBits(db database.Tables, key []byte) bool {
	ok, _ := db.Table(database.BloomBits).Has(key)
	return ok
}

// TestFrozenBloomBits checks that the bloom bits of frozen sections are
// rewritten without the section head hash, that sections are read under
// either key, and that a rewind into the freezer drops the rewritten bits of
// the sections no longer frozen.
func TestFrozenBloomBits(t *testing.T) {
	defer func(n uint64) { bloomBitsSection = n }(bloomBitsSection)
	bloomBitsSection = 4
	db, chain, hashes := newFrozenBloomChain(t, 13, 2) // blocks 0-11 are frozen: sections 0-2
	head := func(section uint64) common.Hash { return hashes[(section+1)*4-1] }
	stale := common.Hash{0xff}

	writeBloomSection(t, db, 0, head(0))
	writeBloomSection(t, db, 1, head(1))
	writeBloomSection(t, db, 1, stale)
	writeBloomSection(t, db, 3, common.Hash{0x3})
	require.NoError(t, blockchain.TriggerFreeze(db))
	require.Equal(t, uint64(12), blockchain.FrozenBlocks(db))

	// Section 2 is not indexed yet, so the rewrite stops there.
	for shortenFrozenBloomBits(db, frozenBloomBatchSections) {
	}
	assert.Equal(t, uint64(2), frozenBloomSections(db))
	for section := uint64(0); section < 2; section++ {
		for bit := uint(0); bit < 3; bit++ {
			assert.False(t, hasBloomBits(db, bloomBitsKey(bit, section, head(section))))
			assert.True(t, hasBloomBits(db, bloomBitsShortKey(bit, section)))
			data, err := readBloomBits(db, bit, section, head(section))
			require.NoError(t, err)
			assert.Equal(t, []byte{byte(section), byte(bit)}, data)
		}
	}
	assert.False(t, hasBloomBits(db, bloomBitsKey(0, 1, stale)), "a rewound section is deleted")

	writeBloomSection(t, db, 2, head(2))
	for shortenFrozenBloomBits(db, frozenBloomBatchSections) {
	}
	assert.Equal(t, uint64(3), frozenBloomSections(db))
	assert.True(t, hasBloomBits(db, bloomBitsShortKey(1, 2)))
	// Section 3 is not frozen and keeps the hash.
	assert.True(t, hasBloomBits(db, bloomBitsKey(1, 3, common.Hash{0x3})))
	assert.False(t, hasBloomBits(db, bloomBitsShortKey(1, 3)))
	data, err := readBloomBits(db, 1, 3, common.Hash{0x3})
	require.NoError(t, err)
	assert.Equal(t, []byte{3, 1}, data)

	// A rewind to block 5 keeps section 0 frozen.
	require.NoError(t, chain.SetHead(5))
	require.Equal(t, uint64(6), blockchain.FrozenBlocks(db))
	unfreezeBloomBits(db)
	assert.Equal(t, uint64(1), frozenBloomSections(db))
	assert.True(t, hasBloomBits(db, bloomBitsShortKey(0, 0)))
	for section := uint64(1); section < 3; section++ {
		assert.False(t, hasBloomBits(db, bloomBitsShortKey(0, section)), "section %d", section)
	}
}

// TestRestoreBloomSectionHeads checks that the short keys get their section
// heads back once the blocks are unfrozen.
func TestRestoreBloomSectionHeads(t *testing.T) {
	defer func(n uint64) { bloomBitsSection = n }(bloomBitsSection)
	bloomBitsSection = 2
	db, _, hashes := newFrozenBloomChain(t, 10, 2)
	for section := uint64(0); section < 4; section++ {
		writeBloomSection(t, db, section, hashes[(section+1)*2-1])
	}
	require.NoError(t, blockchain.TriggerFreeze(db))
	for shortenFrozenBloomBits(db, frozenBloomBatchSections) {
	}
	require.Equal(t, uint64(4), frozenBloomSections(db))
	require.Error(t, RestoreBloomSectionHeads(db), "not while frozen")

	require.NoError(t, blockchain.Unfreeze(db, nil))
	require.NoError(t, RestoreBloomSectionHeads(db))
	assert.Equal(t, uint64(0), frozenBloomSections(db))
	for section := uint64(0); section < 4; section++ {
		bits, err := readBloomBits(db, 0, section, hashes[(section+1)*2-1])
		require.NoError(t, err, "bloom bits of section %d", section)
		assert.Equal(t, []byte{byte(section), 0}, bits)
	}
}
