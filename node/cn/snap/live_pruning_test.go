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

package snap

import (
	"encoding/json"
	"math/big"
	"sync"
	"testing"
	"time"

	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/snapshot"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/statedb"
	"github.com/stretchr/testify/require"
)

// newTestState commits a state of 100 EOAs and 10 contracts through StateDB,
// and returns its trie database, its snapshot, its root and the account hashes of the contracts.
func newTestState(t *testing.T, livePruning bool) (*statedb.Database, *snapshot.Tree, common.Hash, []common.Hash) {
	dbm := database.NewMemoryDBManager()
	if livePruning {
		require.NoError(t, statedb.NewDatabase(dbm, nil).EnablePruning(0))
	}
	trieDB := statedb.NewDatabase(dbm, nil)
	stateDB, err := state.New(common.Hash{}, trieDB, nil, nil)
	require.NoError(t, err)

	for i := int64(1); i <= 100; i++ {
		stateDB.AddBalance(common.BigToAddress(big.NewInt(i)), big.NewInt(i))
	}
	var contracts []common.Hash
	for i := int64(1001); i <= 1010; i++ {
		addr := common.BigToAddress(big.NewInt(i))
		stateDB.CreateSmartContractAccount(addr, params.CodeFormatEVM, params.Rules{})
		require.NoError(t, stateDB.SetCode(addr, big.NewInt(i).Bytes()))
		for j := int64(1); j <= 100; j++ {
			stateDB.SetState(addr, common.BigToHash(big.NewInt(j)), common.BigToHash(big.NewInt(i*j)))
		}
		contracts = append(contracts, crypto.Keccak256Hash(addr[:]))
	}
	root, err := stateDB.Commit(false)
	require.NoError(t, err)
	require.NoError(t, trieDB.Commit(root, false, 0))

	snaps := snapshot.New(dbm, trieDB, 256)
	require.NoError(t, snaps.Load(root, false, true, false)) // generates the snapshot from the tries
	require.NoError(t, snaps.Verify(root))

	// Make sure that the stored storage roots are extended if and only if live pruning is enabled.
	for _, hash := range contracts {
		acc, err := snaps.Snapshot(root).Account(hash)
		require.NoError(t, err)
		require.Equal(t, livePruning, !account.GetProgramAccount(acc).GetStorageRootExt().IsZeroExtended())
	}
	return trieDB, snaps, root, contracts
}

// Tests that a node with live pruning serves the same bytes as a node without it.
func TestLivePruning_ServedData(t *testing.T) {
	plainDB, plainSnaps, root, contracts := newTestState(t, false)
	pruningDB, pruningSnaps, pruningRoot, _ := newTestState(t, true)
	require.Equal(t, root, pruningRoot)

	t.Run("AccountRange", func(t *testing.T) {
		serve := func(trieDB *statedb.Database, snaps *snapshot.Tree) ([]*AccountData, [][]byte) {
			return ServiceGetAccountRangeQuery(trieDB, snaps, &GetAccountRangePacket{Root: root, Limit: common.MaxHash, Bytes: softResponseLimit})
		}
		accounts, proofs := serve(plainDB, plainSnaps)
		require.Len(t, accounts, 110)
		pruningAccounts, pruningProofs := serve(pruningDB, pruningSnaps)
		require.Equal(t, accounts, pruningAccounts)
		require.Equal(t, proofs, pruningProofs)
	})
	t.Run("StorageRanges", func(t *testing.T) {
		serve := func(trieDB *statedb.Database, snaps *snapshot.Tree) ([][]*StorageData, [][]byte) {
			// A small limit makes the server attach the proofs.
			return ServiceGetStorageRangesQuery(trieDB, snaps, &GetStorageRangesPacket{Root: root, Accounts: contracts, Bytes: 1000})
		}
		slots, proofs := serve(plainDB, plainSnaps)
		require.NotEmpty(t, slots)
		require.NotEmpty(t, proofs)
		pruningSlots, pruningProofs := serve(pruningDB, pruningSnaps)
		require.Equal(t, slots, pruningSlots)
		require.Equal(t, proofs, pruningProofs)
	})
	t.Run("TrieNodes", func(t *testing.T) {
		paths := []TrieNodePathSet{{[]byte{}}} // root of the account trie
		for _, hash := range contracts {
			paths = append(paths, TrieNodePathSet{hash.Bytes(), []byte{}}) // root of the storage trie
		}
		serve := func(trieDB *statedb.Database, snaps *snapshot.Tree) [][]byte {
			nodes, err := ServiceGetTrieNodesQuery(trieDB, snaps, &GetTrieNodesPacket{Root: root, Paths: paths, Bytes: softResponseLimit}, time.Now())
			require.NoError(t, err)
			return nodes
		}
		nodes := serve(plainDB, plainSnaps)
		require.Len(t, nodes, len(paths))
		require.Equal(t, root, crypto.Keccak256Hash(nodes[0]))
		require.Equal(t, nodes, serve(pruningDB, pruningSnaps))
	})
}

