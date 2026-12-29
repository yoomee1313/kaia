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

package blockchain

import (
	"math/big"
	"os"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/influxdata/influxdb/pkg/deep"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/hexutil"
	"github.com/kaiachain/kaia/consensus/faker"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/statedb"
	"github.com/stretchr/testify/require"
)

func getTestBlock(t *testing.T) types.Block {
	var block types.Block
	blockDump, err := os.ReadFile("../tests/b1.rlp")
	if err != nil {
		t.Fatal(err)
	}
	if err := rlp.DecodeBytes(common.FromHex(string(blockDump)), &block); err != nil {
		t.Fatal("decode error: ", err)
	}
	return block
}

func getTestLogs(t *testing.T) ([]*types.Receipt, []*types.LogForStorage, []byte) {
	testReceipts := []*types.Receipt{
		{
			Logs: []*types.Log{
				{
					Address:     common.HexToAddress("0xecf8f87f810ecf450940c9f60066b4a7a501d6a7"),
					BlockHash:   common.HexToHash("0x1430cbc43787f54eb0b77dfd4de8246a8c256aeac79c1e0c94dc7c59ba4e7c57"),
					BlockNumber: 1,
					Data:        hexutil.MustDecode("0x000000000000000000000000000000000000000000000001a055690d9db80000"),
					Index:       0,
					TxIndex:     0,
					TxHash:      common.HexToHash("0x7bea0019816d8146eec8cebd7dea862aa6e97fb5387c354f7d484e1d1e79efec"),
					Topics: []common.Hash{
						common.HexToHash("0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"),
						common.HexToHash("0x00000000000000000000000080b2c9d7cbbf30a1b0fc8983c647d754c6525615"),
					},
				},
			},
		},
		{
			Logs: []*types.Log{
				{
					Address:     common.HexToAddress("0x91d6f7d2537d8a0bd7d487dcc59151ebc00da306"),
					BlockHash:   common.HexToHash("0x1430cbc43787f54eb0b77dfd4de8246a8c256aeac79c1e0c94dc7c59ba4e7c57"),
					BlockNumber: 1,
					Data:        []byte{},
					Index:       1,
					TxIndex:     3,
					TxHash:      common.HexToHash("0xb8e08da739c350f7e11e392cbac5b48d992e91990b643726be6c8ccf12a07e2b"),
					Topics: []common.Hash{
						common.HexToHash("0x1dd9d65c4552b5eb43d5ad55a2ee3f56c6cbc1c64a5c8d659f51fcd51bace113"),
						common.HexToHash("0x84d9d65c4552b5eb43d5ad55a2ee3f56c6cbc1c64a5c8d659f51fcd51bace243"),
					},
				},
			},
		},
	}

	testStorageLogs := []*types.LogForStorage{}
	for _, receipts := range testReceipts {
		for _, log := range receipts.Logs {
			testStorageLogs = append(testStorageLogs, (*types.LogForStorage)(log))
		}
	}

	encodedBlockLogs, err := rlp.EncodeToBytes(testStorageLogs)
	if err != nil {
		t.Fatal(err)
	}
	return testReceipts, testStorageLogs, encodedBlockLogs
}

func newTestKESRedis(t *testing.T, mr *miniredis.Miniredis) *statedb.RedisCache {
	cache, err := statedb.NewRedisCache(&statedb.TrieNodeCacheConfig{RedisEndpoints: []string{mr.Addr()}})
	require.NoError(t, err)
	t.Cleanup(func() { cache.Close() })
	return cache
}

