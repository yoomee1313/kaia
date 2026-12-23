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
// This file is derived from core/state/state_object.go (2018/06/04).
// Modified and improved for the klaytn development.
// Modified and improved for the Kaia development.

package state

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"sync/atomic"
	"time"

	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/blockchain/types/accountkey"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/kerrors"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/statedb"
)

var emptyCodeHash = crypto.Keccak256(nil)

var errAccountDoesNotExist = errors.New("account does not exist")

type Code []byte

func (c Code) String() string {
	return string(c) // strings.Join(Disassemble(self), " ")
}

type Storage map[common.Hash]common.Hash

func (s Storage) String() (str string) {
	for key, value := range s {
		str += fmt.Sprintf("%X : %X\n", key, value)
	}

	return
}

func (s Storage) Copy() Storage {
	cpy := make(Storage)
	maps.Copy(cpy, s)

	return cpy
}

// stateObject represents a Kaia account which is being modified.
//
// The usage pattern is as follows:
// First you need to obtain a state object.
// Account values can be accessed and modified through the object.
// Finally, StateDB.Commit writes the modified storage trie into a database.
type stateObject struct {
	address  common.Address
	addrHash common.Hash // hash of the address of the account
	account  account.Account
	db       *StateDB

	// DB error.
	// State objects are used by the consensus core and VM which are
	// unable to deal with database-level errors. Any error that occurs
	// during a database read is memoized here and will eventually be returned
	// by StateDB.Commit.
	dbErr error

	// Write caches.
	storageTrie statedb.StateTrie // storage trie, which becomes non-nil on first access
	code        Code              // contract bytecode, which gets set when code is loaded

	originStorage  Storage // Slots as they are in the storage trie
	pendingStorage Storage // Slots changed by the finished transactions, not in the storage trie yet
	dirtyStorage   Storage // Slots changed by the current transaction
	fakeStorage    Storage // Fake storage which constructed by caller for debugging purpose.

	// Slots this block changed in the storage trie, for its snapshot diff layer.
	// By the commit pendingStorage is already empty, and originStorage also has the
	// slots only read. To be removed once every block takes its changed slots from
	// its block access list (EIP-7928).
	snapStorage Storage

	// Cache flags.
	// When an object is marked self-destructed it will be delete from the trie
	// during the "update" phase of the state transition.
	dirtyCode bool // true if the code was updated

	// Flag whether the account was marked as self-destructed. The self-destructed account
	// is still accessible in the scope of same transaction.
	selfDestructed bool

	// Flag whether the account was marked as deleted. A self-destructed account
	// or an account that is considered as empty will be marked as deleted at
	// the end of transaction and no longer accessible anymore.
	deleted bool

	// Flag whether the object replaced another one at its address in this block. The
	// storage of the other is gone, though the snapshot of the parent still has it.
	recreated bool

	// Flag whether the object was created in the current transaction
	created bool

	// What is left to do with the changes of the finished transactions.
	writeState writeState

	encoded atomic.Value // RLP-encoded data
}

// writeState is what is left to do with the changes of a stateObject:
//
//	unchanged --Finalise--> needsTrieUpdate --updateTries--> needsCommit --commit--> unchanged
//
// A transaction that changes the object again takes it back to needsTrieUpdate.
type writeState uint8

const (
	unchanged       writeState = iota // nothing
	needsTrieUpdate                   // to be written into the tries, and committed
	needsCommit                       // in the tries, to be committed
)

type encodedData struct {
	err         error  // RLP-encoding error from stateObjectEncoder
	data        []byte // RLP-encoded stateObject
	trieHashKey []byte // hash of key used to update trie
	trieHexKey  []byte // hex string of tireHashKey
}

// empty returns whether the account is considered empty.
func (s *stateObject) empty() bool {
	return s.account.Empty()
}

