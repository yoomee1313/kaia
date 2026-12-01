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

package state

import (
	"bytes"
	"fmt"
	"math/big"
	"slices"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/rlp"
)

// AccessOverlay gives a state opened at the parent root of a block the values
// of the phases of the block access list of the block before a phase, so that
// the state is the one at the start of the phase without the list being
// applied up front. UseBALBefore makes one from a list.
type AccessOverlay interface {
	// Account returns the changes of the account made before the phase, nil
	// if there are none.
	Account(addr common.Address) *OverlayAccount
}

// OverlayAccount is the state of an account at the start of a phase relative
// to the parent state, as applying the changes of the earlier phases and
// finalising them would leave it.
type OverlayAccount struct {
	// Deleted is set if the last of the changes deleted the account.
	Deleted bool
	// Cleared is set if the storage of the parent is gone: the account was
	// deleted or recreated and then changed again.
	Cleared bool
	// Record is the whole account, encoded by account.AccountSerializer, if
	// one was recorded after the last deletion or recreation. It is required
	// if Cleared is set.
	Record []byte
	// Balance, Nonce and Code, if set, are the last values of these fields.
	Balance *big.Int
	Nonce   *uint64
	Code    []byte
	HasCode bool
	// Slot, if set, returns the last value written to a slot, and false if
	// the slot keeps its value of the parent, or none after Cleared.
	Slot func(slot common.Hash) (common.Hash, bool)
}

// SetAccessOverlay makes the state give the accounts it loads the values of
// o. The values are not written to the tries, so the state root of such a
// state is wrong: it is only for a phase that executes and records its
// accesses. It must be called before the state loads any account. A list
// that cannot be applied is reported by Error.
func (s *StateDB) SetAccessOverlay(o AccessOverlay) {
	s.overlay = o
}

// overlayAccount gives the values of the overlay to an account just loaded
// from the parent state, obj, nil if it did not exist. Its slots get theirs
// when they are read, see stateObject.GetCommittedState.
func (s *StateDB) overlayAccount(addr common.Address, obj *stateObject) *stateObject {
	o := s.overlay.Account(addr)
	if o == nil {
		return obj
	}
	if o.Deleted {
		s.snap.markDestructed(crypto.Keccak256Hash(addr[:]))
		if obj != nil {
			obj.deleted = true
		}
		return obj
	}
	if o.Cleared {
		// The storage of the parent is gone.
		s.snap.markDestructed(crypto.Keccak256Hash(addr[:]))
	}

	if o.Record != nil {
		ser := account.NewAccountSerializer()
		if err := rlp.DecodeBytes(o.Record, ser); err != nil {
			s.setError(err)
			return obj
		}
		acc := ser.GetAccount()
		if pa := account.GetProgramAccount(acc); pa != nil {
			var root common.ExtHash
			if obj != nil && !o.Cleared {
				if prev := account.GetProgramAccount(obj.account); prev != nil {
					root = prev.GetStorageRoot()
				}
			}
			pa.SetStorageRoot(root)
		}
		replaced := newObject(s, addr, acc)
		if obj != nil && !o.Cleared && bytes.Equal(obj.CodeHash(), replaced.CodeHash()) {
			replaced.code = obj.code
		}
		obj = replaced
		s.setStateObject(obj)
	} else if o.Cleared {
		s.setError(errBALMissingAccount)
		return obj
	}
	if obj == nil {
		s.setError(errBALNoAccount)
		return nil
	}

	if o.Balance != nil {
		obj.setBalance(new(big.Int).Set(o.Balance))
	}
	if o.Nonce != nil {
		obj.setNonce(*o.Nonce)
	}
	if o.HasCode {
		if err := obj.setCode(crypto.Keccak256Hash(o.Code), o.Code); err != nil {
			s.setError(err)
		}
	}
	obj.overlay = o.Slot
	return obj
}

// BALIndex holds the accounts of a block access list by address, for
// UseBALBefore. It is read only, so the phases of a block share it.
type BALIndex map[common.Address]*indexedAccount

type indexedAccount struct {
	changes *types.AccountChanges
	// storageWrites holds the indices that wrote a slot of the account,
	// sorted and unique, so the last one before an index is found without the
	// slots.
	storageWrites []uint32
}

