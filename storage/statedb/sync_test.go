// Modifications Copyright 2024 The Kaia Authors
// Modifications Copyright 2018 The klaytn Authors
// Copyright 2015 The go-ethereum Authors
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
// This file is derived from trie/sync_test.go (2018/06/04).
// Modified and improved for the klaytn development.
// Modified and improved for the Kaia development.

package statedb

import (
	"bytes"
	"fmt"
	"math/big"
	"math/rand"
	"testing"

	lru "github.com/hashicorp/golang-lru"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/blockchain/types/accountkey"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// makeTestTrie create a sample test trie to test node-wise reconstruction.
func makeTestTrie() (*Database, *secureTrie, map[string][]byte) {
	// Create an empty trie
	triedb := NewDatabase(database.NewMemoryDBManager(), nil)
	trie, _ := newSecureTrie(common.Hash{}, triedb, nil)

	// Fill it with some arbitrary data
	content := make(map[string][]byte)
	for i := range byte(255) {
		// Map the same data under multiple keys
		key, val := common.LeftPadBytes([]byte{1, i}, 32), []byte{i}
		content[string(key)] = val
		trie.Update(key, val)

		key, val = common.LeftPadBytes([]byte{2, i}, 32), []byte{i}
		content[string(key)] = val
		trie.Update(key, val)

		// Add some other data to inflate the trie
		for j := byte(3); j < 13; j++ {
			key, val = common.LeftPadBytes([]byte{j, i}, 32), []byte{j, i}
			content[string(key)] = val
			trie.Update(key, val)
		}
	}
	trie.Commit(nil)

	// Return the generated trie
	return triedb, trie, content
}

// checkTrieContents cross references a reconstructed trie with an expected data
// content map.
func checkTrieContents(t *testing.T, db *Database, root []byte, content map[string][]byte) {
	// Check root availability and trie contents
	trie, err := newSecureTrie(common.BytesToHash(root), db, nil)
	if err != nil {
		t.Fatalf("failed to create trie at %x: %v", root, err)
	}
	if err := checkTrieConsistency(db, common.BytesToHash(root)); err != nil {
		t.Fatalf("inconsistent trie at %x: %v", root, err)
	}
	for key, val := range content {
		if have := trie.Get([]byte(key)); !bytes.Equal(have, val) {
			t.Errorf("entry %x: content mismatch: have %x, want %x", key, have, val)
		}
	}
}

// checkTrieConsistency checks that all nodes in a trie are indeed present.
func checkTrieConsistency(db *Database, root common.Hash) error {
	// Create and iterate a trie rooted in a subnode
	trie, err := newSecureTrie(root, db, nil)
	if err != nil {
		return nil // Consider a non existent state consistent
	}
	it := trie.NodeIterator(nil)
	for it.Next(true) {
	}
	return it.Error()
}

// testAccount is an account of the state made by makeTestState.
type testAccount struct {
	address common.Address
	balance *big.Int
	nonce   uint64
	code    []byte // nil if not a contract
	storage map[common.Hash][]byte
}

// makeTestState commits a state of EOAs and contracts to the memory of a new
// database on disk.
func makeTestState(t *testing.T, disk database.DBManager) (*Database, common.Hash, []*testAccount) {
	db := NewDatabase(disk, nil)
	accountTrie, err := db.OpenAccountTrie(common.Hash{}, nil)
	require.NoError(t, err)

	var (
		accounts []*testAccount
		storages []StateTrie
		codes    = make(map[common.Hash][]byte)
	)
	for i := range byte(96) {
		acc := &testAccount{
			address: common.BytesToAddress([]byte{i}),
			balance: big.NewInt(int64(11 * int(i))),
			nonce:   uint64(42 * int(i)),
			storage: make(map[common.Hash][]byte),
		}
		accountType := account.ExternallyOwnedAccountType
		values := map[account.AccountValueKeyType]interface{}{
			account.AccountValueKeyNonce:         acc.nonce,
			account.AccountValueKeyBalance:       acc.balance,
			account.AccountValueKeyHumanReadable: false,
			account.AccountValueKeyAccountKey:    accountkey.NewAccountKeyLegacy(),
		}
		if i%3 == 0 {
			acc.code = []byte{i, i, i, i, i}
			if i == 0 {
				acc.code = []byte{}
			}
			codes[crypto.Keccak256Hash(acc.code)] = acc.code

			storageTrie, err := db.OpenStorageTrie(nil)
			require.NoError(t, err)
			for j := range i % 10 {
				key, value := common.Hash{i + j}, common.Hash{i*2 + 1}
				acc.storage[key] = value[:]
				require.NoError(t, storageTrie.TryUpdate(key[:], value[:]))
			}
			storages = append(storages, storageTrie)

			accountType = account.SmartContractAccountType
			values[account.AccountValueKeyAccountKey] = accountkey.NewAccountKeyFail()
			values[account.AccountValueKeyStorageRoot] = storageTrie.(*secureTrie).HashExt()
			values[account.AccountValueKeyCodeHash] = crypto.Keccak256(acc.code)
			values[account.AccountValueKeyCodeInfo] = params.CodeInfo(0)
		}
		obj, err := account.NewAccountWithMap(accountType, values)
		require.NoError(t, err)
		blob, err := rlp.EncodeToBytes(account.NewAccountSerializerExtWithAccount(obj))
		require.NoError(t, err)
		require.NoError(t, accountTrie.TryUpdate(acc.address[:], blob))
		accounts = append(accounts, acc)
	}
	root, err := db.CommitTries(accountTrie, storages, codes)
	require.NoError(t, err)
	return db, root, accounts
}

// checkTestState checks that db has the whole state of root, with accounts.
func checkTestState(t *testing.T, db *Database, root common.Hash, accounts []*testAccount) {
	_, err := db.TrieNodes(root)
	require.NoError(t, err)

	accountTrie, err := db.OpenAccountTrie(root, nil)
	require.NoError(t, err)
	for _, acc := range accounts {
		blob, err := accountTrie.TryGet(acc.address[:])
		require.NoError(t, err)
		serializer := account.NewAccountSerializer()
		require.NoError(t, rlp.DecodeBytes(blob, serializer))
		obj := serializer.GetAccount()
		assert.Zero(t, acc.balance.Cmp(obj.GetBalance()))
		assert.Equal(t, acc.nonce, obj.GetNonce())

		contract := account.GetProgramAccount(obj)
		require.NotNil(t, contract)
		assert.Equal(t, crypto.Keccak256(acc.code), contract.GetCodeHash())
		if len(acc.code) > 0 {
			code, err := db.ContractCode(common.BytesToHash(contract.GetCodeHash()))
			assert.NoError(t, err)
			assert.Equal(t, acc.code, code)
		}
		storageTrie, err := db.OpenStorageTrie(contract)
		require.NoError(t, err)
		slots := 0
		for it := NewIterator(storageTrie.NodeIterator(nil)); it.Next(); {
			slots++
		}
		assert.Equal(t, len(acc.storage), slots)
		for key, want := range acc.storage {
			value, err := storageTrie.TryGet(key[:])
			assert.NoError(t, err)
			assert.Equal(t, want, value)
		}
	}
}

// removeEntry deletes the trie node or the code of hash from the disk, and
// returns a function that writes it back.
func removeEntry(t *testing.T, db *Database, hash common.Hash, isCode bool) (restore func()) {
	if isCode {
		code := db.readCode(hash)
		require.NotEmpty(t, code)
		db.DeleteCode(hash)
		return func() { db.writeCode(hash, code) }
	}
	node, err := db.ReadTrieNode(hash.ExtendZero())
	require.NoError(t, err)
	db.DeleteTrieNode(hash.ExtendZero())
	return func() { db.WriteTrieNode(hash.ExtendZero(), node) }
}

// Tests that an empty trie is not scheduled for syncing.
func TestEmptyTrieSync(t *testing.T) {
	memDBManagerA := database.NewMemoryDBManager()
	memDBManagerB := database.NewMemoryDBManager()
	dbA := NewDatabase(memDBManagerA, nil)
	dbB := NewDatabase(memDBManagerB, nil)
	emptyA, _ := newMerkleTrie(common.Hash{}, dbA, nil)
	emptyB, _ := newMerkleTrie(types.EmptyRootHash, dbB, nil)

	for i, trie := range []*merkleTrie{emptyA, emptyB} {
		sync := newPlainSync(trie.Hash(), NewDatabase(database.NewMemoryDBManager(), nil), NewSyncBloom(1, database.NewMemoryDBManager()), nil)
		if nodes, paths, codes := sync.Missing(1); len(nodes) != 0 || len(paths) != 0 || len(codes) != 0 {
			t.Errorf("test %d: content requested for empty trie: %v, %v, %v", i, nodes, paths, codes)
		}
	}
}

// Tests that nothing is requested for an empty state.
func TestEmptyStateSync(t *testing.T) {
	cache, err := lru.New(100)
	require.NoError(t, err)
	disk := database.NewMemoryDBManager()
	for _, bloom := range []*SyncBloom{nil, NewSyncBloom(1, disk)} {
		for _, cache := range []*lru.Cache{nil, cache} {
			nodes, paths, codes := NewStateSync(types.EmptyRootHash, NewDatabase(disk, nil), bloom, cache).Missing(1)
			assert.Empty(t, nodes)
			assert.Empty(t, paths)
			assert.Empty(t, codes)
		}
	}
}

func TestTrieSyncExistCacheSeparatesNodesAndCode(t *testing.T) {
	hash := common.HexToHash("0x01")

	tests := []struct {
		name        string
		populate    func(*TrieSync)
		schedule    func(*TrieSync)
		wantPending int
	}{
		{
			name: "code does not hide node",
			populate: func(sync *TrieSync) {
				sync.membatch.codes[hash] = []byte{0x01}
			},
			schedule: func(sync *TrieSync) {
				sync.AddSubTrie(hash, nil, 0, common.Hash{})
			},
			wantPending: 1,
		},
		{
			name: "node does not hide code",
			populate: func(sync *TrieSync) {
				sync.membatch.nodes[hash] = []byte{0x01}
			},
			schedule: func(sync *TrieSync) {
				sync.AddCodeEntry(hash, nil, 0, common.Hash{})
			},
			wantPending: 1,
		},
		{
			name: "cached node is not scheduled again",
			populate: func(sync *TrieSync) {
				sync.membatch.nodes[hash] = []byte{0x01}
			},
			schedule: func(sync *TrieSync) {
				sync.AddSubTrie(hash, nil, 0, common.Hash{})
			},
			wantPending: 0,
		},
		{
			name: "cached code is not scheduled again",
			populate: func(sync *TrieSync) {
				sync.membatch.codes[hash] = []byte{0x01}
			},
			schedule: func(sync *TrieSync) {
				sync.AddCodeEntry(hash, nil, 0, common.Hash{})
			},
			wantPending: 0,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dbm := database.NewMemoryDBManager()
			cache, err := lru.New(10)
			if err != nil {
				t.Fatal(err)
			}
			sync := newPlainSync(types.EmptyRootHash, NewDatabase(dbm, nil), nil, cache)
			test.populate(sync)
			if _, err := sync.Commit(NewDatabase(dbm, nil).NewBatch()); err != nil {
				t.Fatal(err)
			}
			test.schedule(sync)
			if sync.Pending() != test.wantPending {
				t.Fatalf("pending requests = %d, want %d", sync.Pending(), test.wantPending)
			}
		})
	}
}

