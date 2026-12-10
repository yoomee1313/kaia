// Modifications Copyright 2024 The Kaia Authors
// Copyright 2022 The klaytn Authors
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

package snap

import (
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/kaiachain/kaia/blockchain/state"
	"github.com/kaiachain/kaia/blockchain/types/account"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/crypto"
	"github.com/kaiachain/kaia/networks/p2p"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/snapshot"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/statedb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testMsgRW struct {
	reader func() (p2p.Msg, error)
	writer func(msg p2p.Msg) error
}

func (rw *testMsgRW) ReadMsg() (p2p.Msg, error)  { return rw.reader() }
func (rw *testMsgRW) WriteMsg(msg p2p.Msg) error { return nil }

type testDownloader struct{}

func (d *testDownloader) DeliverSnapPacket(peer *Peer, packet Packet) error { return nil }

type testKV struct {
	k []byte
	v []byte
}

// NewTestSnapshotReader returns the trie database and the snapshot of a
// database holding a trie of items, and the root of the trie.
func NewTestSnapshotReader(items []*testKV) (*statedb.Database, *snapshot.Tree, common.Hash) {
	memdb := database.NewMemoryDBManager()
	db := statedb.NewDatabase(memdb, nil)
	snaps := snapshot.New(memdb, db, 256)
	trie := statedb.NewTrieBuilder(memdb)
	for _, kv := range items {
		trie.Update(kv.k, kv.v)
	}
	root, _, _ := trie.Commit()

	snaps.Load(root, false, true, false)
	return db, snaps, root
}

func createMsg(msgcode uint64, data interface{}) (p2p.Msg, error) {
	size, r, err := rlp.EncodeToReader(data)
	if err != nil {
		return p2p.Msg{}, err
	}
	return p2p.Msg{Code: msgcode, Size: uint32(size), Payload: r}, nil
}

func createAccountRangeReqMsg(root common.Hash) p2p.Msg {
	msg, _ := createMsg(GetAccountRangeMsg, &GetAccountRangePacket{
		ID:     1,
		Root:   root,
		Origin: common.Hash{},
		Limit:  common.Hash{},
		Bytes:  softResponseLimit,
	})
	return msg
}

func mockPeer(msg p2p.Msg) *Peer {
	mockPeer := NewFakePeer(1, common.BytesToHash([]byte{0x1}).String(), &testMsgRW{reader: func() (p2p.Msg, error) {
		return msg, nil
	}})
	return mockPeer
}

func TestMessageDecoding(t *testing.T) {
	var (
		msg p2p.Msg
		err error
	)
	msg, err = createMsg(GetAccountRangeMsg, &GetAccountRangePacket{
		ID:     0,
		Root:   common.Hash{},
		Origin: common.Hash{},
		Limit:  common.Hash{},
		Bytes:  0,
	})
	assert.NoError(t, err)
	var req1 GetAccountRangePacket
	assert.NoError(t, msg.Decode(&req1))

	msg, err = createMsg(AccountRangeMsg, &AccountRangePacket{
		ID:       0,
		Accounts: nil,
		Proof:    nil,
	})
	assert.NoError(t, err)
	var req2 AccountRangePacket
	assert.NoError(t, msg.Decode(&req2))

	msg, err = createMsg(GetStorageRangesMsg, &GetStorageRangesPacket{
		ID:       0,
		Root:     common.Hash{},
		Accounts: nil,
		Origin:   nil,
		Limit:    nil,
		Bytes:    0,
	})
	assert.NoError(t, err)
	var req3 GetStorageRangesPacket
	assert.NoError(t, msg.Decode(&req3))

	msg, err = createMsg(StorageRangesMsg, &StorageRangesPacket{
		ID:    0,
		Slots: nil,
		Proof: nil,
	})
	assert.NoError(t, err)
	var req4 StorageRangesPacket
	assert.NoError(t, msg.Decode(&req4))

	msg, err = createMsg(GetByteCodesMsg, &GetByteCodesPacket{
		ID:     0,
		Hashes: nil,
		Bytes:  0,
	})
	assert.NoError(t, err)
	var req5 GetByteCodesPacket
	assert.NoError(t, msg.Decode(&req5))

	msg, err = createMsg(ByteCodesMsg, &ByteCodesPacket{
		ID:    0,
		Codes: nil,
	})
	assert.NoError(t, err)
	var req6 ByteCodesPacket
	assert.NoError(t, msg.Decode(&req6))

	msg, err = createMsg(GetTrieNodesMsg, &GetTrieNodesPacket{
		ID:    0,
		Root:  common.Hash{},
		Paths: nil,
		Bytes: 0,
	})
	assert.NoError(t, err)
	var req7 GetTrieNodesPacket
	assert.NoError(t, msg.Decode(&req7))

	msg, err = createMsg(TrieNodesMsg, &TrieNodesPacket{
		ID:    0,
		Nodes: nil,
	})
	assert.NoError(t, err)
	var req8 TrieNodesPacket
	assert.NoError(t, msg.Decode(&req8))
}