func TestBlockChain_sendKESSubscriptionData(t *testing.T) {
	mr, err := miniredis.Run()
	require.NoError(t, err)
	defer mr.Close()

	chainCh := make(chan ChainEvent)
	logsCh := make(chan []*types.Log)
	defer close(chainCh)
	defer close(logsCh)

	// prepare Blockchain to be tested
	bc := BlockChain{kesRedis: newTestKESRedis(t, mr)}
	bc.SubscribeChainEvent(chainCh)
	bc.SubscribeLogsEvent(logsCh)

	// prepare test data to be send by sendKESSubscriptionData
	block := getTestBlock(t)
	blockLogsKey := append(kesCachePrefixBlockLogs, block.Number().Bytes()...)
	receipts, blockLogs, encodedBlockLogs := getTestLogs(t)

	// resultCh receive data when checkSubscribedData finished successfully
	resultCh := make(chan struct{})
	defer close(resultCh)

	// check whether expected data are delivered to the subscription channel
	checkSubscribedData := func() {
		subscribedChain := <-chainCh
		if block.Hash() != subscribedChain.Block.Hash() ||
			!deep.Equal(block.Header(), subscribedChain.Block.Header()) ||
			!deep.Equal(block.Transactions(), subscribedChain.Block.Transactions()) {
			t.Errorf("\nexpected block=%v\nactual block=%v", block.String(), subscribedChain.Block.String())
			// to terminate blocking main thread
			panic("block doesn't match")
		}

		subscribedLogs := <-logsCh
		if len(subscribedLogs) != len(blockLogs) {
			t.Errorf("expected length=%d, actual length=%d", len(blockLogs), len(subscribedLogs))
			// to terminate blocking main thread
			panic("log length doesn't match")
		}

		for i, testLog := range blockLogs {
			expectedLog := (*types.Log)(testLog)
			if !deep.Equal(expectedLog, subscribedLogs[i]) {
				t.Errorf("%dth log doen't match\nexpected log=%v\nactual log=%v",
					i, expectedLog.String(), subscribedLogs[i].String())
				// to terminate blocking main thread
				panic("log doesn't match")
			}
		}
		resultCh <- struct{}{}
	}

	// in normal case, block logs are retrieved by remote cache
	{
		bc.kesRedis.Set(blockLogsKey, encodedBlockLogs)
		bc.db = nil

		go checkSubscribedData()
		bc.sendKESSubscriptionData(&block)

		select {
		case <-resultCh:
		case <-time.NewTimer(100 * time.Millisecond).C:
			t.Fatal("timeout")
		}
	}

	// if remote cache has invalid block logs, block logs are retrieved by database
	{
		bc.kesRedis.Set(blockLogsKey, []byte{0x1, 0x2})
		bc.db = NewChainDB(database.NewMemoryDBManager())
		bc.db.writeReceipts(block.Hash(), block.NumberU64(), receipts)

		go checkSubscribedData()
		bc.sendKESSubscriptionData(&block)

		select {
		case <-resultCh:
		case <-time.NewTimer(100 * time.Millisecond).C:
			t.Fatal("timeout")
		}
	}

	// if remote cache doesn't have block logs, block logs are retrieved by database
	{
		mr.FlushAll()
		bc.db = NewChainDB(database.NewMemoryDBManager())
		bc.db.writeReceipts(block.Hash(), block.NumberU64(), receipts)

		go checkSubscribedData()
		bc.sendKESSubscriptionData(&block)

		select {
		case <-resultCh:
		case <-time.NewTimer(100 * time.Millisecond).C:
			t.Fatal("timeout")
		}
	}
}

