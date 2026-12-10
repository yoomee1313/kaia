package cn

import (
	"github.com/kaiachain/kaia/blockchain"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/consensus"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/snapshot"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/statedb"
)

// newTestBlockChain returns a chain on a fresh db whose states are kept by
// retention, with a snapshot, in stores started here, and its trie database.
func newTestBlockChain(db database.DBManager, retention statedb.RetentionConfig, config *params.ChainConfig, sealer consensus.Sealer) (*blockchain.BlockChain, *statedb.Database, error) {
	trieDB := statedb.NewDatabase(db, &statedb.Config{Retention: retention})
	snaps := snapshot.New(db, trieDB, 512)
	chain, err := blockchain.NewBlockChainWithStores(db, trieDB, snaps, nil, config, sealer, vm.Config{})
	if err != nil {
		return nil, nil, err
	}
	head := chain.CurrentBlock()
	if err := trieDB.Start(head.NumberU64()); err != nil {
		return nil, nil, err
	}
	snaps.Open(head.Root(), head.NumberU64(), true)
	return chain, trieDB, nil
}