func NewBALIndex(list *types.BlockAccessList) BALIndex {
	index := make(BALIndex, len(list.Accounts))
	for i := range list.Accounts {
		a := &list.Accounts[i]
		var writes []uint32
		for _, sc := range a.StorageChanges {
			for _, c := range sc.Changes {
				writes = append(writes, c.BlockAccessIndex)
			}
		}
		slices.Sort(writes)
		index[a.Address] = &indexedAccount{changes: a, storageWrites: slices.Compact(writes)}
	}
	return index
}

// UseBALBefore makes a state opened at the parent root see the values of the
// indices below k of a block access list, as after ApplyBALBefore, without
// applying the list up front: an account gets them when the state first loads
// it, and a slot when it is first read. So preparing a phase costs the
// accounts and slots it touches, found by binary search, not the whole list.
// See SetAccessOverlay for the use of such a state. It must be called before
// StartBAL.
func (s *StateDB) UseBALBefore(index BALIndex, k int) {
	s.SetAccessOverlay(balOverlay{index: index, k: uint32(k)})
}

type balOverlay struct {
	index BALIndex
	k     uint32
}

// countBefore returns how many of the entries, sorted by index, are below k.
func countBefore(n int, index func(int) uint32, k uint32) int {
	return sort.Search(n, func(i int) bool { return index(i) >= k })
}

// Account returns the changes of the account before the index, as
// applyAccount and Finalise would leave them.
func (o balOverlay) Account(addr common.Address) *OverlayAccount {
	ia := o.index[addr]
	if ia == nil {
		return nil
	}
	acc, _ := accountBefore(ia.changes, o.k, func() (uint32, bool) {
		n := countBefore(len(ia.storageWrites), func(i int) uint32 { return ia.storageWrites[i] }, o.k)
		if n == 0 {
			return 0, false
		}
		return ia.storageWrites[n-1], true
	})
	return acc
}

// AccountBefore returns the account at the start of index k relative to the
// parent state, from its changes alone, as a state given the list with
// UseBALBefore sees it; nil if no change of the account is before k. It finds
// the changes by binary search.
func AccountBefore(a *types.AccountChanges, k uint32) *OverlayAccount {
	acc, _ := accountBefore(a, k, func() (uint32, bool) { return lastSlotWriteBefore(a, k) })
	return acc
}

// accountBefore is AccountBefore given the last index below k that wrote a
// slot of the account. It also returns the index below which the changes are
// superseded, as AccountChanges.Reset does on the changes before k.
func accountBefore(a *types.AccountChanges, k uint32, lastSlotWrite func() (uint32, bool)) (*OverlayAccount, uint32) {
	fields := *a
	fields.StorageChanges = nil
	head := fields.Before(k)
	slotWrite, slotsWritten := lastSlotWrite()
	if !head.Changed() && !slotsWritten {
		return nil, 0
	}
	last, written := head.LastWriteIndex()
	if slotsWritten && (!written || slotWrite > last) {
		last, written = slotWrite, true
	}
	from, cleared, deleted := head.ResetAfter(last, written)
	out := &OverlayAccount{Deleted: deleted, Cleared: cleared}
	if deleted {
		return out, from
	}
	if n := len(head.AccountRecords); n > 0 && head.AccountRecords[n-1].BlockAccessIndex >= from {
		out.Record = head.AccountRecords[n-1].Account
	}
	if n := len(head.BalanceChanges); n > 0 && head.BalanceChanges[n-1].BlockAccessIndex >= from {
		out.Balance = head.BalanceChanges[n-1].PostBalance
	}
	if n := len(head.NonceChanges); n > 0 && head.NonceChanges[n-1].BlockAccessIndex >= from {
		nonce := head.NonceChanges[n-1].NewNonce
		out.Nonce = &nonce
	}
	if n := len(head.CodeChanges); n > 0 && head.CodeChanges[n-1].BlockAccessIndex >= from {
		out.Code, out.HasCode = head.CodeChanges[n-1].NewCode, true
	}
	if slotsWritten && slotWrite >= from {
		out.Slot = slotValue(a, k, from)
	}
	return out, from
}

// lastSlotWriteBefore returns the last index below k that wrote a slot of the
// account.
func lastSlotWriteBefore(a *types.AccountChanges, k uint32) (last uint32, written bool) {
	for _, sc := range a.StorageChanges {
		if n := countBefore(len(sc.Changes), func(i int) uint32 { return sc.Changes[i].BlockAccessIndex }, k); n > 0 {
			if idx := sc.Changes[n-1].BlockAccessIndex; !written || idx > last {
				last, written = idx, true
			}
		}
	}
	return last, written
}