// newObject creates a state object.
func newObject(db *StateDB, address common.Address, data account.Account) *stateObject {
	return &stateObject{
		db:             db,
		address:        address,
		addrHash:       crypto.Keccak256Hash(address[:]),
		account:        data,
		originStorage:  make(Storage),
		pendingStorage: make(Storage),
		snapStorage:    make(Storage),
		dirtyStorage:   make(Storage),
	}
}

// EncodeRLP implements rlp.Encoder.
func (c *stateObject) EncodeRLP(w io.Writer) error {
	// State objects are RLP encoded with ExtHash preserved.
	serializer := account.NewAccountSerializerExtWithAccount(c.account)
	return rlp.Encode(w, serializer)
}

// setError remembers the first non-nil error it is called with and reports
// it to the owning StateDB, so that a storage or code read failure of any
// object surfaces in StateDB.Error() like an account trie read failure.
func (s *stateObject) setError(err error) {
	if err == nil {
		return
	}
	if s.dbErr == nil {
		s.dbErr = err
	}
	s.db.setError(err)
}

func (s *stateObject) markSelfdestructed() {
	s.selfDestructed = true
}

func (s *stateObject) touch() {
	s.db.journal.append(touchChange{
		account: &s.address,
	})
	if s.address == ripemd {
		// Explicitly put it in the dirty-cache, which is otherwise generated from
		// flattened journals.
		s.db.journal.dirty(s.address)
	}
}

func (s *stateObject) getStorageTrie() statedb.StateTrie {
	if s.storageTrie == nil {
		if acc := account.GetProgramAccount(s.account); acc != nil {
			var err error
			s.storageTrie, err = s.db.trie.OpenStorage(s.address, acc.GetStorageRoot())
			if err != nil {
				s.storageTrie, _ = s.db.trie.OpenStorage(s.address, common.ExtHash{})
				s.setError(fmt.Errorf("can't create storage trie: %v", err))
			}
		} else {
			// not a contract account, just returns the empty trie.
			s.storageTrie, _ = s.db.trie.OpenStorage(s.address, common.ExtHash{})
		}
	}
	return s.storageTrie
}

// GetState retrieves a value from the account storage trie.
func (s *stateObject) GetState(key common.Hash) common.Hash {
	// If we have a dirty value for this state entry, return it
	value, dirty := s.dirtyStorage[key]
	if dirty {
		return value
	}
	// Otherwise return the entry's original value
	return s.GetCommittedState(key)
}

// GetCommittedState returns the value of a slot before the current transaction.
func (s *stateObject) GetCommittedState(key common.Hash) common.Hash {
	// If a finished transaction changed the slot, return that value
	if value, pending := s.pendingStorage[key]; pending {
		return value
	}
	// If we have the original value cached, return that
	value, cached := s.originStorage[key]
	if cached {
		return value
	}
	// The slots set since the account was recreated are above, and those of the
	// account it replaced are gone.
	if s.recreated {
		return common.Hash{}
	}
	// Track the amount of time wasted on reading the storage trie
	var (
		enc   []byte
		err   error
		meter *time.Duration
	)
	readStart := time.Now()
	if EnabledExpensive {
		// If the snap is 'under construction', the first lookup may fail. If that
		// happens, we don't want to double-count the time elapsed. Thus this
		// dance with the metering.
		defer func(start time.Time) {
			if meter != nil {
				*meter += time.Since(readStart)
			}
		}(time.Now())
	}
	if s.db.snap != nil {
		if EnabledExpensive {
			meter = &s.db.SnapshotStorageReads
		}
		enc, err = s.db.snap.Storage(s.addrHash, crypto.Keccak256Hash(key.Bytes()))
	}
	// If the snapshot is unavailable or reading from it fails, load from the database.
	if s.db.snap == nil || err != nil {
		if EnabledExpensive {
			if meter != nil {
				// If we already spent time checking the snapshot, account for it
				// and reset the readStart
				*meter += time.Since(readStart)
				readStart = time.Now()
			}
			meter = &s.db.StorageReads
		}
		// Load from DB in case it is missing.
		if enc, err = s.getStorageTrie().TryGet(key[:]); err != nil {
			s.setError(err)
			return common.Hash{}
		}
	}
	if len(enc) > 0 {
		_, content, _, err := rlp.Split(enc)
		if err != nil {
			s.setError(err)
		}
		value.SetBytes(content)
	}
	s.originStorage[key] = value
	return value
}