func TestHandleMessage_ReadMsgErr(t *testing.T) {
	// create test message
	msg, _ := createMsg(GetAccountRangeMsg, []byte{0x1})
	msg.Size = maxMessageSize + 1
	peer := mockPeer(msg)
	testErr := errors.New("test error")
	peer.rw = &testMsgRW{reader: func() (p2p.Msg, error) { return p2p.Msg{}, testErr }}

	// failed to handle message due to read msg error
	err := HandleMessage(nil, nil, &testDownloader{}, peer)
	assert.Equal(t, err, testErr)
}

func TestHandleMessage_LargeMessageErr(t *testing.T) {
	// create test message
	msg, _ := createMsg(GetAccountRangeMsg, []byte{0x1})
	msg.Size = maxMessageSize + 1
	peer := mockPeer(msg)

	// failed to handle message due to too large message size
	err := HandleMessage(nil, nil, &testDownloader{}, peer)
	assert.True(t, strings.Contains(err.Error(), errMsgTooLarge.Error()))
}

func TestHandleMessage_LargeMessageInvalidMsgErr(t *testing.T) {
	// create test message
	msg, _ := createMsg(0x08, []byte{0x1})
	peer := mockPeer(msg)

	// failed to handle message due to too large message size
	err := HandleMessage(nil, nil, &testDownloader{}, peer)
	assert.True(t, strings.Contains(err.Error(), errInvalidMsgCode.Error()))
}

func TestHandleMessage_GetAccountRange_EmptyItem(t *testing.T) {
	items := []*testKV{}
	trieDB, snaps, root := NewTestSnapshotReader(items)

	err := HandleMessage(trieDB, snaps, &testDownloader{}, mockPeer(createAccountRangeReqMsg(root)))
	assert.NoError(t, err)
}

