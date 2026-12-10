// Modifications Copyright 2024 The Kaia Authors
// Copyright 2020 The klaytn Authors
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

package statedb

func newHybridCache(config *TrieNodeCacheConfig) (trieNodeCache, error) {
	redis, err := NewRedisCache(config)
	if err != nil {
		return nil, err
	}

	return &hybridCache{
		local:  newFastCache(config),
		remote: redis,
	}, nil
}

// hybridCache integrates two kinds of caches: local, remote.
// Local cache uses memory of the local machine and remote cache uses memory of the remote machine.
// When it sets data to both caches, only remote cache is set asynchronously
type hybridCache struct {
	local  trieNodeCache
	remote *RedisCache
}

func (cache *hybridCache) Local() trieNodeCache {
	return cache.local
}

// Set writes data to local cache synchronously and to remote cache asynchronously.
func (cache *hybridCache) Set(k, v []byte) {
	cache.local.Set(k, v)
	cache.remote.SetAsync(k, v)
}

func (cache *hybridCache) Get(k []byte) []byte {
	ret := cache.local.Get(k)
	if ret != nil {
		return ret
	}
	ret = cache.remote.Get(k)
	if ret != nil {
		cache.local.Set(k, ret)
	}
	return ret
}

func (cache *hybridCache) UpdateStats() interface{} {
	type stats struct {
		local  interface{}
		remote interface{}
	}
	return stats{cache.local.UpdateStats(), cache.remote.UpdateStats()}
}

func (cache *hybridCache) SaveToFile(filePath string, concurrency int) error {
	if err := cache.local.SaveToFile(filePath, concurrency); err != nil {
		logger.Error("failed to save local cache to file",
			"filePath", filePath, "concurrency", concurrency, "err", err)
		return err
	}
	return nil
}

func (cache *hybridCache) Close() error {
	err := cache.local.Close()
	if err != nil {
		return err
	}
	return cache.remote.Close()
}