// SetState updates a value in account trie.
func (s *stateObject) SetState(key, value common.Hash) {
	// If the new value is the same as old, don't set
	prev := s.GetState(key)
	if prev == value {
		return
	}
	// New value is different, update and journal the change
	s.db.journal.append(storageChange{
		account:  &s.address,
		key:      key,
		prevalue: prev,
	})
	s.setState(key, value)
}

// SetStorage replaces the entire state storage with the given one.
//
// After this function is called, all original state will be ignored and state
// lookup only happens in the fake state storage.
//
// Note this function should only be used for debugging purpose.
func (s *stateObject) SetStorage(storage map[common.Hash]common.Hash) {
	// Allocate fake storage if it's nil.
	if s.fakeStorage == nil {
		s.fakeStorage = make(Storage)
	}
	maps.Copy(s.fakeStorage, storage)
	// Don't bother journal since this function should only be used for
	// debugging and the `fake` storage won't be committed to database.
}

// IsContractAccount returns true is the account has a non-empty codeHash.
func (s *stateObject) IsContractAccount() bool {
	acc := account.GetProgramAccount(s.account)
	if acc != nil && !bytes.Equal(acc.GetCodeHash(), emptyCodeHash) {
		return true
	}
	return false
}

// IsContractAvailable returns true if the account has a smart contract code hash and didn't self-destruct
func (s *stateObject) IsContractAvailable() bool {
	acc := account.GetProgramAccount(s.account)
	if acc != nil && !bytes.Equal(acc.GetCodeHash(), emptyCodeHash) && !s.selfDestructed {
		return true
	}
	return false
}

// IsProgramAccount returns true if the account implements ProgramAccount.
func (s *stateObject) IsProgramAccount() bool {
	return account.GetProgramAccount(s.account) != nil
}

func (s *stateObject) GetKey() accountkey.AccountKey {
	if ak := account.GetAccountWithKey(s.account); ak != nil {
		return ak.GetKey()
	}
	return accountkey.NewAccountKeyLegacy()
}

func (s *stateObject) setState(key, value common.Hash) {
	s.dirtyStorage[key] = value
}

func (s *stateObject) UpdateKey(newKey accountkey.AccountKey, currentBlockNumber uint64) error {
	return s.account.UpdateKey(newKey, currentBlockNumber)
}

// finalise ends the current transaction for the storage: its changes become
// changes of a finished transaction.
func (s *stateObject) finalise() {
	maps.Copy(s.pendingStorage, s.dirtyStorage)
	clear(s.dirtyStorage)
}

// updateStorageTrie writes the storage changes of the finished transactions into
// the object's storage trie.
func (s *stateObject) updateStorageTrie() statedb.StateTrie {
	// Track the amount of time wasted on updating the storage trie
	if EnabledExpensive {
		defer func(start time.Time) { s.db.StorageUpdates += time.Since(start) }(time.Now())
	}
	// Insert all the pending updates into the trie
	tr := s.getStorageTrie()
	for key, value := range s.pendingStorage {
		delete(s.pendingStorage, key)

		// Skip noop changes, persist actual changes
		if value == s.originStorage[key] {
			continue
		}
		s.originStorage[key] = value
		s.snapStorage[key] = value

		if v := encodeSlot(value); v == nil {
			s.setError(tr.TryDelete(key[:]))
		} else {
			s.setError(tr.TryUpdate(key[:], v))
		}
	}
	return tr
}

