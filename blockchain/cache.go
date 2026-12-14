// Modifications Copyright 2024 The Kaia Authors
// Copyright 2019 The klaytn Authors
// This file is part of the klaytn library.
//
// The klaytn library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The klaytn library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the klaytn library. If not, see <http://www.gnu.org/licenses/>.
// Modified and improved for the Kaia development.

package blockchain

import (
	"math/big"
	"reflect"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/rcrowley/go-metrics"
)

type chainCacheKey struct{}

// cacheOf returns the caches of the chain data in db, made on the first call.
func cacheOf(db database.DBManager) *cacheManager {
	return db.Attach(chainCacheKey{}, func() any { return newCacheManager() }).(*cacheManager)
}

// NOTE-Kaia-Cache BlockChain Caches
// Below is the list of the constants for cache size.
// TODO-Kaia: Below should be handled by ini or other configurations.
const (
	maxHeaderCache        = 512
	maxTdCache            = 1024
	maxBlockNumberCache   = 2048
	maxCanonicalHashCache = 2048

	maxBodyCache            = 256
	maxBlockCache           = 256
	maxRecentTransactions   = 30000
	maxRecentBlockReceipts  = 30
	maxRecentTxReceipt      = 30000
	maxSenderTxHashToTxHash = 30000
)

const (
	numShardsHeaderCache        = 4096
	numShardsTdCache            = 4096
	numShardsBlockNumberCache   = 4096
	numShardsCanonicalHashCache = 4096

	numShardsBodyCache            = 4096
	numShardsBlockCache           = 4096
	numShardsRecentTransactions   = 4096
	numShardsRecentBlockReceipts  = 4096
	numShardsRecentTxReceipt      = 4096
	numShardsSenderTxHashToTxHash = 4096
)

type cacheKey int

const (
	headerCacheIndex cacheKey = iota
	tdCacheIndex
	blockNumberCacheIndex
	canonicalCacheIndex

	bodyCacheIndex
	bodyRLPCacheIndex
	blockCacheIndex
	recentTxAndLookupInfoIndex
	recentBlockReceiptsIndex
	recentTxReceiptIndex
	senderTxHashToTxHashIndex

	cacheKeySize
)

var lruCacheConfig = [cacheKeySize]common.CacheConfiger{
	headerCacheIndex:      common.LRUConfig{CacheSize: maxHeaderCache, IsScaled: true},
	tdCacheIndex:          common.LRUConfig{CacheSize: maxTdCache, IsScaled: true},
	blockNumberCacheIndex: common.LRUConfig{CacheSize: maxBlockNumberCache, IsScaled: true},
	canonicalCacheIndex:   common.LRUConfig{CacheSize: maxCanonicalHashCache, IsScaled: true},

	bodyCacheIndex:             common.LRUConfig{CacheSize: maxBodyCache, IsScaled: true},
	bodyRLPCacheIndex:          common.LRUConfig{CacheSize: maxBodyCache, IsScaled: true},
	blockCacheIndex:            common.LRUConfig{CacheSize: maxBlockCache, IsScaled: true},
	recentTxAndLookupInfoIndex: common.LRUConfig{CacheSize: maxRecentTransactions, IsScaled: true},
	recentBlockReceiptsIndex:   common.LRUConfig{CacheSize: maxRecentBlockReceipts, IsScaled: true},
	recentTxReceiptIndex:       common.LRUConfig{CacheSize: maxRecentTxReceipt, IsScaled: true},
	senderTxHashToTxHashIndex:  common.LRUConfig{CacheSize: maxSenderTxHashToTxHash, IsScaled: true},
}

