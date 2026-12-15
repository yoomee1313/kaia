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
	"github.com/kaiachain/kaia/consensus/faker"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDeleteFrozenGovernance checks that the legacy governance entries of the
// frozen blocks are deleted once the governance blocks are indexed, those of
// blocks not frozen are kept, and the legacy index history goes with the last
// entry.
func TestDeleteFrozenGovernance(t *testing.T) {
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

	gov := func(num uint64) []byte { return binary.LittleEndian.AppendUint64(nil, num) }
	govs := db.Table(database.Governances)
	for _, num := range []uint64{0, 5, 13} {
		require.NoError(t, govs.Put(gov(num), []byte{1}))
	}
	require.NoError(t, db.Table(database.GovernanceIdxHistory).Put(nil, []byte("[0,5,13]")))
	has := func(id database.TableID, key []byte) bool { ok, _ := db.Table(id).Has(key); return ok }

	// Nothing is deleted before the governance blocks are indexed.
	assert.True(t, deleteFrozenGovernance(db))
	assert.True(t, has(database.Governances, gov(0)))

	WriteGovDataBlockNums(db, StoredUint64Array{})
	assert.True(t, deleteFrozenGovernance(db), "the entry of block 13 is left")
	assert.False(t, has(database.Governances, gov(0)))
	assert.False(t, has(database.Governances, gov(5)))
	assert.True(t, has(database.Governances, gov(13)))
	assert.True(t, has(database.GovernanceIdxHistory, nil))
	assert.True(t, has(database.GovDataBlockNums, nil), "the module keys are kept")

	require.NoError(t, govs.Delete(gov(13)))
	assert.False(t, deleteFrozenGovernance(db), "done")
	assert.False(t, has(database.GovernanceIdxHistory, nil))
}