// encodeSlot returns the value of a slot as the storage trie and the snapshot keep
// it, or nil if the slot is deleted.
func encodeSlot(value common.Hash) []byte {
	if (value == common.Hash{}) {
		return nil
	}
	// Encoding []byte cannot fail, ok to ignore the error.
	v, _ := rlp.EncodeToBytes(bytes.TrimLeft(value[:], "\x00"))
	return v
}

// updateStorageRoot sets the storage trie root to the newly updated one.
func (s *stateObject) updateStorageRoot() {
	if acc := account.GetProgramAccount(s.account); acc != nil {
		// Track the amount of time wasted on hashing the storage trie
		if EnabledExpensive {
			defer func(start time.Time) { s.db.StorageHashes += time.Since(start) }(time.Now())
		}
		acc.SetStorageRoot(s.storageTrie.HashExt())
	}
}

// prepareStorageTrie writes the storage changes of the object to its storage
// trie and sets the root of the trie in the account, and returns the trie to
// commit, or nil if the object is not a program account.
func (s *stateObject) prepareStorageTrie() (statedb.StateTrie, error) {
	s.finalise()
	s.updateStorageTrie()
	if s.dbErr != nil {
		return nil, s.dbErr
	}
	if account.GetProgramAccount(s.account) == nil {
		return nil, nil
	}
	s.updateStorageRoot()
	return s.storageTrie, nil
}

// AddBalance adds amount to c's balance.
// It is used to add funds to the destination account of a transfer.
func (s *stateObject) AddBalance(amount *big.Int) {
	// EIP158: We must check emptiness for the objects such that the account
	// clearing (0,0,0 objects) can take effect.
	if amount.Sign() == 0 {
		if s.empty() {
			s.touch()
		}

		return
	}
	s.SetBalance(new(big.Int).Add(s.Balance(), amount))
}

// SubBalance removes amount from c's balance.
// It is used to remove funds from the origin account of a transfer.
func (s *stateObject) SubBalance(amount *big.Int) {
	if amount.Sign() == 0 {
		return
	}
	s.SetBalance(new(big.Int).Sub(s.Balance(), amount))
}

func (s *stateObject) SetBalance(amount *big.Int) {
	s.db.journal.append(balanceChange{
		account: &s.address,
		prev:    new(big.Int).Set(s.account.GetBalance()),
	})
	s.setBalance(amount)
}

func (s *stateObject) setBalance(amount *big.Int) {
	s.account.SetBalance(amount)
}

// Return the gas back to the origin. Used by the Virtual machine or Closures
func (s *stateObject) ReturnGas(gas *big.Int) {}

func (s *stateObject) deepCopy(db *StateDB) *stateObject {
	stateObject := newObject(db, s.address, s.account.DeepCopy())
	if s.storageTrie != nil {
		stateObject.storageTrie = s.storageTrie.Copy()
	}
	stateObject.code = s.code
	stateObject.dirtyStorage = s.dirtyStorage.Copy()
	stateObject.pendingStorage = s.pendingStorage.Copy()
	stateObject.snapStorage = s.snapStorage.Copy()
	stateObject.originStorage = s.originStorage.Copy()
	stateObject.selfDestructed = s.selfDestructed
	stateObject.dirtyCode = s.dirtyCode
	stateObject.deleted = s.deleted
	stateObject.recreated = s.recreated
	stateObject.writeState = s.writeState
	return stateObject
}

//
// Attribute accessors
//

// Returns the address of the contract/account
func (s *stateObject) Address() common.Address {
	return s.address
}

// Code returns the contract code associated with this object, if any.
func (s *stateObject) Code() []byte {
	if s.code != nil {
		return s.code
	}
	if bytes.Equal(s.CodeHash(), emptyCodeHash) {
		return nil
	}
	code, err := s.db.db.ContractCode(common.BytesToHash(s.CodeHash()))
	if err != nil {
		s.setError(fmt.Errorf("can't load code hash %x: %v", s.CodeHash(), err))
	}
	s.code = code
	return code
}

