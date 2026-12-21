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

package blockchain

import (
	"github.com/go-redis/redis/v7"
	"github.com/kaiachain/kaia/common/hexutil"
	"github.com/kaiachain/kaia/storage/statedb"
)

const (
	kesBlockChannel     = "latestBlock"
	kesBlockChannelSize = 1000
)

// kesStore is the redis server the KES nodes share, through which the node
// producing blocks delivers each block and its logs to the service nodes.
type kesStore interface {
	publishBlock(msg string) error
	subscribeBlocks() <-chan *redis.Message
	unsubscribeBlocks() error
	setBlockLogs(key, logs []byte)
	blockLogs(key []byte) []byte
	close() error
}

type redisKESStore struct {
	client redis.UniversalClient
	pubSub *redis.PubSub
}

// KESConfig is how the node shares blocks with the other KES nodes through a
// redis server.
type KESConfig struct {
	RedisEndpoints     []string // Endpoints of the redis server
	RedisClusterEnable bool     // Enable cluster-enabled mode of the redis server
	PublishBlock       bool     // Enable publishing every inserted block to the redis server
	SubscribeBlock     bool     // Enable subscribing blocks from the redis server
}

func newRedisKESStore(config KESConfig) (*redisKESStore, error) {
	client, err := statedb.NewRedisClient(config.RedisEndpoints, config.RedisClusterEnable)
	if err != nil {
		return nil, err
	}
	return &redisKESStore{client: client, pubSub: client.Subscribe()}, nil
}

func (s *redisKESStore) publishBlock(msg string) error {
	return s.client.Publish(kesBlockChannel, msg).Err()
}

func (s *redisKESStore) subscribeBlocks() <-chan *redis.Message {
	if err := s.pubSub.Subscribe(kesBlockChannel); err != nil {
		logger.Error("failed to subscribe channel", "err", err, "channel", kesBlockChannel)
	}
	return s.pubSub.ChannelSize(kesBlockChannelSize)
}

func (s *redisKESStore) unsubscribeBlocks() error {
	return s.pubSub.Unsubscribe(kesBlockChannel)
}

func (s *redisKESStore) setBlockLogs(key, logs []byte) {
	if err := s.client.Set(hexutil.Encode(key), logs, 0).Err(); err != nil {
		logger.Error("failed to set block logs on redis", "err", err, "key", hexutil.Encode(key))
	}
}

func (s *redisKESStore) blockLogs(key []byte) []byte {
	logs, err := s.client.Get(hexutil.Encode(key)).Bytes()
	if err != nil {
		logger.Debug("cannot get block logs from redis", "err", err, "key", hexutil.Encode(key))
		return nil
	}
	return logs
}

func (s *redisKESStore) close() error {
	s.pubSub.Close()
	return s.client.Close()
}