func TestHandleMessage_Success(t *testing.T) {
	items := []*testKV{}
	for i := uint64(1); i <= 100; i++ {
		acc, _ := genExternallyOwnedAccount(1, big.NewInt(1))
		serializer := account.NewAccountSerializerWithAccount(acc)
		bytes, _ := rlp.EncodeToBytes(serializer)
		items = append(items, &testKV{key32(i), bytes})
	}

	trieDB, snaps, root := NewTestSnapshotReader(items)
	var (
		msgs []p2p.Msg
		msg  p2p.Msg
		err  error
	)

	msg, err = createMsg(GetAccountRangeMsg, &GetAccountRangePacket{ID: 1, Root: root})
	assert.NoError(t, err)
	msgs = append(msgs, msg)

	msg, err = createMsg(AccountRangeMsg, &AccountRangePacket{})
	assert.NoError(t, err)
	msgs = append(msgs, msg)

	msg, err = createMsg(GetStorageRangesMsg, &GetStorageRangesPacket{Root: root})
	assert.NoError(t, err)
	msgs = append(msgs, msg)

	msg, err = createMsg(StorageRangesMsg, &StorageRangesPacket{})
	assert.NoError(t, err)
	msgs = append(msgs, msg)

	msg, err = createMsg(GetByteCodesMsg, &GetByteCodesPacket{})
	assert.NoError(t, err)
	msgs = append(msgs, msg)

	msg, err = createMsg(ByteCodesMsg, &ByteCodesPacket{})
	assert.NoError(t, err)
	msgs = append(msgs, msg)

	msg, err = createMsg(GetTrieNodesMsg, &GetTrieNodesPacket{Root: root})
	assert.NoError(t, err)
	msgs = append(msgs, msg)

	msg, err = createMsg(TrieNodesMsg, &TrieNodesPacket{})
	assert.NoError(t, err)
	msgs = append(msgs, msg)

	for _, msg := range msgs {
		err := HandleMessage(trieDB, snaps, &testDownloader{}, mockPeer(msg))
		assert.NoError(t, err)
	}
}

// TestServiceContractStorage checks that the trie nodes and the slots of a
// contract are served from a state with a snapshot, and no trie node without.
func TestServiceContractStorage(t *testing.T) {
	memdb := database.NewMemoryDBManager()
	trieDB := statedb.NewDatabase(memdb, nil)
	sdb, err := state.New(common.Hash{}, trieDB, nil, nil)
	require.NoError(t, err)
	addr := common.HexToAddress("0x1234")
	sdb.CreateSmartContractAccount(addr, params.CodeFormatEVM, params.Rules{})
	sdb.SetState(addr, common.HexToHash("0x1"), common.HexToHash("0x2"))
	root, err := sdb.Commit(false)
	require.NoError(t, err)
	require.NoError(t, trieDB.Commit(root, false, 0))
	acc, err := sdb.GetContractAccount(addr)
	require.NoError(t, err)
	storageRoot := acc.GetStorageRoot()

	rootPath := []byte{0} // the compact encoding of the empty path
	addrHash := crypto.Keccak256Hash(addr.Bytes())
	req := &GetTrieNodesPacket{
		Root:  root,
		Paths: []TrieNodePathSet{{rootPath}, {addrHash.Bytes(), rootPath}},
		Bytes: softResponseLimit,
	}
	snaps := snapshot.New(memdb, trieDB, 256)
	nodes, err := ServiceGetTrieNodesQuery(trieDB, snaps, req, time.Now())
	require.NoError(t, err)
	assert.Empty(t, nodes)

	snaps.Load(root, false, true, false)
	nodes, err = ServiceGetTrieNodesQuery(trieDB, snaps, req, time.Now())
	require.NoError(t, err)
	require.Len(t, nodes, 2)
	assert.Equal(t, root, crypto.Keccak256Hash(nodes[0]))
	assert.Equal(t, storageRoot, crypto.Keccak256Hash(nodes[1]))

	origin := common.HexToHash("0x1")
	slots, proof := ServiceGetStorageRangesQuery(trieDB, snaps, &GetStorageRangesPacket{
		Root: root, Accounts: []common.Hash{addrHash}, Origin: origin.Bytes(), Bytes: softResponseLimit,
	})
	require.Len(t, slots, 1)
	require.Len(t, slots[0], 1)
	slot := slots[0][0]
	_, err = statedb.VerifyRangeProof(storageRoot, origin.Bytes(), slot.Hash.Bytes(), [][]byte{slot.Hash.Bytes()}, [][]byte{slot.Body}, proof)
	assert.NoError(t, err)

	_, err = ServiceGetTrieNodesQuery(trieDB, snaps, &GetTrieNodesPacket{Root: root, Paths: []TrieNodePathSet{{}}, Bytes: softResponseLimit}, time.Now())
	assert.ErrorIs(t, err, errBadRequest)
}
