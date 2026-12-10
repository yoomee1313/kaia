// Modifications Copyright 2024 The Kaia Authors
// Modifications Copyright 2018 The klaytn Authors
// Copyright 2014 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.
//
// This file is derived from core/helper_test.go (2018/06/04).
// Modified and improved for the klaytn development.
// Modified and improved for the Kaia development.

package blockchain

import (
	"container/list"
	"math/big"
	"testing"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/consensus"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/event"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/snapshot"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/statedb"
	"github.com/stretchr/testify/require"
)

// Implement our EthTest Manager
type TestManager struct {
	// stateManager *StateManager
	eventMux *event.TypeMux

	db         database.Database
	txPool     *TxPool
	blockChain *BlockChain
	Blocks     []*types.Block
}

func (tm *TestManager) IsListening() bool {
	return false
}

func (tm *TestManager) IsMining() bool {
	return false
}

func (tm *TestManager) PeerCount() int {
	return 0
}

func (tm *TestManager) Peers() *list.List {
	return list.New()
}

func (tm *TestManager) BlockChain() *BlockChain {
	return tm.blockChain
}

func (tm *TestManager) TxPool() *TxPool {
	return tm.txPool
}

// func (tm *TestManager) StateManager() *StateManager {
// 	return tm.stateManager
// }

func (tm *TestManager) EventMux() *event.TypeMux {
	return tm.eventMux
}

// func (tm *TestManager) KeyManager() *crypto.KeyManager {
// 	return nil
// }

func (tm *TestManager) Db() database.Database {
	return tm.db
}

func NewTestManager() *TestManager {
	testManager := &TestManager{}
	testManager.eventMux = new(event.TypeMux)
	testManager.db = database.NewMemDB()
	// testManager.txPool = NewTxPool(testManager)
	// testManager.blockChain = NewBlockChain(testManager)
	// testManager.stateManager = NewStateManager(testManager)
	return testManager
}

// newTestBlockChain returns a chain owning a trie database that keeps the states
// by retention, and a snapshot if snapshotCacheSize is not zero.
func newTestBlockChain(db database.DBManager, retention statedb.RetentionConfig, snapshotCacheSize int, config *Config, chainConfig *params.ChainConfig, sealer consensus.Sealer, vmConfig vm.Config) (*BlockChain, error) {
	trieDB := statedb.NewDatabase(db, &statedb.Config{Retention: retention})
	var snaps *snapshot.Tree
	if snapshotCacheSize > 0 {
		snaps = snapshot.New(db, trieDB, snapshotCacheSize)
	}
	return newBlockChain(db, trieDB, snaps, true, config, chainConfig, sealer, vmConfig)
}

// newTransferGenesis returns a genesis and a function returning a generator of
// blocks with a transfer to its argument, so that every block has a state of its
// own.
func newTransferGenesis(t *testing.T) (*Genesis, func(to common.Address) func(int, *BlockGen)) {
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	from := crypto.PubkeyToAddress(key.PublicKey)
	signer := types.LatestSignerForChainID(params.TestChainConfig.ChainID)
	gspec := &Genesis{
		Config: params.TestChainConfig,
		Alloc:  GenesisAlloc{from: {Balance: big.NewInt(params.KAIA)}},
	}
	return gspec, func(to common.Address) func(int, *BlockGen) {
		return func(_ int, b *BlockGen) {
			tx, err := types.SignTx(types.NewTransaction(b.TxNonce(from), to, common.Big1, params.TxGas, common.Big1, nil), signer, key)
			require.NoError(t, err)
			b.AddTx(tx)
		}
	}
}