// syncOrder is how a test serves the requests of a sync.
type syncOrder struct {
	max    int  // the most requests to take at once, 0 for no limit
	half   bool // serve half of the pending requests at once, not all
	random bool
	byPath bool // look the trie nodes up by path, not by hash
}

var syncOrders = map[string]syncOrder{
	"individual":         {max: 1},
	"batched":            {max: 100},
	"individual by path": {max: 1, byPath: true},
	"batched by path":    {max: 100, byPath: true},
	"delayed":            {half: true},
	"individual random":  {max: 1, random: true},
	"batched random":     {max: 100, random: true},
	"delayed random":     {half: true, random: true},
}

// syncRequest is a trie node, or a code if path is nil.
type syncRequest struct {
	hash common.Hash
	path SyncPath
}

// runSync serves the requests of sched from the trie or the state of root in
// src until none is left, and returns them in the order served. It calls
// onWrite, if not nil, with those served so far after each write to dst.
func runSync(t *testing.T, sched *TrieSync, src *Database, root common.Hash, dst *Database, order syncOrder, onWrite func(served []syncRequest)) []syncRequest {
	var pending, served []syncRequest
	request := func() {
		nodes, paths, codes := sched.Missing(order.max)
		for i, hash := range nodes {
			pending = append(pending, syncRequest{hash, paths[i]})
		}
		for _, hash := range codes {
			pending = append(pending, syncRequest{hash, nil})
		}
	}
	for request(); len(pending) > 0; request() {
		if order.random {
			rand.Shuffle(len(pending), func(i, j int) { pending[i], pending[j] = pending[j], pending[i] })
		}
		n := len(pending)
		if order.half {
			n = (n + 1) / 2
		}
		for _, req := range pending[:n] {
			var data []byte
			if order.byPath && req.path != nil {
				data = nodeByPath(t, src, root, req.path)
				require.Equal(t, req.hash, crypto.Keccak256Hash(data))
			} else {
				var err error
				data, err = src.NodeData(req.hash)
				require.NoError(t, err)
			}
			require.NoError(t, sched.Process(SyncResult{Hash: req.hash, Data: data}))
		}
		served = append(served, pending[:n]...)
		pending = pending[n:]

		batch := dst.NewBatch()
		_, err := sched.Commit(batch)
		require.NoError(t, err)
		require.NoError(t, batch.Write())
		if onWrite != nil {
			onWrite(served)
		}
	}
	return served
}