var lruShardCacheConfig = [cacheKeySize]common.CacheConfiger{
	headerCacheIndex:      common.LRUShardConfig{CacheSize: maxHeaderCache, NumShards: numShardsHeaderCache, IsScaled: true},
	tdCacheIndex:          common.LRUShardConfig{CacheSize: maxTdCache, NumShards: numShardsTdCache, IsScaled: true},
	blockNumberCacheIndex: common.LRUShardConfig{CacheSize: maxBlockNumberCache, NumShards: numShardsBlockNumberCache, IsScaled: true},
	canonicalCacheIndex:   common.LRUShardConfig{CacheSize: maxCanonicalHashCache, NumShards: numShardsCanonicalHashCache, IsScaled: true},

	bodyCacheIndex:             common.LRUShardConfig{CacheSize: maxBodyCache, NumShards: numShardsBodyCache, IsScaled: true},
	bodyRLPCacheIndex:          common.LRUShardConfig{CacheSize: maxBodyCache, NumShards: numShardsBodyCache, IsScaled: true},
	blockCacheIndex:            common.LRUShardConfig{CacheSize: maxBlockCache, NumShards: numShardsBlockCache, IsScaled: true},
	recentTxAndLookupInfoIndex: common.LRUShardConfig{CacheSize: maxRecentTransactions, NumShards: numShardsRecentTransactions, IsScaled: true},
	recentBlockReceiptsIndex:   common.LRUShardConfig{CacheSize: maxRecentBlockReceipts, NumShards: numShardsRecentBlockReceipts, IsScaled: true},
	recentTxReceiptIndex:       common.LRUShardConfig{CacheSize: maxRecentTxReceipt, NumShards: numShardsRecentTxReceipt, IsScaled: true},
	senderTxHashToTxHashIndex:  common.LRUShardConfig{CacheSize: maxSenderTxHashToTxHash, NumShards: numShardsSenderTxHashToTxHash, IsScaled: true},
}

var fifoCacheConfig = [cacheKeySize]common.CacheConfiger{
	headerCacheIndex:      common.FIFOCacheConfig{CacheSize: maxHeaderCache, IsScaled: true},
	tdCacheIndex:          common.FIFOCacheConfig{CacheSize: maxTdCache, IsScaled: true},
	blockNumberCacheIndex: common.FIFOCacheConfig{CacheSize: maxBlockNumberCache, IsScaled: true},
	canonicalCacheIndex:   common.FIFOCacheConfig{CacheSize: maxCanonicalHashCache, IsScaled: true},

	bodyCacheIndex:             common.FIFOCacheConfig{CacheSize: maxBodyCache, IsScaled: true},
	bodyRLPCacheIndex:          common.FIFOCacheConfig{CacheSize: maxBodyCache, IsScaled: true},
	blockCacheIndex:            common.FIFOCacheConfig{CacheSize: maxBlockCache, IsScaled: true},
	recentTxAndLookupInfoIndex: common.FIFOCacheConfig{CacheSize: maxRecentTransactions, IsScaled: true},
	recentBlockReceiptsIndex:   common.FIFOCacheConfig{CacheSize: maxRecentBlockReceipts, IsScaled: true},
	recentTxReceiptIndex:       common.FIFOCacheConfig{CacheSize: maxRecentTxReceipt, IsScaled: true},
	senderTxHashToTxHashIndex:  common.FIFOCacheConfig{CacheSize: maxSenderTxHashToTxHash, IsScaled: true},
}

func newCache(cacheNameKey cacheKey) common.Cache {
	var cache common.Cache

	switch common.DefaultCacheType {
	case common.FIFOCacheType:
		cache = common.NewCache(fifoCacheConfig[cacheNameKey])
	case common.LRUCacheType:
		cache = common.NewCache(lruCacheConfig[cacheNameKey])
	case common.LRUShardCacheType:
		cache = common.NewCache(lruShardCacheConfig[cacheNameKey])
	default:
		cache = common.NewCache(fifoCacheConfig[cacheNameKey])
	}
	return cache
}

type transactionLookup struct {
	Tx *types.Transaction
	*txLookupEntry
}