// Tests that a syncer completes the state from a node with live pruning, both from scratch
// and in the healing phase alone, where every node of the account and storage tries is requested.
func TestLivePruning_Sync(t *testing.T) {
	for _, livePruning := range []bool{false, true} {
		trieDB, snaps, root, _ := newTestState(t, livePruning)
		for _, healOnly := range []bool{false, true} {
			name := map[bool]string{false: "Plain", true: "LivePruning"}[livePruning] +
				map[bool]string{false: "/Full", true: "/HealOnly"}[healOnly]
			t.Run(name, func(t *testing.T) {
				var (
					once   sync.Once
					cancel = make(chan struct{})
				)
				source := newTestPeer("source", t, func() { once.Do(func() { close(cancel) }) })
				serveFrom(source, trieDB, snaps)
				syncer := setupSyncer(source)
				if healOnly {
					status, err := json.Marshal(&SyncProgress{}) // no account task left
					require.NoError(t, err)
					writeSnapshotSyncStatus(syncer.db, status)
				}
				require.NoError(t, syncer.Sync(root, cancel))
				require.NotZero(t, source.nTrienodeRequests)
				verifyTrie(syncer.db, root, t)
			})
		}
	}
}

// serveFrom makes the peer answer with the server side of the protocol, and cancels the sync if
// the syncer rejects an answer.
func serveFrom(peer *testPeer, trieDB *statedb.Database, snaps *snapshot.Tree) {
	deliver := func(t *testPeer, err error) error {
		if err != nil {
			t.test.Errorf("Remote side rejected our delivery: %v", err)
			t.term()
		}
		return err
	}
	peer.accountRequestHandler = func(t *testPeer, id uint64, root, origin, limit common.Hash, bytes uint64) error {
		accounts, proofs := ServiceGetAccountRangeQuery(trieDB, snaps, &GetAccountRangePacket{ID: id, Root: root, Origin: origin, Limit: limit, Bytes: bytes})
		hashes, bodies := (&AccountRangePacket{ID: id, Accounts: accounts, Proof: proofs}).Unpack()
		return deliver(t, t.remote.OnAccounts(t, id, hashes, bodies, proofs))
	}
	peer.storageRequestHandler = func(t *testPeer, id uint64, root common.Hash, accounts []common.Hash, origin, limit []byte, bytes uint64) error {
		slots, proofs := ServiceGetStorageRangesQuery(trieDB, snaps, &GetStorageRangesPacket{ID: id, Root: root, Accounts: accounts, Origin: origin, Limit: limit, Bytes: bytes})
		hashes, bodies := (&StorageRangesPacket{ID: id, Slots: slots, Proof: proofs}).Unpack()
		return deliver(t, t.remote.OnStorage(t, id, hashes, bodies, proofs))
	}
	peer.codeRequestHandler = func(t *testPeer, id uint64, hashes []common.Hash, bytes uint64) error {
		return deliver(t, t.remote.OnByteCodes(t, id, ServiceGetByteCodesQuery(trieDB, &GetByteCodesPacket{ID: id, Hashes: hashes, Bytes: bytes})))
	}
	peer.trieRequestHandler = func(t *testPeer, id uint64, root common.Hash, paths []TrieNodePathSet, bytes uint64) error {
		nodes, err := ServiceGetTrieNodesQuery(trieDB, snaps, &GetTrieNodesPacket{ID: id, Root: root, Paths: paths, Bytes: bytes}, time.Now())
		if err != nil {
			return deliver(t, err)
		}
		return deliver(t, t.remote.OnTrieNodes(t, id, nodes))
	}
}