// nodeByPath returns the trie node at path in the state of root.
func nodeByPath(t *testing.T, db *Database, root common.Hash, path SyncPath) []byte {
	trie, err := db.OpenAccountTrie(root, nil)
	require.NoError(t, err)
	if len(path) == 2 {
		it := NewIterator(trie.NodeIterator(path[0]))
		require.True(t, it.Next())
		require.Equal(t, path[0], it.Key)
		serializer := account.NewAccountSerializer()
		require.NoError(t, rlp.DecodeBytes(it.Value, serializer))
		contract := account.GetProgramAccount(serializer.GetAccount())
		require.NotNil(t, contract)
		trie, err = db.OpenStorageTrie(contract)
		require.NoError(t, err)
	}
	data, _, err := trie.TryGetNode(path[len(path)-1])
	require.NoError(t, err)
	return data
}

// Tests that a trie is synced whatever the order its nodes come in, with or
// without the caches of the scheduler.
func TestIterativeTrieSync(t *testing.T) {
	src, trie, content := makeTestTrie()
	for name, order := range syncOrders {
		for _, withBloom := range []bool{false, true} {
			for _, withCache := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, bloom %v, cache %v", name, withBloom, withCache), func(t *testing.T) {
					disk := database.NewMemoryDBManager()
					dst := NewDatabase(disk, nil)
					var (
						bloom *SyncBloom
						cache *lru.Cache
					)
					if withBloom {
						bloom = NewSyncBloom(1, disk)
					}
					if withCache {
						cache, _ = lru.New(1 << 15)
					}
					runSync(t, newPlainSync(trie.Hash(), dst, bloom, cache), src, trie.Hash(), dst, order, nil)
					checkTrieContents(t, dst, trie.Hash().Bytes(), content)
				})
			}
		}
	}
}