// cacheManager handles caches of data structures stored in Database.
// Previously, most of them were handled by blockchain.HeaderChain or
// blockchain.BlockChain.
type cacheManager struct {
	// caches from blockchain.HeaderChain
	header        *chainCache[common.Hash, *types.Header]
	td            *chainCache[common.Hash, *big.Int]
	blockNumber   *chainCache[common.Hash, uint64]
	canonicalHash *chainCache[common.CacheKeyUint64, common.Hash]

	// caches from blockchain.BlockChain
	body          *chainCache[common.Hash, *types.Body]
	bodyRLP       *chainCache[common.Hash, rlp.RawValue]
	block         *chainCache[common.Hash, *types.Block]
	txAndLookup   *chainCache[common.Hash, *transactionLookup]
	blockReceipts *chainCache[common.Hash, types.Receipts]
	txReceipt     *chainCache[common.Hash, *types.Receipt]

	senderTxHash *chainCache[common.Hash, common.Hash]

	// last head hashes written, for the head backups
	headBlockQ     backupHashQueue
	headFastBlockQ backupHashQueue
}

// newCacheManager returns a pointer of cacheManager with predefined configurations.
func newCacheManager() *cacheManager {
	return &cacheManager{
		header:        newChainCache[common.Hash, *types.Header](headerCacheIndex, cacheGetHeaderHitMeter, cacheGetHeaderMissMeter),
		td:            newChainCache[common.Hash, *big.Int](tdCacheIndex, cacheGetTDHitMeter, cacheGetTDMissMeter),
		blockNumber:   newChainCache[common.Hash, uint64](blockNumberCacheIndex, cacheGetBlockNumberHitMeter, cacheGetBlockNumberMissMeter),
		canonicalHash: newChainCache[common.CacheKeyUint64, common.Hash](canonicalCacheIndex, cacheGetCanonicalHashHitMeter, cacheGetCanonicalHashMissMeter),

		body:          newChainCache[common.Hash, *types.Body](bodyCacheIndex, cacheGetBlockBodyHitMeter, cacheGetBlockBodyMissMeter),
		bodyRLP:       newChainCache[common.Hash, rlp.RawValue](bodyRLPCacheIndex, cacheGetBlockBodyRLPHitMeter, cacheGetBlockBodyRLPMissMeter),
		block:         newChainCache[common.Hash, *types.Block](blockCacheIndex, cacheGetBlockHitMeter, cacheGetBlockMissMeter),
		txAndLookup:   newChainCache[common.Hash, *transactionLookup](recentTxAndLookupInfoIndex, cacheGetRecentTransactionsHitMeter, cacheGetRecentTransactionsMissMeter),
		blockReceipts: newChainCache[common.Hash, types.Receipts](recentBlockReceiptsIndex, cacheGetRecentBlockReceiptsHitMeter, cacheGetRecentBlockReceiptsMissMeter),
		txReceipt:     newChainCache[common.Hash, *types.Receipt](recentTxReceiptIndex, cacheGetRecentTxReceiptHitMeter, cacheGetRecentTxReceiptMissMeter),

		senderTxHash: newChainCache[common.Hash, common.Hash](senderTxHashToTxHashIndex, nil, nil),
	}
}

// clearHeaderChainCache flushes out the caches of blockchain.HeaderChain.
func (cm *cacheManager) clearHeaderChainCache() {
	cm.header.c.Purge()
	cm.td.c.Purge()
	cm.blockNumber.c.Purge()
	cm.canonicalHash.c.Purge()
}

// clearBlockChainCache flushes out the caches of blockchain.BlockChain.
func (cm *cacheManager) clearBlockChainCache() {
	cm.body.c.Purge()
	cm.bodyRLP.c.Purge()
	cm.block.c.Purge()
	cm.txAndLookup.c.Purge()
	cm.blockReceipts.c.Purge()
	cm.txReceipt.c.Purge()
	cm.senderTxHash.c.Purge()
}

// chainCache caches values of type V by keys of type K. A nil value marks a
// deleted key.
type chainCache[K common.CacheKey, V any] struct {
	c         common.Cache
	hit, miss metrics.Meter
}

func newChainCache[K common.CacheKey, V any](idx cacheKey, hit, miss metrics.Meter) *chainCache[K, V] {
	return &chainCache[K, V]{c: newCache(idx), hit: hit, miss: miss}
}

// get returns the cached value of k, and false if there is none.
func (c *chainCache[K, V]) get(k K) (V, bool) {
	if v, ok := c.c.Get(k); ok && v != nil {
		mark(c.hit)
		return v.(V), true
	}
	mark(c.miss)
	var zero V
	return zero, false
}

