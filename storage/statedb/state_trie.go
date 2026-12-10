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

package statedb

import (
	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/rlp"
)

// StateTrie is the account or storage trie of a state.
type StateTrie interface {
	// GetKey returns the sha3 preimage of a hashed key that was previously used
	// to store a value.
	//
	// TODO(fjl): remove this when secureTrie is removed
	GetKey([]byte) []byte
	// TryGet returns the value for key stored in the trie. The value bytes must
	// not be modified by the caller. If a node was not found in the database, a
	// trie.MissingNodeError is returned.
	TryGet(key []byte) ([]byte, error)
	// TryUpdate associates key with value in the trie. If value has length zero, any
	// existing value is deleted from the trie. The value bytes must not be modified
	// by the caller while they are stored in the trie. If a node was not found in the
	// database, a trie.MissingNodeError is returned.
	TryUpdate(key, value []byte) error
	TryUpdateWithKeys(key, hashKey, hexKey, value []byte) error
	// TryDelete removes any existing value for key from the trie. If a node was not
	// found in the database, a trie.MissingNodeError is returned.
	TryDelete(key []byte) error
	// Hash returns the root hash of the trie. It does not write to the database and
	// can be used even if the trie doesn't have one.
	Hash() common.Hash
	// UpdateStorageRoot sets the storage root of acc to the root hash of the trie,
	// which must be the storage trie of acc. It does not commit the trie.
	UpdateStorageRoot(acc account.ProgramAccount)
	// Commit writes all nodes to the trie's memory database, tracking the internal
	// and external (for account tries) references.
	Commit(onleaf LeafCallback) (common.Hash, error)
	// OpenStorage opens the storage trie of acc, the account of addr, with the
	// options of the trie, which must be an account trie. If acc is nil, the
	// storage trie is empty.
	OpenStorage(addr common.Address, acc account.ProgramAccount) (StateTrie, error)
	// NodeIterator returns an iterator that returns nodes of the trie. Iteration
	// starts at the key after the given start key.
	NodeIterator(startKey []byte) NodeIterator
	// Prove returns the encoded nodes of the Merkle proofs of the keys with
	// hashes, from the root down, for VerifyRangeProof.
	Prove(hashes ...[]byte) ([][]byte, error)
	// TryGetNode returns the encoded node at the compact-encoded path, and the
	// number of the nodes read from the database.
	TryGetNode(path []byte) ([]byte, int, error)
	// Copy returns an independent copy of the trie.
	Copy() StateTrie
	// DiffIterator returns an iterator over the leaves that are not in base, in
	// the order of their hashed keys.
	DiffIterator(base StateTrie) (*Iterator, error)
}

// OpenAccountTrie opens the account trie of root.
func (db *Database) OpenAccountTrie(root common.Hash, opts *TrieOpts) (StateTrie, error) {
	if dm := db.flat; dm != nil {
		tr, err := newFlatAccountTrie(dm, root, opts)
		if err != nil {
			return nil, err
		}
		return tr, nil
	}
	tr, err := newSecureTrie(root, db, opts)
	if err != nil {
		return nil, err
	}
	tr.trie.account = true
	return tr, nil
}

// referenceStorage references the storage trie of the account leaf from the
// account trie node parent holding it, so that the storage trie stays in
// memory as long as the node does.
func (db *Database) referenceStorage(_ [][]byte, _ []byte, leaf []byte, parent common.ExtHash, _ int) error {
	serializer := account.NewAccountSerializer()
	if err := rlp.DecodeBytes(leaf, serializer); err != nil {
		logger.Warn("RLP decode failed", "err", err, "leaf", string(leaf))
		return nil
	}
	if pa := account.GetProgramAccount(serializer.GetAccount()); pa != nil {
		if pa.GetStorageRoot() != emptyTrieEntry {
			db.referenceChild(pa.GetStorageRootExt(), parent)
		}
	}
	return nil
}

// OpenStorageTrie opens the storage trie of acc without its account trie. If acc
// is nil, the storage trie is empty. The flat trie has no such trie: use
// StateTrie.OpenStorage.
func (db *Database) OpenStorageTrie(acc account.ProgramAccount) (StateTrie, error) {
	if db.flat != nil {
		return nil, errFlatTrieUnsupported
	}
	return newSecureStorageTrie(storageRootOf(acc), db, nil)
}

// storageRootOf returns the hash the storage trie of acc is stored by, or the zero
// hash if acc is nil.
func storageRootOf(acc account.ProgramAccount) common.ExtHash {
	if acc == nil {
		return common.ExtHash{}
	}
	return acc.GetStorageRootExt()
}

// CheckMerkleState returns the error of opening the Merkle account trie of
// root, even if the flat trie is used.
func (db *Database) CheckMerkleState(root common.Hash) error {
	_, err := newSecureTrie(root, db, nil)
	return err
}