// Tests that a state is synced whatever the order its nodes and codes come in.
func TestIterativeStateSync(t *testing.T) {
	for name, order := range syncOrders {
		for _, onDisk := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, on disk %v", name, onDisk), func(t *testing.T) {
				src, root, accounts := makeTestState(t, database.NewMemoryDBManager())
				if onDisk {
					require.NoError(t, src.Commit(root, false, 0))
				}
				disk := database.NewMemoryDBManager()
				dst := NewDatabase(disk, nil)
				runSync(t, NewStateSync(root, dst, NewSyncBloom(1, disk), nil), src, root, dst, order, nil)
				checkTestState(t, dst, root, accounts)
				if onDisk { // checkStateConsistency reads the root from the disk
					assert.NoError(t, src.checkStateConsistency(dst, root, nil))
				}
			})
		}
	}
}

// Tests that a trie sync will not request nodes multiple times, even if they
// have such references.
func TestDuplicateAvoidanceTrieSync(t *testing.T) {
	src, trie, content := makeTestTrie()
	disk := database.NewMemoryDBManager()
	dst := NewDatabase(disk, nil)
	sched := newPlainSync(trie.Hash(), dst, NewSyncBloom(1, disk), nil)

	requested := make(map[common.Hash]struct{})
	for _, req := range runSync(t, sched, src, trie.Hash(), dst, syncOrder{}, nil) {
		assert.NotContains(t, requested, req.hash)
		requested[req.hash] = struct{}{}
	}
	checkTrieContents(t, dst, trie.Hash().Bytes(), content)
}