// slotBefore returns the last value written to a slot below k and at or after
// from, and false if there is none.
func slotBefore(changes []types.StorageChange, k, from uint32) (common.Hash, bool) {
	n := countBefore(len(changes), func(j int) uint32 { return changes[j].BlockAccessIndex }, k)
	if n == 0 || changes[n-1].BlockAccessIndex < from {
		return common.Hash{}, false
	}
	return changes[n-1].NewValue, true
}

func slotValue(a *types.AccountChanges, k, from uint32) func(common.Hash) (common.Hash, bool) {
	return func(slot common.Hash) (common.Hash, bool) {
		writes := a.StorageChanges
		i := sort.Search(len(writes), func(i int) bool { return bytes.Compare(writes[i].Slot[:], slot[:]) >= 0 })
		if i == len(writes) || writes[i].Slot != slot {
			return common.Hash{}, false
		}
		return slotBefore(writes[i].Changes, k, from)
	}
}

// preparedAccount is the part of applying the changes of an account that does
// not touch the state, so that accounts can be prepared in parallel.
type preparedAccount struct {
	a    *types.AccountChanges
	k    uint32
	from uint32
	o    *OverlayAccount // nil if no change of the account is below k
	acc  account.Account // the decoded o.Record, if any
	err  error
}

// prepareAccount prepares the changes of a below the index k.
func prepareAccount(a *types.AccountChanges, k uint32) preparedAccount {
	p := preparedAccount{a: a, k: k}
	p.o, p.from = accountBefore(a, k, func() (uint32, bool) { return lastSlotWriteBefore(a, k) })
	if p.o != nil && p.o.Record != nil {
		ser := account.NewAccountSerializer()
		if p.err = rlp.DecodeBytes(p.o.Record, ser); p.err == nil {
			p.acc = ser.GetAccount()
		}
	}
	return p
}

// install writes the prepared changes to w.
func (p *preparedAccount) install(w Writer) error {
	o := p.o
	if p.err != nil {
		return p.err
	}
	if o == nil {
		return nil
	}
	addr := p.a.Address
	if o.Deleted {
		if w.Exist(addr) {
			w.SelfDestruct(addr)
		}
		return nil
	}

	if p.acc != nil {
		w.SetAccount(addr, p.acc, o.Cleared)
	} else if o.Cleared {
		return errBALMissingAccount
	}
	if !w.Exist(addr) {
		return errBALNoAccount
	}

	// Every change of a field is recorded, so the last one in range is the
	// final value, consistent with the whole account record if there is one.
	if o.Balance != nil {
		w.SetBalance(addr, o.Balance)
	}
	if o.Nonce != nil {
		w.SetNonce(addr, *o.Nonce)
	}
	if o.HasCode {
		if err := w.ApplyCode(addr, o.Code); err != nil {
			return err
		}
	}
	if o.Slot != nil {
		for _, sc := range p.a.StorageChanges {
			if v, ok := slotBefore(sc.Changes, p.k, p.from); ok {
				w.SetState(addr, sc.Slot, v)
			}
		}
	}
	return nil
}

// ApplyBALBeforeParallel is ApplyBALBefore with the accounts prepared, their
// objects loaded from the Prestate, and their storage tries updated on the
// given number of goroutines, see FinaliseParallel.
func ApplyBALBeforeParallel(s *StateDB, list *types.BlockAccessList, k int, workers int) error {
	prepared := make([]preparedAccount, len(list.Accounts))
	addrs := make([]common.Address, len(list.Accounts))
	var (
		wg   sync.WaitGroup
		next atomic.Int64
	)
	for range max(1, workers) {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < len(prepared); i = int(next.Add(1) - 1) {
				prepared[i] = prepareAccount(&list.Accounts[i], uint32(k))
				addrs[i] = list.Accounts[i].Address
			}
		})
	}
	wg.Wait()
	s.LoadFromPrestate(addrs, workers)
	for i := range prepared {
		if err := prepared[i].install(s); err != nil {
			return fmt.Errorf("account %s: %w", addrs[i].Hex(), err)
		}
	}
	s.FinaliseParallel(true, true, workers)
	return nil
}
