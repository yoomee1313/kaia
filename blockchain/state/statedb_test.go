// Modifications Copyright 2024 The Kaia Authors
// Modifications Copyright 2018 The klaytn Authors
// Copyright 2016 The go-ethereum Authors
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
// This file is derived from core/state/statedb_test.go (2018/06/04).
// Modified and improved for the klaytn development.
// Modified and improved for the Kaia development.

package state

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/big"
	"math/rand"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/quick"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/blockchain/types/accountkey"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/snapshot"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/statedb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/check.v1"
)

// Updating a state statedb without commit must not affect persistent DB.
func TestUpdateLeaks(t *testing.T) {
	// Create an empty state database
	memDBManager := database.NewMemoryDBManager()
	db := memDBManager.Table(database.TrieNodes)
	state, _ := New(common.Hash{}, statedb.NewDatabase(memDBManager, nil), nil, nil)

	// Update it with some accounts
	for i := range byte(255) {
		addr := common.BytesToAddress([]byte{i})
		if i%2 == 0 {
			state.SetState(addr, common.BytesToHash([]byte{i, i, i}), common.BytesToHash([]byte{i, i, i, i}))
		}
		if i%3 == 0 {
			state.SetCode(addr, []byte{i, i, i, i, i})
		}
		state.AddBalance(addr, big.NewInt(int64(11*i)))
		state.SetNonce(addr, uint64(42*i))
		state.IntermediateRoot(false)
	}
	// Ensure that no data was leaked into the database.
	// DB should be empty.
	it := db.NewIterator(nil, nil)
	for it.Next() {
		t.Errorf("State leaked into database: %x -> %x", it.Key(), it.Value())
	}
	it.Release()
}