// Tests that at any point in time during a sync, only complete sub-tries are in
// the database.
func TestIncompleteTrieSync(t *testing.T) {
	src, trie, _ := makeTestTrie()
	disk := database.NewMemoryDBManager()
	dst := NewDatabase(disk, nil)
	sched := newPlainSync(trie.Hash(), dst, NewSyncBloom(1, disk), nil)

	served := runSync(t, sched, src, trie.Hash(), dst, syncOrder{max: 1}, func(served []syncRequest) {
		for _, req := range served {
			require.NoError(t, checkTrieConsistency(dst, req.hash))
		}
	})
	// Sanity check that removing any node from the database is detected
	for _, req := range served[1:] {
		restore := removeEntry(t, dst, req.hash, false)
		require.Error(t, checkTrieConsistency(dst, trie.Hash()), "missing: %x", req.hash)
		restore()
	}
}

// Tests that at any point in time during a sync, only complete tries are in the
// database, and that a node or a code missing after it is noticed.
func TestIncompleteStateSync(t *testing.T) {
	src, root, _ := makeTestState(t, database.NewMemoryDBManager())
	require.NoError(t, src.Commit(root, false, 0))
	disk := database.NewMemoryDBManager()
	dst := NewDatabase(disk, nil)
	sched := NewStateSync(root, dst, NewSyncBloom(1, disk), nil)

	served := runSync(t, sched, src, root, dst, syncOrder{max: 1}, func(served []syncRequest) {
		for _, req := range served {
			if req.path != nil {
				require.NoError(t, checkTrieConsistency(dst, req.hash))
			}
		}
	})
	for _, req := range served[1:] {
		restore := removeEntry(t, dst, req.hash, req.path == nil)
		_, err := dst.TrieNodes(root)
		assert.Error(t, err, "missing: %x", req.hash)
		assert.Error(t, src.checkStateConsistency(dst, root, nil), "missing: %x", req.hash)
		restore()
	}
	assert.NoError(t, src.checkStateConsistency(dst, root, nil))
}

// Tests that trie nodes get scheduled lexicographically when having the same
// depth.
func TestSyncOrdering(t *testing.T) {
	src, trie, content := makeTestTrie()
	disk := database.NewMemoryDBManager()
	dst := NewDatabase(disk, nil)
	sched := newPlainSync(trie.Hash(), dst, NewSyncBloom(1, disk), nil)

	served := runSync(t, sched, src, trie.Hash(), dst, syncOrder{max: 1}, nil)
	checkTrieContents(t, dst, trie.Hash().Bytes(), content)

	// Check that the trie nodes have been requested path-ordered
	for i := 0; i < len(served)-1; i++ {
		if len(served[i].path) > 1 || len(served[i+1].path) > 1 {
			// In the case of the trie tests, there's no storage so the tuples
			// must always be single items. 2-tuples should be tested in state.
			t.Errorf("Invalid request tuples: len(%v) or len(%v) > 1", served[i].path, served[i+1].path)
		}
		if bytes.Compare(compactToHex(served[i].path[0]), compactToHex(served[i+1].path[0])) > 0 {
			t.Errorf("Invalid request order: %v before %v", compactToHex(served[i].path[0]), compactToHex(served[i+1].path[0]))
		}
	}
}

// newPlainSync returns a scheduler downloading the trie of root, whose leaves
// are not accounts.
func newPlainSync(root common.Hash, database StateTrieReadDB, bloom *SyncBloom, lruCache *lru.Cache) *TrieSync {
	s := newTrieSync(database, bloom, lruCache)
	s.AddSubTrie(root, nil, 0, common.Hash{})
	return s
}