// TestBlockChain_KES checks that a service node follows the blocks of the node
// that inserts them, including the ones whose message was missed. Its
// transaction pool stores the known blob sidecars and requests the others.
func TestBlockChain_KES(t *testing.T) {
	mr, err := miniredis.Run()
	require.NoError(t, err)
	defer mr.Close()

	var (
		key, _ = crypto.GenerateKey()
		addr   = crypto.PubkeyToAddress(key.PublicKey)
		config = params.TestKaiaConfig("osaka")
		db     = database.NewMemoryDBManager() // shared by the KES nodes
		sealer = faker.NewFaker()
	)
	config.Governance.KIP71.LowerBoundBaseFee = 1
	config.Governance.KIP71.UpperBoundBaseFee = 1
	gspec := &Genesis{
		Config: config,
		Alloc:  GenesisAlloc{addr: {Balance: new(big.Int).Mul(big.NewInt(100), big.NewInt(params.KAIA))}},
	}
	genesis := gspec.MustCommit(db)

	newChain := func(kesConfig *KESConfig) *BlockChain {
		chain, err := NewBlockChain(db, &CacheConfig{
			ArchiveMode:         true,
			CacheSize:           512,
			BlockInterval:       DefaultBlockInterval,
			TriesInMemory:       DefaultTriesInMemory,
			TrieNodeCacheConfig: statedb.GetEmptyTrieNodeCacheConfig(),
			KESConfig:           kesConfig,
		}, config, sealer, vm.Config{})
		require.NoError(t, err)
		return chain
	}
	numSubscribers := func() int {
		return mr.PubSubNumSub("latestBlock")["latestBlock"]
	}

	service := newChain(&KESConfig{RedisEndpoints: []string{mr.Addr()}, SubscribeBlock: true})
	defer service.Stop()
	require.Eventually(t, func() bool { return numSubscribers() == 1 }, 5*time.Second, time.Millisecond)

	poolConfig := testTxPoolConfig
	poolConfig.BlobStorageConfig = &BlobStorageConfig{
		BaseDir:   t.TempDir(),
		Retention: 200 * 365 * 24 * time.Hour, // the test blocks are from 1970
	}
	pool := NewTxPool(poolConfig, config, service, &dummyGovModule{chainConfig: config})
	defer pool.Stop()

	// The service node knows the sidecar of the first transaction only.
	var txs types.Transactions
	for nonce := uint64(0); nonce < 2; nonce++ {
		txs = append(txs, blobTransaction(nonce, 100000, newGkei(50), newGkei(1), big.NewInt(1000000), key, 1, nil))
	}
	require.NoError(t, pool.AddLocal(txs[0]))

	// The first block is inserted without being published, as if its message was missed.
	silent := newChain(nil)
	blocks, _ := GenerateChain(config, genesis, sealer, db, len(txs), func(i int, b *BlockGen) {
		b.SetRewardbase(common.Address{1})
		b.SetBlobGasUsed(uint64(params.BlobTxBlobGasPerBlob))
		b.SetExcessBlobGas(0)
		b.AddTxWithChain(silent, txs[i].WithoutBlobTxSidecar())
	})
	_, err = silent.InsertChain(blocks[:1])
	require.NoError(t, err)
	silent.Stop()

	publisher := newChain(&KESConfig{RedisEndpoints: []string{mr.Addr()}, PublishBlock: true})
	defer publisher.Stop()
	_, err = publisher.InsertChain(blocks[1:])
	require.NoError(t, err)

	// The known sidecar is stored, and the other is requested from the peers.
	require.Eventually(t, func() bool {
		sidecar, err := pool.GetBlobSidecarFromStorage(blocks[0].Number(), 0)
		return err == nil && sidecar != nil
	}, 5*time.Second, 50*time.Millisecond)
	select {
	case missing := <-pool.SubscribeMissingBlobSidecars():
		require.Equal(t, txs[1].Hash(), missing.TxHash)
		require.Equal(t, blocks[1].Number(), missing.BlockNum)
	case <-time.After(5 * time.Second):
		t.Fatal("the missing sidecar is not requested")
	}

	// The chain and the transaction pool follow the new head.
	require.Equal(t, blocks[1].Hash(), service.CurrentBlock().Hash())
	require.Eventually(t, func() bool {
		pending, queued := pool.Stats()
		return pending == 0 && queued == 0 && pool.GetPendingNonce(addr) == 2
	}, 5*time.Second, 10*time.Millisecond)

	// The subscription ends with the chain.
	service.Stop()
	require.Eventually(t, func() bool { return numSubscribers() == 0 }, 5*time.Second, time.Millisecond)
}
