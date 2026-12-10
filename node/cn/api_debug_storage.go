// Modifications Copyright 2024 The Kaia Authors
// Modifications Copyright 2018 The klaytn Authors
// Copyright 2015 The go-ethereum Authors
// This file is part of go-ethereum.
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
// This file is derived from eth/api.go (2018/06/04).
// Modified and improved for the klaytn development.
// Modified and improved for the Kaia development.

package cn

import (
	"context"
	"errors"
	"fmt"

	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/hexutil"
	"github.com/kaiachain/kaia/params"
)

// TODO-Kaia: Rearrange DebugCNAPI and DebugStorageCNAPI receivers
// StartWarmUp retrieves all state/storage tries of the latest committed state root and caches the tries.
func (api *DebugStorageCNAPI) StartWarmUp(minLoad uint) error {
	head, err := api.persistedHead()
	if err != nil {
		return err
	}
	return api.cn.trieDB.StartWarmUp(head.Number.Uint64(), head.Root, minLoad)
}

// TODO-Kaia: Rearrange DebugCNAPI and DebugStorageCNAPI receivers
// StartContractWarmUp retrieves a storage trie of the latest state root and caches the trie
// corresponding to the given contract address.
func (api *DebugStorageCNAPI) StartContractWarmUp(contractAddr common.Address, minLoad uint) error {
	head, err := api.persistedHead()
	if err != nil {
		return err
	}
	return api.cn.trieDB.StartContractWarmUp(head.Number.Uint64(), head.Root, contractAddr, minLoad)
}

// TODO-Kaia: Rearrange DebugCNAPI and DebugStorageCNAPI receivers
// StopWarmUp stops the warming up process.
func (api *DebugStorageCNAPI) StopWarmUp() error {
	return api.cn.trieDB.StopWarmUp()
}

// TODO-Kaia: Rearrange DebugCNAPI and DebugStorageCNAPI receivers
// StartCollectingTrieStats  collects state/storage trie statistics and print in the log.
func (api *DebugStorageCNAPI) StartCollectingTrieStats(contractAddr common.Address) error {
	head, err := api.persistedHead()
	if err != nil {
		return err
	}
	return api.cn.trieDB.StartCollectingTrieStats(head.Number.Uint64(), head.Root, contractAddr)
}

// persistedHead returns the header of the newest canonical block whose state is
// on disk.
func (api *DebugStorageCNAPI) persistedHead() (*types.Header, error) {
	bc := api.cn.blockchain
	for head := bc.CurrentBlock().Header(); head != nil; head = bc.GetHeaderByNumber(head.Number.Uint64() - 1) {
		if api.cn.trieDB.DoesExistNodeInPersistent(head.Root.ExtendZero()) {
			return head, nil
		}
		if head.Number.Sign() == 0 {
			break
		}
	}
	return nil, errors.New("no state on disk")
}

// DebugStorageCNAPI is the collection of CN full node APIs exposed over
// the private debugging endpoint.
type DebugStorageCNAPI struct {
	config *params.ChainConfig
	cn     *CN
}

// NewDebugStorageCNAPI creates a new API definition for the full node-related
// private debug methods of the CN service.
func NewDebugStorageCNAPI(config *params.ChainConfig, cn *CN) *DebugStorageCNAPI {
	return &DebugStorageCNAPI{config: config, cn: cn}
}

// Preimage is a debug API function that returns the preimage for a sha3 hash, if known.
func (api *DebugStorageCNAPI) Preimage(ctx context.Context, hash common.Hash) (hexutil.Bytes, error) {
	if preimage := api.cn.trieDB.ReadPreimage(hash); preimage != nil {
		return preimage, nil
	}
	return nil, errors.New("unknown preimage")
}

// StorageRangeResult is the result of a debug_storageRangeAt API call.
type StorageRangeResult struct {
	Storage storageMap   `json:"storage"`
	NextKey *common.Hash `json:"nextKey"` // nil if Storage includes the last key in the statedb.
}

type storageMap map[common.Hash]storageEntry

type storageEntry struct {
	Key   *common.Hash `json:"key"`
	Value common.Hash  `json:"value"`
}

// StorageRangeAt returns the storage at the given block height and transaction index.
func (api *DebugStorageCNAPI) StorageRangeAt(ctx context.Context, blockHash common.Hash, txIndex int, contractAddress common.Address, keyStart hexutil.Bytes, maxResult int) (StorageRangeResult, error) {
	// Retrieve the block
	block := api.cn.blockchain.GetBlockByHash(blockHash)
	if block == nil {
		return StorageRangeResult{}, fmt.Errorf("block %#x not found", blockHash)
	}
	_, _, _, statedb, release, err := api.cn.stateAtTransaction(ctx, block, txIndex, 0, nil, true, false)
	if err != nil {
		return StorageRangeResult{}, err
	}
	defer release()

	return storageRangeAt(statedb, contractAddress, keyStart, maxResult)
}

func storageRangeAt(statedb *state.StateDB, addr common.Address, start []byte, maxResult int) (StorageRangeResult, error) {
	entries, next, err := statedb.StorageRange(addr, start, maxResult)
	if err != nil {
		return StorageRangeResult{}, err
	}
	result := StorageRangeResult{Storage: storageMap{}, NextKey: next}
	for _, e := range entries {
		result.Storage[e.Hash] = storageEntry{Key: e.Key, Value: e.Value}
	}
	return result, nil
}
