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
	"fmt"

	"github.com/kaiachain/kaia/common"
)

// StateTrie is the account or storage trie of a state.
type StateTrie interface {
	// GetKey returns the sha3 preimage of a hashed key that was previously used
	// to store a value.
	//
	// TODO(fjl): remove this when SecureTrie is removed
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
	// HashExt returns the root hash of the trie. It does not write to the database and
	// can be used even if the trie doesn't have one.
	HashExt() common.ExtHash
	// CommitExt writes all nodes to the trie's memory database, tracking the internal
	// and external (for account tries) references.
	CommitExt(onleaf LeafCallback) (common.ExtHash, error)
	// NodeIterator returns an iterator that returns nodes of the trie. Iteration
	// starts at the key after the given start key.
	NodeIterator(startKey []byte) NodeIterator
	// TryGetNode returns the encoded node at the compact-encoded path, and the
	// number of nodes resolved to reach it.
	TryGetNode(path []byte) ([]byte, int, error)
	// Prove writes the Merkle proof of the hashed key to proofDb.
	Prove(key []byte, fromLevel uint, proofDb ProofDBWriter) error
	// ProveRange returns the Merkle proof of the hashed keys origin and, unless
	// it is zero, last.
	ProveRange(origin, last common.Hash) ([][]byte, error)
	// DiffIterator returns an iterator over the leaves that are not in base, in
	// the order of their hashed keys.
	DiffIterator(base StateTrie) (*Iterator, error)
}

// OpenAccountTrie opens the account trie of root. With the flat trie, it sets
// opts for the storage tries of the state to read through the account trie.
func (db *Database) OpenAccountTrie(root common.Hash, opts *TrieOpts) (StateTrie, error) {
	dm := db.FlatTrie()
	if dm == nil {
		return NewSecureTrie(root, db, opts)
	}
	tr, err := NewFlatAccountTrie(dm, root, opts)
	if err != nil {
		return nil, err
	}
	if opts != nil {
		opts.AccountTrie = tr
	}
	return tr, nil
}

// OpenStorageTrie opens the storage trie of root of the account of addr.
func (db *Database) OpenStorageTrie(addr common.Address, root common.ExtHash, opts *TrieOpts) (StateTrie, error) {
	if dm := db.FlatTrie(); dm != nil {
		return NewFlatStorageTrie(dm, addr, root.Unextend(), opts)
	}
	return NewSecureStorageTrie(root, db, opts)
}

// CopyTrie returns an independent copy of t.
func CopyTrie(t StateTrie) StateTrie {
	switch t := t.(type) {
	case *SecureTrie:
		return t.Copy()
	case *FlatAccountTrie:
		return t
	case *FlatStorageTrie:
		return t
	default:
		panic(fmt.Errorf("unknown trie type %T", t))
	}
}

// CheckMerkleState returns the error of opening the Merkle account trie of
// root, even if the flat trie is used.
func (db *Database) CheckMerkleState(root common.Hash) error {
	_, err := NewSecureTrie(root, db, nil)
	return err
}