// CodeSize returns the size of the contract code associated with this object,
// or zero if none. This method is an almost mirror of Code, but uses a cache
// inside the database to avoid loading codes seen recently.
func (s *stateObject) CodeSize() int {
	if s.code != nil {
		return len(s.code)
	}
	if bytes.Equal(s.CodeHash(), emptyCodeHash) {
		return 0
	}
	size, err := s.db.db.ContractCodeSize(common.BytesToHash(s.CodeHash()))
	if err != nil {
		s.setError(fmt.Errorf("can't load code size %x: %v", s.CodeHash(), err))
	}
	return size
}

func (s *stateObject) SetCode(codeHash common.Hash, code []byte) error {
	prevcode := s.Code()
	s.db.journal.append(codeChange{
		account:  &s.address,
		prevhash: s.CodeHash(),
		prevcode: prevcode,
	})
	return s.setCode(codeHash, code)
}

func (s *stateObject) setCode(codeHash common.Hash, code []byte) error {
	acc := account.GetProgramAccount(s.account)
	if acc == nil {
		logger.Error("setCode() should be called only to a ProgramAccount!", "account address", s.address)
		return kerrors.ErrNotProgramAccount
	}
	s.code = code
	acc.SetCodeHash(codeHash[:])
	s.dirtyCode = true
	return nil
}

// SetCodeInfo journals the previous CodeInfo so it is restored on revert.
func (s *stateObject) SetCodeInfo(codeInfo params.CodeInfo) {
	acc := account.GetProgramAccount(s.account)
	if acc == nil {
		logger.Error("SetCodeInfo() should be called only to a ProgramAccount!", "account address", s.address)
		return
	}
	s.db.journal.append(codeInfoChange{
		account:      &s.address,
		prevCodeInfo: params.NewCodeInfo(acc.GetCodeFormat(), acc.GetVmVersion()),
	})
	s.setCodeInfo(codeInfo)
}

func (s *stateObject) setCodeInfo(codeInfo params.CodeInfo) {
	if acc := account.GetProgramAccount(s.account); acc != nil {
		acc.SetCodeInfo(codeInfo)
	}
}

// IncNonce increases the nonce of the account by one with making a journal of the previous nonce.
func (s *stateObject) IncNonce() {
	nonce := s.account.GetNonce()
	s.db.journal.append(nonceChange{
		account: &s.address,
		prev:    nonce,
	})
	s.setNonce(nonce + 1)
}

func (s *stateObject) SetNonce(nonce uint64) {
	s.db.journal.append(nonceChange{
		account: &s.address,
		prev:    s.account.GetNonce(),
	})
	s.setNonce(nonce)
}

func (s *stateObject) setNonce(nonce uint64) {
	s.account.SetNonce(nonce)
}

func (s *stateObject) CodeHash() []byte {
	if acc := account.GetProgramAccount(s.account); acc != nil {
		return acc.GetCodeHash()
	}
	return emptyCodeHash
}

func (s *stateObject) Balance() *big.Int {
	return s.account.GetBalance()
}

//func (self *stateObject) HumanReadable() bool {
//	return self.account.GetHumanReadable()
//}

func (s *stateObject) Nonce() uint64 {
	return s.account.GetNonce()
}

func (s *stateObject) Root() common.Hash {
	if acc := account.GetProgramAccount(s.account); acc != nil {
		return acc.GetStorageRoot().Unextend()
	}
	return common.Hash{}
}

// Never called, but must be present to allow stateObject to be used
// as a vm.Account interface that also satisfies the vm.ContractRef
// interface. Interfaces are awesome.
func (s *stateObject) Value() *big.Int {
	panic("Value on stateObject should never be called")
}
