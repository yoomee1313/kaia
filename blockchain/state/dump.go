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
// This file is derived from core/state/dump.go (2018/06/04).
// Modified and improved for the klaytn development.
// Modified and improved for the Kaia development.

package state

import (
	"encoding/json"
	"fmt"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/statedb"
)

type DumpAccount struct {
	Balance  string            `json:"balance"`
	Nonce    uint64            `json:"nonce"`
	Root     string            `json:"root"`
	CodeHash string            `json:"codeHash"`
	Code     string            `json:"code"`
	Storage  map[string]string `json:"storage"`
}

type Dump struct {
	Root     string                 `json:"root"`
	Accounts map[string]DumpAccount `json:"accounts"`
}

// RawDump returns the accounts in the account trie with their storage. It has the
// changes to self only once the root is computed. If the dump is incomplete, Error
// returns why.
func (self *StateDB) RawDump() Dump {
	dump := Dump{
		Root:     fmt.Sprintf("%x", self.trie.Hash()),
		Accounts: make(map[string]DumpAccount),
	}

	it := statedb.NewIterator(self.trie.NodeIterator(nil))
	for it.Next() {
		addr := self.trie.GetKey(it.Key)
		data, err := decodeAccount(it.Value)
		if err != nil {
			self.setError(err)
			break
		}
		// Only a live object has the storage that is not committed yet.
		obj := self.stateObjects[common.BytesToAddress(addr)]
		if obj == nil {
			obj = newObject(self, common.BytesToAddress(addr), data)
		}
		acc := DumpAccount{
			Balance:  data.GetBalance().String(),
			Nonce:    data.GetNonce(),
			Root:     common.Bytes2Hex([]byte{}),
			CodeHash: common.Bytes2Hex([]byte{}),
			Code:     common.Bytes2Hex([]byte{}),
			Storage:  make(map[string]string),
		}
		if pa := account.GetProgramAccount(data); pa != nil {
			acc.Root = common.Bytes2Hex(pa.GetStorageRoot().Bytes())
			acc.CodeHash = common.Bytes2Hex(pa.GetCodeHash())
			acc.Code = common.Bytes2Hex(obj.Code())
		} else {
			acc.Root = common.Bytes2Hex(types.EmptyRootHash.Bytes())
			acc.CodeHash = common.Bytes2Hex(emptyCodeHash)
		}
		storageTrie := obj.getStorageTrie()
		storageIt := statedb.NewIterator(storageTrie.NodeIterator(nil))
		for storageIt.Next() {
			acc.Storage[common.Bytes2Hex(storageTrie.GetKey(storageIt.Key))] = common.Bytes2Hex(storageIt.Value)
		}
		self.setError(storageIt.Err)
		dump.Accounts[common.Bytes2Hex(addr)] = acc
	}
	self.setError(it.Err)
	return dump
}

func (self *StateDB) Dump() []byte {
	json, err := json.MarshalIndent(self.RawDump(), "", "    ")
	if err != nil {
		logger.Error("Failed to encode the state dump", "err", err)
	}

	return json
}