func (c *chainCache[K, V]) has(k K) bool {
	v, ok := c.c.Get(k)
	return ok && v != nil
}

// add caches v under k, unless v is nil.
func (c *chainCache[K, V]) add(k K, v V) {
	if isNil(v) {
		return
	}
	c.c.Add(k, v)
}

func (c *chainCache[K, V]) remove(k K) {
	c.c.Add(k, nil)
}

func mark(m metrics.Meter) {
	if m != nil {
		m.Mark(1)
	}
}

func isNil(v any) bool {
	rv := reflect.ValueOf(v)
	return (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Slice) && rv.IsNil()
}

// backupHashQueue keeps the last backupHashCnt head hashes written, so that the
// head can be recovered from the one of backupHashCnt writes ago.
type backupHashQueue struct {
	backupHashes [backupHashCnt]common.Hash
	idx          int
}

func (b *backupHashQueue) push(h common.Hash) {
	b.backupHashes[b.idx%backupHashCnt] = h
	b.idx = (b.idx + 1) % backupHashCnt
}

func (b *backupHashQueue) pop() common.Hash {
	if b.backupHashes[b.idx] == (common.Hash{}) {
		return common.Hash{}
	}
	return b.backupHashes[b.idx]
}

const backupHashCnt = 128

var (
	cacheGetBlockBodyMissMeter = metrics.NewRegisteredMeter("klay/cache/get/blockbody/miss", nil)
	cacheGetBlockBodyHitMeter  = metrics.NewRegisteredMeter("klay/cache/get/blockbody/hit", nil)

	cacheGetBlockBodyRLPMissMeter = metrics.NewRegisteredMeter("klay/cache/get/blockbodyrlp/miss", nil)
	cacheGetBlockBodyRLPHitMeter  = metrics.NewRegisteredMeter("klay/cache/get/blockbodyrlp/hit", nil)

	cacheGetBlockMissMeter = metrics.NewRegisteredMeter("klay/cache/get/block/miss", nil)
	cacheGetBlockHitMeter  = metrics.NewRegisteredMeter("klay/cache/get/block/hit", nil)

	cacheGetRecentTransactionsMissMeter = metrics.NewRegisteredMeter("klay/cache/get/transactions/miss", nil)
	cacheGetRecentTransactionsHitMeter  = metrics.NewRegisteredMeter("klay/cache/get/transactions/hit", nil)

	cacheGetRecentBlockReceiptsMissMeter = metrics.NewRegisteredMeter("klay/cache/get/blockreceipts/miss", nil)
	cacheGetRecentBlockReceiptsHitMeter  = metrics.NewRegisteredMeter("klay/cache/get/blockreceipts/hit", nil)

	cacheGetRecentTxReceiptMissMeter = metrics.NewRegisteredMeter("klay/cache/get/txreceipt/miss", nil)
	cacheGetRecentTxReceiptHitMeter  = metrics.NewRegisteredMeter("klay/cache/get/txreceipt/hit", nil)

	cacheGetHeaderMissMeter = metrics.NewRegisteredMeter("klay/cache/get/header/miss", nil)
	cacheGetHeaderHitMeter  = metrics.NewRegisteredMeter("klay/cache/get/header/hit", nil)

	cacheGetTDMissMeter = metrics.NewRegisteredMeter("klay/cache/get/td/miss", nil)
	cacheGetTDHitMeter  = metrics.NewRegisteredMeter("klay/cache/get/td/hit", nil)

	cacheGetBlockNumberMissMeter = metrics.NewRegisteredMeter("klay/cache/get/blocknumber/miss", nil)
	cacheGetBlockNumberHitMeter  = metrics.NewRegisteredMeter("klay/cache/get/blocknumber/hit", nil)

	cacheGetCanonicalHashMissMeter = metrics.NewRegisteredMeter("klay/cache/get/canonicalhash/miss", nil)
	cacheGetCanonicalHashHitMeter  = metrics.NewRegisteredMeter("klay/cache/get/canonicalhash/hit", nil)
)
