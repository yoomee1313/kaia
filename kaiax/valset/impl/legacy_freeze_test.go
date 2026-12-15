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
package impl

import (
	"encoding/binary"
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

// TestDeleteFrozenIstanbulSnapshots checks that the istanbul snapshots of the
// frozen blocks, and of unknown blocks, are deleted once the votes of every
// block are scanned, and those of blocks not frozen are kept.
func TestDeleteFrozenIstanbulSnapshots(t *testing.T) {
	db := database.NewDBManager(&database.DBConfig{Dir: t.TempDir(), DBType: database.LevelDB, NumStateTrieShards: 1})
	defer db.Close()
	require.NoError(t, blockchain.OpenFreezer(db, blockchain.FreezerConfig{Enable: true, Threshold: 2}))
	genesis := new(blockchain.Genesis).MustCommit(db)
	chain, err := blockchain.NewBlockChain(db, nil, params.TestChainConfig, faker.NewFullFaker(), vm.Config{})
	require.NoError(t, err)
	defer chain.Stop()
	blocks, _ := blockchain.GenerateChain(params.TestChainConfig, genesis, faker.NewFaker(), db, 13, func(int, *blockchain.BlockGen) {})
	_, err = chain.InsertChain(blocks)
	require.NoError(t, err)
	require.NoError(t, blockchain.TriggerFreeze(db))
	require.Equal(t, uint64(12), blockchain.FrozenBlocks(db)) // blocks 0-11 are frozen

	unknown := common.Hash{0xee}
	snapshots := db.Table(database.IstanbulSnapshots)
	for _, hash := range []common.Hash{genesis.Hash(), blocks[7].Hash(), blocks[11].Hash(), unknown} {
		require.NoError(t, snapshots.Put(istanbulSnapshotKey(hash), []byte{1}))
	}
	has := func(hash common.Hash) bool { ok, _ := snapshots.Has(istanbulSnapshotKey(hash)); return ok }
	v := &ValsetModule{InitOpts: InitOpts{ChainKv: db, Chain: chain}}

	// Nothing is deleted before the votes are scanned.
	assert.True(t, v.deleteFrozenIstanbulSnapshots())
	assert.True(t, has(genesis.Hash()))

	var zero [8]byte
	binary.BigEndian.PutUint64(zero[:], 0)
	require.NoError(t, db.Table(database.LowestScannedValidatorVoteNum).Put(nil, zero[:]))
	assert.True(t, v.deleteFrozenIstanbulSnapshots(), "the snapshot of block 12 is left")
	assert.False(t, has(genesis.Hash()))
	assert.False(t, has(blocks[7].Hash()))
	assert.False(t, has(unknown))
	assert.True(t, has(blocks[11].Hash()))

	require.NoError(t, snapshots.Delete(istanbulSnapshotKey(blocks[11].Hash())))
	assert.False(t, v.deleteFrozenIstanbulSnapshots(), "done")
}