// TestObjectReadErrorSurfaces checks that a read failure met while loading an
// object's code is reported by StateDB.Error(), not only kept on the object.
func TestObjectReadErrorSurfaces(t *testing.T) {
	memDBManager := database.NewMemoryDBManager()
	addr := common.BytesToAddress([]byte{1})
	code := []byte{0x60, 0x00}

	sdb := statedb.NewDatabase(memDBManager, nil)
	state, _ := New(common.Hash{}, sdb, nil, nil)
	state.SetCode(addr, code)
	root, err := state.Commit(false)
	if err != nil {
		t.Fatal(err)
	}
	if err := sdb.Commit(root, false, 0); err != nil {
		t.Fatal(err)
	}
	sdb.DeleteCode(crypto.Keccak256Hash(code))

	// A fresh database bypasses the code cache that served the commit.
	state, err = New(root, statedb.NewDatabase(memDBManager, nil), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := state.GetCode(addr); got != nil {
		t.Fatalf("code = %x, want nil", got)
	}
	if state.Error() == nil {
		t.Fatal("a code read failure must surface in StateDB.Error()")
	}
}

// TestBrokenAccountSurfaces checks that an account that cannot be decoded is
// reported and fails the commit, and is not taken for a missing one.
func TestBrokenAccountSurfaces(t *testing.T) {
	s, err := New(types.EmptyRootHash, statedb.NewDatabase(database.NewMemoryDBManager(), nil), nil, nil)
	require.NoError(t, err)
	addr := common.HexToAddress("0x1")
	require.NoError(t, s.trie.TryUpdate(addr[:], []byte("not an account")))

	assert.False(t, s.Exist(addr))
	assert.ErrorContains(t, s.Error(), "can't decode account")
	_, err = s.Commit(false)
	assert.Error(t, err)
}

// Tests that no intermediate state of an object is stored into the database,
// only the one right before the commit.
func TestIntermediateLeaks(t *testing.T) {
	// Create two state databases, one transitioning to the final state, the other final from the beginning
	transDBManager := database.NewMemoryDBManager()
	finalDBManager := database.NewMemoryDBManager()

	transDb := transDBManager.Table(database.TrieNodes)
	finalDb := finalDBManager.Table(database.TrieNodes)

	transState, _ := New(common.Hash{}, statedb.NewDatabase(transDBManager, nil), nil, nil)
	finalState, _ := New(common.Hash{}, statedb.NewDatabase(finalDBManager, nil), nil, nil)

	modify := func(state *StateDB, addr common.Address, i, tweak byte) {
		if i%2 == 0 {
			state.SetState(addr, common.Hash{i, i, i, 0}, common.Hash{})
			state.SetState(addr, common.Hash{i, i, i, tweak}, common.Hash{i, i, i, i, tweak})
		}
		if i%3 == 0 {
			state.SetCode(addr, []byte{i, i, i, i, i, tweak})
		}
		state.SetBalance(addr, big.NewInt(int64(11*i)+int64(tweak)))
		state.SetNonce(addr, uint64(42*i+tweak))
	}

	// Modify the transient state.
	for i := range byte(255) {
		modify(transState, common.Address{byte(i)}, i, 0)
	}
	// Write modifications to trie.
	transState.IntermediateRoot(false)

	// Overwrite all the data with new values in the transient database.
	for i := range byte(255) {
		modify(transState, common.Address{byte(i)}, i, 99)
		modify(finalState, common.Address{byte(i)}, i, 99)
	}

	// Commit and cross check the databases.
	if _, err := transState.Commit(false); err != nil {
		t.Fatalf("failed to commit transition state: %v", err)
	}
	if _, err := finalState.Commit(false); err != nil {
		t.Fatalf("failed to commit final state: %v", err)
	}
	it := finalDb.NewIterator(nil, nil)
	for it.Next() {
		if _, err := transDb.Get(it.Key()); err != nil {
			t.Errorf("entry missing from the transition database: %x -> %x", it.Key(), it.Value())
		}
	}
	it.Release()
	it = transDb.NewIterator(nil, nil)
	defer it.Release()
	for it.Next() {
		if _, err := finalDb.Get(it.Key()); err != nil {
			t.Errorf("extra entry in the transition database: %x -> %x", it.Key(), it.Value())
		}
	}
}

func TestFinaliseDeferredStorageRoot(t *testing.T) {
	addr := common.HexToAddress("0x1234")
	newState := func() *StateDB {
		stateDB, err := New(common.Hash{}, statedb.NewDatabase(database.NewMemoryDBManager(), nil), nil, nil)
		assert.NoError(t, err)
		return stateDB
	}
	emptyRoot := newState().IntermediateRoot(true)

	t.Run("deleted object", func(t *testing.T) {
		stateDB := newState()
		stateDB.AddBalance(addr, big.NewInt(100))
		stateDB.Finalise(true)
		assert.Equal(t, needsTrieUpdate, stateDB.stateObjects[addr].writeState)

		stateDB.SubBalance(addr, big.NewInt(100))
		stateDB.Finalise(true)
		assert.Nil(t, stateDB.getStateObject(addr))

		root := stateDB.IntermediateRoot(true)
		committedRoot, err := stateDB.Commit(true)
		assert.NoError(t, err)
		assert.Equal(t, emptyRoot, root)
		assert.Equal(t, root, committedRoot)
	})

	t.Run("recreated object", func(t *testing.T) {
		stateDB := newState()
		stateDB.AddBalance(addr, big.NewInt(100))
		stateDB.Finalise(true)
		stateDB.SubBalance(addr, big.NewInt(100))
		stateDB.Finalise(true)

		stateDB.AddBalance(addr, big.NewInt(1))
		stateDB.Finalise(true)

		root := stateDB.IntermediateRoot(true)
		committedRoot, err := stateDB.Commit(true)
		assert.NoError(t, err)
		assert.NotEqual(t, emptyRoot, root)
		assert.Equal(t, root, committedRoot)
	})
}

// TestCopy tests that copying a statedb object indeed makes the original and
// the copy independent of each other. This test is a regression test against
// https://github.com/ethereum/go-ethereum/pull/15549.
func TestCopy(t *testing.T) {
	// Create a random state test to copy and modify "independently"
	orig, _ := New(common.Hash{}, statedb.NewDatabase(database.NewMemoryDBManager(), nil), nil, nil)

	for i := range byte(255) {
		obj := orig.getOrNewStateObject(common.BytesToAddress([]byte{i}))
		obj.AddBalance(big.NewInt(int64(i)))
		orig.updateStateObject(obj)
	}
	orig.IntermediateRoot(false)

	// Copy the state, modify both in-memory
	copy := orig.Copy()

	// Copy the copy state
	ccopy := copy.Copy()

	for i := range byte(255) {
		origObj := orig.getOrNewStateObject(common.BytesToAddress([]byte{i}))
		copyObj := copy.getOrNewStateObject(common.BytesToAddress([]byte{i}))
		ccopyObj := ccopy.getOrNewStateObject(common.BytesToAddress([]byte{i}))

		origObj.AddBalance(big.NewInt(2 * int64(i)))
		copyObj.AddBalance(big.NewInt(3 * int64(i)))
		ccopyObj.AddBalance(big.NewInt(4 * int64(i)))

		orig.updateStateObject(origObj)
		copy.updateStateObject(copyObj)
		ccopy.updateStateObject(ccopyObj)
	}

	// Finalise the changes on all concurrently
	finalise := func(wg *sync.WaitGroup, db *StateDB) {
		defer wg.Done()
		db.IntermediateRoot(true)
	}

	var wg sync.WaitGroup
	wg.Add(3)
	go finalise(&wg, orig)
	go finalise(&wg, copy)
	go finalise(&wg, ccopy)
	wg.Wait()

	// Verify that the two states have been updated independently
	for i := range byte(255) {
		origObj := orig.getOrNewStateObject(common.BytesToAddress([]byte{i}))
		copyObj := copy.getOrNewStateObject(common.BytesToAddress([]byte{i}))
		ccopyObj := ccopy.getOrNewStateObject(common.BytesToAddress([]byte{i}))

		if want := big.NewInt(3 * int64(i)); origObj.Balance().Cmp(want) != 0 {
			t.Errorf("orig obj %d: balance mismatch: have %v, want %v", i, origObj.Balance(), want)
		}
		if want := big.NewInt(4 * int64(i)); copyObj.Balance().Cmp(want) != 0 {
			t.Errorf("copy obj %d: balance mismatch: have %v, want %v", i, copyObj.Balance(), want)
		}
		if want := big.NewInt(5 * int64(i)); ccopyObj.Balance().Cmp(want) != 0 {
			t.Errorf("ccopy obj %d: balance mismatch: have %v, want %v", i, ccopyObj.Balance(), want)
		}
	}
}

// TestCopyKeepsPreimages checks that a copy taken after the root is computed
// commits the preimages of the keys written before it.
func TestCopyKeepsPreimages(t *testing.T) {
	s := NewMemory()
	addr, slot := common.HexToAddress("0x1"), common.HexToHash("0x2")
	s.CreateSmartContractAccount(addr, params.CodeFormatEVM, params.Rules{})
	s.SetNonce(addr, 1)
	s.SetState(addr, slot, slot)
	s.IntermediateRoot(true)

	cpy := s.Copy()
	root, err := cpy.Commit(true)
	require.NoError(t, err)
	reopened, err := New(root, cpy.db, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, addr[:], reopened.trie.GetKey(crypto.Keccak256(addr[:])))
	assert.Equal(t, slot[:], reopened.trie.GetKey(crypto.Keccak256(slot[:])))
}

func TestSnapshotRandom(t *testing.T) {
	config := &quick.Config{MaxCount: 1000}
	err := quick.Check((*snapshotTest).run, config)
	if cerr, ok := err.(*quick.CheckError); ok {
		test := cerr.In[0].(*snapshotTest)
		t.Errorf("%v:\n%s", test.err, test)
	} else if err != nil {
		t.Error(err)
	}
}

// TestStateObjects tests basic functional operations of StateObjects.
// It will be updated by StateDB.Commit() with state objects in StateDB.stateObjects.
func TestStateObjects(t *testing.T) {
	stateDB, _ := New(common.Hash{}, statedb.NewDatabase(database.NewMemoryDBManager(), nil), nil, nil)

	// Update each account, it will update StateDB.stateObjects.
	for i := range byte(128) {
		addr := common.BytesToAddress([]byte{i})
		stateObj := stateDB.getOrNewStateObject(addr)

		stateObj.AddBalance(big.NewInt(int64(i)))
		stateDB.updateStateObject(stateObj)
	}

	assert.Equal(t, 128, len(stateDB.stateObjects))
}

// TestCopiedEIP7702 tests that copied EOA has the same code related fields as the original EOA.
// This test has been introduced since the implementation of EIP-7702.
func TestCopiedEIP7702(t *testing.T) {
	stateDB, _ := New(common.Hash{}, statedb.NewDatabase(database.NewMemoryDBManager(), nil), nil, nil)

	testCode := common.Hex2Bytes("0xef0100")
	testCodeHash := crypto.Keccak256Hash(testCode)

	addr := common.BytesToAddress([]byte{5})
	stateDB.SetCodeToEOA(addr, testCode, params.Rules{})

	assert.Equal(t, stateDB.GetCodeHash(addr), testCodeHash)
	pa := account.GetProgramAccount(stateDB.GetAccount(addr))
	assert.Equal(t, pa.GetStorageRoot(), types.EmptyRootHash)

	copy := stateDB.Copy()

	assert.Equal(t, copy.GetCodeHash(addr), testCodeHash)
	pa = account.GetProgramAccount(copy.GetAccount(addr))
	assert.Equal(t, pa.GetStorageRoot(), types.EmptyRootHash)
}

// Test that invalid pruning options are prohibited.
func TestPruningOptions(t *testing.T) {
	opens := func(pruning bool, pruningNum bool) bool {
		db := statedb.NewDatabase(database.NewMemoryDBManager(), nil)
		opts := &statedb.TrieOpts{}
		if pruning {
			db.EnablePruning(0)
		}
		if pruningNum {
			opts.PruningBlockNumber = 1
		}
		_, err := New(common.Hash{}, db, nil, opts)
		return err == nil
	}

	// DB pruning disabled & not request pruning. Normal non-pruning setup.
	assert.True(t, opens(false, false))
	// DB pruning disabled & request pruning must fail.
	assert.False(t, opens(false, true))

	// DB pruning enabled & not request pruning. Temporary trie,
	// such as in debug_traceTransaction or eth_call.
	assert.True(t, opens(true, false))
	// DB pruning enabled & request pruning. Normal pruning setup,
	// such as in InsertChain.
	assert.True(t, opens(true, true))
}

// Test that the storage root (ExtHash) has correct extensions
// under different pruning options.
func TestPruningRoot(t *testing.T) {
	addr := common.HexToAddress("0xaaaa")

	makeState := func(db *statedb.Database) common.Hash {
		stateDB, _ := New(common.Hash{}, db, nil, nil)
		stateDB.CreateSmartContractAccount(addr, params.CodeFormatEVM, params.Rules{})
		stateDB.SetState(addr, common.HexToHash("1"), common.HexToHash("2"))
		root, _ := stateDB.Commit(false)
		return root
	}

	// When pruning is disabled, storage root is zero-extended.
	dbm := database.NewMemoryDBManager()

	db := statedb.NewDatabase(dbm, nil)
	root := makeState(db)
	stateDB, _ := New(root, db, nil, nil)
	acc, _ := stateDB.GetContractAccount(addr)
	assert.True(t, acc.GetStorageRootExt().IsZeroExtended())

	// When pruning is enabled, storage root is nonzero-extended.
	db = statedb.NewDatabase(database.NewMemoryDBManager(), nil)
	db.EnablePruning(0)

	root = makeState(db)
	stateDB, _ = New(root, db, nil, nil) // Reopen trie to check the account stored in disk.
	acc, _ = stateDB.GetContractAccount(addr)
	assert.False(t, acc.GetStorageRootExt().IsZeroExtended())
}

// A snapshotTest checks that reverting StateDB snapshots properly undoes all changes
// captured by the snapshot. Instances of this test with pseudorandom content are created
// by Generate.
//
// The test works as follows:
//
// A new state is created and all actions are applied to it. Several snapshots are taken
// in between actions. The test then reverts each snapshot. For each snapshot the actions
// leading up to it are replayed on a fresh, empty state. The behaviour of all public
// accessor methods on the reverted state must match the return value of the equivalent
// methods on the replayed state.
type snapshotTest struct {
	addrs     []common.Address // all account addresses
	actions   []testAction     // modifications to the state
	snapshots []int            // actions indexes at which snapshot is taken
	err       error            // failure details are reported through this field
}

type testAction struct {
	name   string
	fn     func(testAction, *StateDB)
	args   []int64
	noAddr bool
}

// newTestAction creates a random action that changes state.
func newTestAction(addr common.Address, r *rand.Rand) testAction {
	actions := []testAction{
		{
			name: "SetBalance",
			fn: func(a testAction, s *StateDB) {
				s.SetBalance(addr, big.NewInt(a.args[0]))
			},
			args: make([]int64, 1),
		},
		{
			name: "AddBalance",
			fn: func(a testAction, s *StateDB) {
				s.AddBalance(addr, big.NewInt(a.args[0]))
			},
			args: make([]int64, 1),
		},
		{
			name: "SetNonce",
			fn: func(a testAction, s *StateDB) {
				s.SetNonce(addr, uint64(a.args[0]))
			},
			args: make([]int64, 1),
		},
		{
			name: "SetState",
			fn: func(a testAction, s *StateDB) {
				var key, val common.Hash
				binary.BigEndian.PutUint16(key[:], uint16(a.args[0]))
				binary.BigEndian.PutUint16(val[:], uint16(a.args[1]))
				s.SetState(addr, key, val)
			},
			args: make([]int64, 2),
		},
		{
			name: "SetCode",
			fn: func(a testAction, s *StateDB) {
				code := make([]byte, 16)
				binary.BigEndian.PutUint64(code, uint64(a.args[0]))
				binary.BigEndian.PutUint64(code[8:], uint64(a.args[1]))
				s.SetCode(addr, code)
			},
			args: make([]int64, 2),
		},
		{
			name: "CreateAccount",
			fn: func(a testAction, s *StateDB) {
				s.CreateSmartContractAccount(addr, params.CodeFormatEVM, params.Rules{IsIstanbul: true})
			},
		},
		{
			name: "SelfDestruct",
			fn: func(a testAction, s *StateDB) {
				s.SelfDestruct(addr)
			},
		},
		{
			name: "AddRefund",
			fn: func(a testAction, s *StateDB) {
				s.AddRefund(uint64(a.args[0]))
			},
			args:   make([]int64, 1),
			noAddr: true,
		},
		{
			name: "AddLog",
			fn: func(a testAction, s *StateDB) {
				data := make([]byte, 2)
				binary.BigEndian.PutUint16(data, uint16(a.args[0]))
				s.AddLog(&types.Log{Address: addr, Data: data})
			},
			args: make([]int64, 1),
		},
		{
			name: "AddPreimage",
			fn: func(a testAction, s *StateDB) {
				preimage := []byte{1}
				hash := common.BytesToHash(preimage)
				s.AddPreimage(hash, preimage)
			},
			args: make([]int64, 1),
		},
		{
			name: "AddAddressToAccessList",
			fn: func(a testAction, s *StateDB) {
				s.AddAddressToAccessList(addr)
			},
		},
		{
			name: "AddSlotToAccessList",
			fn: func(a testAction, s *StateDB) {
				s.AddSlotToAccessList(addr,
					common.Hash{byte(a.args[0])})
			},
			args: make([]int64, 1),
		},
		{
			name: "SetTransientState",
			fn: func(a testAction, s *StateDB) {
				var key, val common.Hash
				binary.BigEndian.PutUint16(key[:], uint16(a.args[0]))
				binary.BigEndian.PutUint16(val[:], uint16(a.args[1]))
				s.SetTransientState(addr, key, val)
			},
			args: make([]int64, 2),
		},
	}
	action := actions[r.Intn(len(actions))]
	var nameargs []string
	if !action.noAddr {
		nameargs = append(nameargs, addr.Hex())
	}
	for _, i := range action.args {
		action.args[i] = rand.Int63n(100)
		nameargs = append(nameargs, fmt.Sprint(action.args[i]))
	}
	action.name += strings.Join(nameargs, ", ")
	return action
}

// Generate returns a new snapshot test of the given size. All randomness is
// derived from r.
func (*snapshotTest) Generate(r *rand.Rand, size int) reflect.Value {
	// Generate random actions.
	addrs := make([]common.Address, 50)
	for i := range addrs {
		addrs[i][0] = byte(i)
	}
	actions := make([]testAction, size)
	for i := range actions {
		addr := addrs[r.Intn(len(addrs))]
		actions[i] = newTestAction(addr, r)
	}
	// Generate snapshot indexes.
	nsnapshots := int(math.Sqrt(float64(size)))
	if size > 0 && nsnapshots == 0 {
		nsnapshots = 1
	}
	snapshots := make([]int, nsnapshots)
	snaplen := len(actions) / nsnapshots
	for i := range snapshots {
		// Try to place the snapshots some number of actions apart from each other.
		snapshots[i] = (i * snaplen) + r.Intn(snaplen)
	}
	return reflect.ValueOf(&snapshotTest{addrs, actions, snapshots, nil})
}

func (test *snapshotTest) String() string {
	out := new(bytes.Buffer)
	sindex := 0
	for i, action := range test.actions {
		if len(test.snapshots) > sindex && i == test.snapshots[sindex] {
			fmt.Fprintf(out, "---- snapshot %d ----\n", sindex)
			sindex++
		}
		fmt.Fprintf(out, "%4d: %s\n", i, action.name)
	}
	return out.String()
}

func (test *snapshotTest) run() bool {
	// Run all actions and create snapshots.
	var (
		state, _     = New(common.Hash{}, statedb.NewDatabase(database.NewMemoryDBManager(), nil), nil, nil)
		snapshotRevs = make([]int, len(test.snapshots))
		sindex       = 0
	)
	for i, action := range test.actions {
		if len(test.snapshots) > sindex && i == test.snapshots[sindex] {
			snapshotRevs[sindex] = state.Snapshot()
			sindex++
		}
		action.fn(action, state)
	}
	// Revert all snapshots in reverse order. Each revert must yield a state
	// that is equivalent to fresh state with all actions up the snapshot applied.
	for sindex--; sindex >= 0; sindex-- {
		checkstate, _ := New(common.Hash{}, state.db, nil, nil)
		for _, action := range test.actions[:test.snapshots[sindex]] {
			action.fn(action, checkstate)
		}
		state.RevertToSnapshot(snapshotRevs[sindex])
		if err := test.checkEqual(state, checkstate); err != nil {
			test.err = fmt.Errorf("state mismatch after revert to snapshot %d\n%v", sindex, err)
			return false
		}
	}
	return true
}

// checkEqual checks that methods of state and checkstate return the same values.
func (test *snapshotTest) checkEqual(state, checkstate *StateDB) error {
	for _, addr := range test.addrs {
		var err error
		checkeq := func(op string, a, b interface{}) bool {
			if err == nil && !reflect.DeepEqual(a, b) {
				err = fmt.Errorf("got %s(%s) == %v, want %v", op, addr.Hex(), a, b)
				return false
			}
			return true
		}
		// Check basic accessor methods.
		checkeq("Exist", state.Exist(addr), checkstate.Exist(addr))
		checkeq("HasSelfDestructed", state.HasSelfDestructed(addr), checkstate.HasSelfDestructed(addr))
		checkeq("GetBalance", state.GetBalance(addr), checkstate.GetBalance(addr))
		checkeq("GetNonce", state.GetNonce(addr), checkstate.GetNonce(addr))
		checkeq("GetCode", state.GetCode(addr), checkstate.GetCode(addr))
		checkeq("GetCodeHash", state.GetCodeHash(addr), checkstate.GetCodeHash(addr))
		checkeq("GetCodeSize", state.GetCodeSize(addr), checkstate.GetCodeSize(addr))
		// Check storage.
		if obj := state.getStateObject(addr); obj != nil {
			state.ForEachStorage(addr, func(key, value common.Hash) bool {
				return checkeq("GetState("+key.Hex()+")", checkstate.GetState(addr, key), value)
			})
			checkstate.ForEachStorage(addr, func(key, value common.Hash) bool {
				return checkeq("GetState("+key.Hex()+")", checkstate.GetState(addr, key), value)
			})
		}
		if err != nil {
			return err
		}
	}

	if state.GetRefund() != checkstate.GetRefund() {
		return fmt.Errorf("got GetRefund() == %d, want GetRefund() == %d",
			state.GetRefund(), checkstate.GetRefund())
	}
	if !reflect.DeepEqual(state.GetLogs(common.Hash{}), checkstate.GetLogs(common.Hash{})) {
		return fmt.Errorf("got GetLogs(common.Hash{}) == %v, want GetLogs(common.Hash{}) == %v",
			state.GetLogs(common.Hash{}), checkstate.GetLogs(common.Hash{}))
	}
	return nil
}

// This test is to check the functionality of restoring with dirties of journal.
// Snapshot must remember the exact number of dirties.
func (s *StateSuite) TestSnapshotWithJournalDirties(c *check.C) {
	s.state.getOrNewStateObject(common.Address{})
	root, _ := s.state.Commit(false)
	s.state, _ = New(root, s.state.db, nil, nil)

	snapshot := s.state.Snapshot()
	s.state.AddBalance(common.Address{}, new(big.Int))

	if len(s.state.journal.dirties) != 1 {
		c.Fatal("expected one dirty state object")
	}
	s.state.RevertToSnapshot(snapshot)
	if len(s.state.journal.dirties) != 0 {
		c.Fatal("expected no dirty state object")
	}
}

// TestCopyOfCopy tests that modified objects are carried over to the copy, and the copy of the copy.
// See https://github.com/ethereum/go-ethereum/pull/15225#issuecomment-380191512
func TestCopyOfCopy(t *testing.T) {
	sdb, _ := New(common.Hash{}, statedb.NewDatabase(database.NewMemoryDBManager(), nil), nil, nil)
	addr := common.HexToAddress("aaaa")
	sdb.SetBalance(addr, big.NewInt(42))

	if got := sdb.Copy().GetBalance(addr).Uint64(); got != 42 {
		t.Fatalf("1st copy fail, expected 42, got %v", got)
	}
	if got := sdb.Copy().Copy().GetBalance(addr).Uint64(); got != 42 {
		t.Fatalf("2nd copy fail, expected 42, got %v", got)
	}
}

// TestMissingTrieNodes tests that if the statedb fails to load parts of the trie,
// the Commit operation fails with an error
// If we are missing trie nodes, we should not continue writing to the trie
func TestMissingTrieNodes(t *testing.T) {
	// Create an initial state with a few accounts
	memDb := database.NewMemoryDBManager()
	db := statedb.NewDatabase(memDb, nil)
	var root common.Hash
	state, _ := New(common.Hash{}, db, nil, nil)
	addr := toAddr([]byte("so"))
	{
		state.SetBalance(addr, big.NewInt(1))
		state.SetCode(addr, []byte{1, 2, 3})
		a2 := toAddr([]byte("another"))
		state.SetBalance(a2, big.NewInt(100))
		state.SetCode(a2, []byte{1, 2, 4})
		root, _ = state.Commit(false)
		t.Logf("root: %x", root)
		// force-flush
		state.db.Commit(root, false, 0)
	}
	// Create a new state on the old root
	state, _ = New(root, db, nil, nil)
	// Now we clear out the memdb
	nodes := memDb.Table(database.TrieNodes)
	it := nodes.NewIterator(nil, nil)
	for it.Next() {
		k := it.Key()
		// Leave the root intact
		if !bytes.Equal(k, root[:]) {
			t.Logf("key: %x", k)
			nodes.Delete(k)
		}
	}
	balance := state.GetBalance(addr)
	// The removed elem should lead to it returning zero balance
	if exp, got := uint64(0), balance.Uint64(); got != exp {
		t.Errorf("expected %d, got %d", exp, got)
	}
	// Modify the state
	state.SetBalance(addr, big.NewInt(2))
	root, err := state.Commit(false)
	if err == nil {
		t.Fatalf("expected error, got root :%x", root)
	}
}

// TestCommitBlock checks that committing a block writes its new contract codes
// and preimages to disk at once.
func TestCommitBlock(t *testing.T) {
	disk := database.NewMemoryDBManager()
	db := statedb.NewDatabase(disk, &statedb.Config{Retention: statedb.RetentionConfig{BlockInterval: 128, TriesInMemory: 128}})
	require.NoError(t, db.Start(0))
	defer db.Stop(0)

	s, err := New(types.EmptyRootHash, db, nil, nil)
	require.NoError(t, err)
	addr, code, preimage := common.HexToAddress("0x1"), []byte{0x60, 0x00}, []byte("preimage")
	s.CreateSmartContractAccount(addr, params.CodeFormatEVM, params.Rules{})
	require.NoError(t, s.SetCode(addr, code))
	s.AddPreimage(crypto.Keccak256Hash(preimage), preimage)
	require.NoError(t, s.CommitBlock(1, false))

	onDisk := statedb.NewDatabase(disk, nil)
	got, err := onDisk.ContractCode(crypto.Keccak256Hash(code))
	require.NoError(t, err)
	assert.Equal(t, code, got)
	assert.Equal(t, preimage, onDisk.ReadPreimage(crypto.Keccak256Hash(preimage)))
}

func TestStateDBAccessList(t *testing.T) {
	// Some helpers
	addr := func(a string) common.Address {
		return common.HexToAddress(a)
	}
	slot := func(a string) common.Hash {
		return common.HexToHash(a)
	}

	memDb := database.NewMemoryDBManager()
	db := statedb.NewDatabase(memDb, nil)
	state, _ := New(common.Hash{}, db, nil, nil)
	state.accessList = newAccessList()

	verifyAddrs := func(astrings ...string) {
		t.Helper()
		// convert to common.Address form
		var addresses []common.Address
		addressMap := make(map[common.Address]struct{})
		for _, astring := range astrings {
			address := addr(astring)
			addresses = append(addresses, address)
			addressMap[address] = struct{}{}
		}
		// Check that the given addresses are in the access list
		for _, address := range addresses {
			if !state.AddressInAccessList(address) {
				t.Fatalf("expected %x to be in access list", address)
			}
		}
		// Check that only the expected addresses are present in the acesslist
		for address := range state.accessList.addresses {
			if _, exist := addressMap[address]; !exist {
				t.Fatalf("extra address %x in access list", address)
			}
		}
	}
	verifySlots := func(addrString string, slotStrings ...string) {
		if !state.AddressInAccessList(addr(addrString)) {
			t.Fatalf("scope missing address/slots %v", addrString)
		}
		address := addr(addrString)
		// convert to common.Hash form
		var slots []common.Hash
		slotMap := make(map[common.Hash]struct{})
		for _, slotString := range slotStrings {
			s := slot(slotString)
			slots = append(slots, s)
			slotMap[s] = struct{}{}
		}
		// Check that the expected items are in the access list
		for i, s := range slots {
			if _, slotPresent := state.SlotInAccessList(address, s); !slotPresent {
				t.Fatalf("input %d: scope missing slot %v (address %v)", i, s, addrString)
			}
		}
		// Check that no extra elements are in the access list
		index := state.accessList.addresses[address]
		if index >= 0 {
			stateSlots := state.accessList.slots[index]
			for s := range stateSlots {
				if _, slotPresent := slotMap[s]; !slotPresent {
					t.Fatalf("scope has extra slot %v (address %v)", s, addrString)
				}
			}
		}
	}

	state.AddAddressToAccessList(addr("aa"))          // 1
	state.AddSlotToAccessList(addr("bb"), slot("01")) // 2,3
	state.AddSlotToAccessList(addr("bb"), slot("02")) // 4
	verifyAddrs("aa", "bb")
	verifySlots("bb", "01", "02")

	// Make a copy
	stateCopy1 := state.Copy()
	if exp, got := 4, state.journal.length(); exp != got {
		t.Fatalf("journal length mismatch: have %d, want %d", got, exp)
	}

	// same again, should cause no journal entries
	state.AddSlotToAccessList(addr("bb"), slot("01"))
	state.AddSlotToAccessList(addr("bb"), slot("02"))
	state.AddAddressToAccessList(addr("aa"))
	if exp, got := 4, state.journal.length(); exp != got {
		t.Fatalf("journal length mismatch: have %d, want %d", got, exp)
	}
	// some new ones
	state.AddSlotToAccessList(addr("bb"), slot("03")) // 5
	state.AddSlotToAccessList(addr("aa"), slot("01")) // 6
	state.AddSlotToAccessList(addr("cc"), slot("01")) // 7,8
	state.AddAddressToAccessList(addr("cc"))
	if exp, got := 8, state.journal.length(); exp != got {
		t.Fatalf("journal length mismatch: have %d, want %d", got, exp)
	}

	verifyAddrs("aa", "bb", "cc")
	verifySlots("aa", "01")
	verifySlots("bb", "01", "02", "03")
	verifySlots("cc", "01")

	// now start rolling back changes
	state.journal.revert(state, 7)
	if _, ok := state.SlotInAccessList(addr("cc"), slot("01")); ok {
		t.Fatalf("slot present, expected missing")
	}
	verifyAddrs("aa", "bb", "cc")
	verifySlots("aa", "01")
	verifySlots("bb", "01", "02", "03")

	state.journal.revert(state, 6)
	if state.AddressInAccessList(addr("cc")) {
		t.Fatalf("addr present, expected missing")
	}
	verifyAddrs("aa", "bb")
	verifySlots("aa", "01")
	verifySlots("bb", "01", "02", "03")

	state.journal.revert(state, 5)
	if _, ok := state.SlotInAccessList(addr("aa"), slot("01")); ok {
		t.Fatalf("slot present, expected missing")
	}
	verifyAddrs("aa", "bb")
	verifySlots("bb", "01", "02", "03")

	state.journal.revert(state, 4)
	if _, ok := state.SlotInAccessList(addr("bb"), slot("03")); ok {
		t.Fatalf("slot present, expected missing")
	}
	verifyAddrs("aa", "bb")
	verifySlots("bb", "01", "02")

	state.journal.revert(state, 3)
	if _, ok := state.SlotInAccessList(addr("bb"), slot("02")); ok {
		t.Fatalf("slot present, expected missing")
	}
	verifyAddrs("aa", "bb")
	verifySlots("bb", "01")

	state.journal.revert(state, 2)
	if _, ok := state.SlotInAccessList(addr("bb"), slot("01")); ok {
		t.Fatalf("slot present, expected missing")
	}
	verifyAddrs("aa", "bb")

	state.journal.revert(state, 1)
	if state.AddressInAccessList(addr("bb")) {
		t.Fatalf("addr present, expected missing")
	}
	verifyAddrs("aa")

	state.journal.revert(state, 0)
	if state.AddressInAccessList(addr("aa")) {
		t.Fatalf("addr present, expected missing")
	}
	if got, exp := len(state.accessList.addresses), 0; got != exp {
		t.Fatalf("expected empty, got %d", got)
	}
	if got, exp := len(state.accessList.slots), 0; got != exp {
		t.Fatalf("expected empty, got %d", got)
	}
	// Check the copy
	// Make a copy
	state = stateCopy1
	verifyAddrs("aa", "bb")
	verifySlots("bb", "01", "02")
	if got, exp := len(state.accessList.addresses), 2; got != exp {
		t.Fatalf("expected empty, got %d", got)
	}
	if got, exp := len(state.accessList.slots), 1; got != exp {
		t.Fatalf("expected empty, got %d", got)
	}
}

func TestStateDBTransientStorage(t *testing.T) {
	memDb := database.NewMemoryDBManager()
	db := statedb.NewDatabase(memDb, nil)
	state, _ := New(common.Hash{}, db, nil, nil)

	key := common.Hash{0x01}
	value := common.Hash{0x02}
	addr := common.Address{}

	state.SetTransientState(addr, key, value)
	if exp, got := 1, state.journal.length(); exp != got {
		t.Fatalf("journal length mismatch: have %d, want %d", got, exp)
	}
	// the retrieved value should equal what was set
	if got := state.GetTransientState(addr, key); got != value {
		t.Fatalf("transient storage mismatch: have %x, want %x", got, value)
	}

	// revert the transient state being set and then check that the
	// value is now the empty hash
	state.journal.revert(state, 0)
	if got, exp := state.GetTransientState(addr, key), (common.Hash{}); exp != got {
		t.Fatalf("transient storage mismatch: have %x, want %x", got, exp)
	}

	// set transient state and then copy the statedb and ensure that
	// the transient state is copied
	state.SetTransientState(addr, key, value)
	cpy := state.Copy()
	if got := cpy.GetTransientState(addr, key); got != value {
		t.Fatalf("transient storage mismatch: have %x, want %x", got, value)
	}
}

var pragueRules = params.Rules{IsIstanbul: true, IsLondon: true, IsShanghai: true, IsCancun: true, IsPrague: true}

// delegationCode returns an EIP-7702 delegation designator (0xef0100 || address).
func delegationCode(target common.Address) []byte {
	return append([]byte{0xef, 0x01, 0x00}, target.Bytes()...)
}

// TestSetCodeToEOARevertRestoresCodeInfo checks that CodeInfo (not just code/hash) is restored on revert.
func TestSetCodeToEOARevertRestoresCodeInfo(t *testing.T) {
	state, _ := New(common.Hash{}, statedb.NewDatabase(database.NewMemoryDBManager(), nil), nil, nil)
	authority := common.HexToAddress("0xa11ce")
	state.AddBalance(authority, common.Big1) // materialize the EOA before the snapshot

	snap := state.Snapshot()
	if err := state.SetCodeToEOA(authority, delegationCode(common.HexToAddress("0xde1")), pragueRules); err != nil {
		t.Fatal(err)
	}
	if vm, _ := state.GetVmVersion(authority); vm != params.VmVersion1 {
		t.Fatalf("SetCodeToEOA should install vmVersion1, got %v", vm)
	}

	state.RevertToSnapshot(snap)
	if vm, _ := state.GetVmVersion(authority); vm != params.VmVersion0 {
		t.Fatalf("CodeInfo not restored on revert: got vmVersion %v", vm)
	}
	assert.Empty(t, state.GetCode(authority))
}

// TestSetCodeToEOARevertMatchesRoot checks a reverted SetCode tx commits the same root as if it never ran.
func TestSetCodeToEOARevertMatchesRoot(t *testing.T) {
	authority := common.HexToAddress("0xa11ce")
	target := common.HexToAddress("0xde1")
	commitRoot := func(setCode bool) common.Hash {
		s, _ := New(common.Hash{}, statedb.NewDatabase(database.NewMemoryDBManager(), nil), nil, nil)
		s.AddBalance(authority, common.Big1)
		s.Finalise(true)
		if setCode {
			snap := s.Snapshot()
			s.IncNonce(authority)
			if err := s.SetCodeToEOA(authority, delegationCode(target), pragueRules); err != nil {
				t.Fatal(err)
			}
			s.RevertToSnapshot(snap)
		}
		root, err := s.Commit(false)
		if err != nil {
			t.Fatal(err)
		}
		return root
	}
	assert.Equal(t, commitRoot(false), commitRoot(true))
}

// TestFlatTrieStorage tests that a state on the flat trie reads and writes the
// storage of its contracts, and has the roots of the state on the Merkle trie.
func TestFlatTrieStorage(t *testing.T) {
	var (
		addr = common.HexToAddress("0xaaaa")
		slot = common.HexToHash("0x1")
		old  = common.HexToHash("0x2")
		val  = common.HexToHash("0x3")
	)
	run := func(db *statedb.Database) []common.Hash {
		s, err := New(common.Hash{}, db, nil, &statedb.TrieOpts{CommitGenesis: true})
		require.NoError(t, err)
		s.CreateSmartContractAccount(addr, params.CodeFormatEVM, params.Rules{})
		s.SetState(addr, slot, old)
		s.SetState(addr, common.HexToHash("0x4"), old) // the flat trie panics on a state of a single slot
		first, err := s.Commit(false)
		require.NoError(t, err)

		s, err = New(first, db, nil, nil)
		require.NoError(t, err)
		require.Equal(t, old, s.GetState(addr, slot))
		s.SetState(addr, slot, val)
		second, err := s.Commit(false)
		require.NoError(t, err)

		s, err = New(second, db, nil, nil)
		require.NoError(t, err)
		require.Equal(t, val, s.GetState(addr, slot))
		return []common.Hash{first, second}
	}

	flat := database.NewDBManager(&database.DBConfig{Dir: t.TempDir(), DBType: database.PebbleDB, LevelDBCacheSize: 16, OpenFilesLimit: 16})
	defer flat.Close()
	require.NoError(t, statedb.OpenFlatTrie(flat))
	merkle := run(statedb.NewDatabase(database.NewMemoryDBManager(), nil))
	require.Equal(t, merkle, run(statedb.NewDatabase(flat, nil)))
}

// TestUpdateTriesOnce checks that a state that writes its tries only when the root
// is computed, and reads through the snapshot, reads the same values and gets the
// same root as one that writes them after every transaction.
func TestUpdateTriesOnce(t *testing.T) {
	const blocks, txs, ops, addrs, slots = 20, 6, 12, 6, 5
	for seed := range int64(20) {
		r := rand.New(rand.NewSource(seed))
		perTxDB := statedb.NewDatabase(database.NewMemoryDBManager(), nil)
		onceDisk := database.NewMemoryDBManager()
		onceDB := statedb.NewDatabase(onceDisk, &statedb.Config{Retention: statedb.RetentionConfig{ArchiveMode: true}})
		require.NoError(t, onceDB.Start(0))
		snaps := snapshot.New(onceDisk, onceDB, 1)
		snaps.Open(types.EmptyRootHash, 0, false) // wait until it is built

		root := types.EmptyRootHash
		for block := range uint64(blocks) {
			perTx, err := New(root, perTxDB, nil, nil)
			require.NoError(t, err)
			once, err := New(root, onceDB, snaps, nil)
			require.NoError(t, err)
			require.NotNil(t, once.snap)

			for range txs {
				revision := [2]int{perTx.Snapshot(), once.Snapshot()}
				for range ops {
					addr := common.BytesToAddress([]byte{byte(1 + r.Intn(addrs))})
					slot := common.BytesToHash([]byte{byte(1 + r.Intn(slots))})
					value := common.BytesToHash([]byte{byte(r.Intn(4))})
					op := r.Intn(10)
					for _, s := range []*StateDB{perTx, once} {
						switch {
						case op == 0:
							s.SelfDestruct(addr)
						case op == 1 && s.GetNonce(addr) == 0:
							s.CreateSmartContractAccount(addr, params.CodeFormatEVM, params.Rules{})
						case op == 2 && !s.Exist(addr):
							s.CreateEOA(addr, false, accountkey.NewAccountKeyLegacy())
							s.AddBalance(addr, common.Big1)
						case op > 2 && s.IsProgramAccount(addr):
							s.SetNonce(addr, 1)
							s.SetState(addr, slot, value)
						}
					}
					require.Equal(t, perTx.Exist(addr), once.Exist(addr))
					require.Equal(t, perTx.GetBalance(addr), once.GetBalance(addr))
					require.Equal(t, perTx.GetState(addr, slot), once.GetState(addr, slot))
					require.Equal(t, perTx.GetCommittedState(addr, slot), once.GetCommittedState(addr, slot))
				}
				if r.Intn(3) == 0 {
					perTx.RevertToSnapshot(revision[0])
					once.RevertToSnapshot(revision[1])
				}
				perTx.IntermediateRoot(true)
				once.Finalise(true)
				if r.Intn(4) == 0 {
					// The changes of the original must not reach the copy.
					dropped := once
					once = once.Copy()
					for i := range byte(addrs) {
						dropped.SelfDestruct(common.BytesToAddress([]byte{1 + i}))
					}
					dropped.IntermediateRoot(true)
				}
			}
			root = once.IntermediateRoot(true)
			require.Equal(t, perTx.IntermediateRoot(true), root, "seed %d block %d", seed, block)

			committed, err := perTx.Commit(true)
			require.NoError(t, err)
			require.Equal(t, root, committed)
			require.NoError(t, once.CommitBlock(block, false))
			require.NoError(t, snaps.Verify(root), "seed %d block %d", seed, block)
		}
		onceDB.Stop(blocks)
	}
}

// uncoveredSnapshot is a snapshot whose generation has not reached any account.
type uncoveredSnapshot struct{ snapshot.Snapshot }

func (uncoveredSnapshot) Account(common.Hash) (account.Account, error) {
	return nil, snapshot.ErrNotCoveredYet
}

func (uncoveredSnapshot) Storage(common.Hash, common.Hash) ([]byte, error) {
	return nil, snapshot.ErrNotCoveredYet
}

// TestReadUncoveredSnapshot checks that what the snapshot does not cover is read
// from the tries.
func TestReadUncoveredSnapshot(t *testing.T) {
	db := statedb.NewDatabase(database.NewMemoryDBManager(), nil)
	s, err := New(types.EmptyRootHash, db, nil, nil)
	require.NoError(t, err)
	addr, slot, value := common.HexToAddress("0x1"), common.HexToHash("0x2"), common.HexToHash("0x3")
	s.CreateSmartContractAccount(addr, params.CodeFormatEVM, params.Rules{})
	s.SetNonce(addr, 7)
	s.SetState(addr, slot, value)
	root, err := s.Commit(false)
	require.NoError(t, err)

	s, err = New(root, db, nil, nil)
	require.NoError(t, err)
	s.snap = uncoveredSnapshot{}
	assert.Equal(t, uint64(7), s.GetNonce(addr))
	assert.Equal(t, value, s.GetState(addr, slot))
	assert.False(t, s.Exist(common.HexToAddress("0x4")))
	assert.NoError(t, s.Error())
}

// writeCountingTrie counts the writes to a trie, and fails them with err if it is set.
type writeCountingTrie struct {
	statedb.StateTrie
	writes int
	err    error
}

func (t *writeCountingTrie) TryUpdate(key, value []byte) error {
	t.writes++
	if t.err != nil {
		return t.err
	}
	return t.StateTrie.TryUpdate(key, value)
}

// TestCommitWritesOnce checks that a commit writes into the tries only what the
// root computed before it has not.
func TestCommitWritesOnce(t *testing.T) {
	s := NewMemory()
	tr := &writeCountingTrie{StateTrie: s.trie}
	s.trie = tr
	for i := range byte(10) {
		s.AddBalance(common.BytesToAddress([]byte{1 + i}), common.Big1)
	}
	s.IntermediateRoot(true)
	assert.Equal(t, 10, tr.writes)

	s.AddBalance(common.HexToAddress("0x1"), common.Big1)
	_, _, accounts, err := s.prepareCommit(true)
	require.NoError(t, err)
	assert.Equal(t, 11, tr.writes)
	assert.Len(t, accounts, 10)
}

// TestCommitFailedWrite checks that a commit fails if it cannot write into the tries.
func TestCommitFailedWrite(t *testing.T) {
	s := NewMemory()
	s.trie = &writeCountingTrie{StateTrie: s.trie, err: errors.New("missing node")}
	s.AddBalance(common.HexToAddress("0x1"), common.Big1)
	_, err := s.Commit(true)
	assert.ErrorContains(t, err, "missing node")
}

// TestCommitKeepsDeleted checks that a commit does not write back an empty account
// that a finished transaction deleted.
func TestCommitKeepsDeleted(t *testing.T) {
	s := NewMemory()
	s.AddBalance(common.HexToAddress("0x1"), common.Big1)
	s.AddBalance(common.HexToAddress("0x2"), common.Big0)
	root := s.IntermediateRoot(true)
	committed, err := s.Commit(false)
	require.NoError(t, err)
	assert.Equal(t, root, committed)
}

// TestCopyInTransaction checks that a copy taken during a transaction commits the
// same state as the original.
func TestCopyInTransaction(t *testing.T) {
	s := NewMemory()
	contract, destructed := common.HexToAddress("0x1"), common.HexToAddress("0x2")
	s.CreateSmartContractAccount(contract, params.CodeFormatEVM, params.Rules{})
	s.CreateSmartContractAccount(destructed, params.CodeFormatEVM, params.Rules{})
	s.Finalise(true)
	s.SetState(contract, common.HexToHash("0x1"), common.HexToHash("0x2"))
	s.SelfDestruct(destructed)
	s.AddBalance(common.HexToAddress("0x3"), common.Big0)

	cpy := s.Copy()
	root, err := s.Commit(true)
	require.NoError(t, err)
	copied, err := cpy.Commit(true)
	require.NoError(t, err)
	assert.Equal(t, root, copied)
}

// TestCopyAfterCommit checks that a copy of a committed state does not read the
// snapshot of the state before the commit.
func TestCopyAfterCommit(t *testing.T) {
	disk := database.NewMemoryDBManager()
	db := statedb.NewDatabase(disk, &statedb.Config{Retention: statedb.RetentionConfig{ArchiveMode: true}})
	require.NoError(t, db.Start(0))
	defer db.Stop(0)
	snaps := snapshot.New(disk, db, 1)
	snaps.Open(types.EmptyRootHash, 0, false)

	s, err := New(types.EmptyRootHash, db, snaps, nil)
	require.NoError(t, err)
	require.NotNil(t, s.snap)
	addr := common.HexToAddress("0x1")
	s.AddBalance(addr, common.Big1)
	_, err = s.Commit(true)
	require.NoError(t, err)
	assert.Equal(t, common.Big1, s.Copy().GetBalance(addr))
}

// TestForEachStorage checks that the slots changed by the finished transactions and
// the current one are visited, and that the visit stops when it is told to.
func TestForEachStorage(t *testing.T) {
	var (
		s     = NewMemory()
		addr  = common.HexToAddress("0x1")
		slot  = func(i byte) common.Hash { return common.BytesToHash([]byte{i}) }
		visit = func() Storage {
			slots := make(Storage)
			s.ForEachStorage(addr, func(key, value common.Hash) bool {
				slots[key] = value
				return true
			})
			return slots
		}
	)
	s.CreateSmartContractAccount(addr, params.CodeFormatEVM, params.Rules{})
	s.SetNonce(addr, 1)
	s.SetState(addr, slot(1), slot(1))
	s.SetState(addr, slot(2), slot(1))
	s.IntermediateRoot(true)
	s.SetState(addr, slot(2), slot(2))
	s.Finalise(true)
	s.SetState(addr, slot(1), common.Hash{})
	s.SetState(addr, slot(3), slot(3))
	assert.Equal(t, Storage{slot(2): slot(2), slot(3): slot(3)}, visit())

	visited := 0
	s.ForEachStorage(addr, func(_, _ common.Hash) bool {
		visited++
		return false
	})
	assert.Equal(t, 1, visited)
}

// TestDumpKeepsNoObjects checks that a dump does not load the accounts into the state.
func TestDumpKeepsNoObjects(t *testing.T) {
	s := NewMemory()
	addr := common.HexToAddress("0x1")
	s.CreateSmartContractAccount(addr, params.CodeFormatEVM, params.Rules{})
	s.SetNonce(addr, 1)
	s.SetState(addr, common.HexToHash("0x1"), common.HexToHash("0x2"))
	s.IntermediateRoot(true)
	pending := s.RawDump()
	require.Len(t, pending.Accounts[common.Bytes2Hex(addr[:])].Storage, 1)

	root, err := s.Commit(true)
	require.NoError(t, err)
	s, err = New(root, s.db, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, pending, s.RawDump())
	assert.Empty(t, s.stateObjects)
}

// TestRevertUpdateKey checks that a key update is reverted.
func TestRevertUpdateKey(t *testing.T) {
	s := NewMemory()
	addr := common.HexToAddress("0x1")
	s.CreateEOA(addr, false, accountkey.NewAccountKeyLegacy())
	s.IncNonce(addr)
	root := s.IntermediateRoot(true)

	revision := s.Snapshot()
	require.NoError(t, s.UpdateKey(addr, accountkey.NewAccountKeyFail(), 0))
	assert.Equal(t, accountkey.AccountKeyTypeFail, s.GetKey(addr).Type())
	s.RevertToSnapshot(revision)
	assert.Equal(t, accountkey.AccountKeyTypeLegacy, s.GetKey(addr).Type())
	assert.Equal(t, root, s.IntermediateRoot(true))
}

// brokenTrie is a trie whose iterators cannot read their first node.
type brokenTrie struct{ statedb.StateTrie }

type brokenIterator struct{ statedb.NodeIterator }

func (brokenTrie) NodeIterator([]byte) statedb.NodeIterator { return brokenIterator{} }
func (t brokenTrie) Copy() statedb.StateTrie                { return t }
func (brokenIterator) Next(bool) bool                       { return false }
func (brokenIterator) Error() error                         { return errors.New("missing node") }

// TestBrokenIterationSurfaces checks that an iteration that cannot read the whole
// trie leaves an error.
func TestBrokenIterationSurfaces(t *testing.T) {
	addr := common.HexToAddress("0x1")
	for name, visit := range map[string]func(*StateDB) error{
		"accounts": func(s *StateDB) error {
			s.ForEachAccount(func(common.Address, account.Account) {})
			return s.Error()
		},
		"storage": func(s *StateDB) error {
			s.ForEachStorage(addr, func(_, _ common.Hash) bool { return true })
			return s.Error()
		},
		"range": func(s *StateDB) error {
			_, _, err := s.StorageRange(addr, nil, 10)
			return err
		},
		"dump": func(s *StateDB) error {
			s.RawDump()
			return s.Error()
		},
	} {
		s := NewMemory()
		s.CreateSmartContractAccount(addr, params.CodeFormatEVM, params.Rules{})
		s.trie = brokenTrie{s.trie}
		so := s.getStateObject(addr)
		so.storageTrie = brokenTrie{so.getStorageTrie()}
		assert.ErrorContains(t, visit(s), "missing node", name)
	}
}
