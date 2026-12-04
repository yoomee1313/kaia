// Modifications Copyright 2024 The Kaia Authors
// Modifications Copyright 2018 The klaytn Authors
// Copyright 2018 The go-ethereum Authors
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
// This file is derived from core/rawdb/schema.go (2018/06/04).
// Modified and improved for the klaytn development.
// Modified and improved for the Kaia development.

package database

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math/big"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/hexutil"
	"github.com/kaiachain/kaia/rlp"
	"github.com/rcrowley/go-metrics"
)

// The fields below define the low level database schema prefixing.
var (
	// databaseVerisionKey tracks the current database version.
	databaseVerisionKey = []byte("DatabaseVersion")

	// headHeaderKey tracks the latest know header's hash.
	headHeaderKey = []byte("LastHeader")

	// headBlockKey tracks the latest know full block's hash.
	headBlockKey       = []byte("LastBlock")
	headBlockBackupKey = []byte("LastBlockBackup")

	// headFastBlockKey tracks the latest known incomplete block's hash during fast sync.
	headFastBlockKey       = []byte("LastFast")
	headFastBlockBackupKey = []byte("LastFastBackup")

	// fastTrieProgressKey tracks the number of trie entries imported during fast sync.
	fastTrieProgressKey = []byte("TrieSync")

	validSectionKey = []byte("count")

	sectionHeadKeyPrefix = []byte("shead")

	// snapshotKeyPrefix is a governance snapshot prefix
	snapshotKeyPrefix = []byte("snapshot")

	// snapshotJournalKey tracks the in-memory diff layers across restarts.
	snapshotJournalKey = []byte("SnapshotJournal")

	// SnapshotGeneratorKey tracks the snapshot generation marker across restarts.
	SnapshotGeneratorKey = []byte("SnapshotGenerator")

	// snapshotDisabledKey flags that the snapshot should not be maintained due to initial sync.
	snapshotDisabledKey = []byte("SnapshotDisabled")

	// snapshotRecoveryKey tracks the snapshot recovery marker across restarts.
	snapshotRecoveryKey = []byte("SnapshotRecovery")

	// snapshotSyncStatusKey tracks the snapshot sync status across restarts.
	snapshotSyncStatusKey = []byte("SnapshotSyncStatus")

	// snapshotRootKey tracks the hash of the last snapshot.
	snapshotRootKey = []byte("SnapshotRoot")

	// badBlockKey tracks the list of bad blocks seen by local
	badBlockKey = []byte("InvalidBlock")

	// Data item prefixes (use single byte to avoid mixing data types, avoid `i`, used for indexes).
	headerPrefix       = []byte("h") // headerPrefix + num (uint64 big endian) + hash -> header
	headerTDSuffix     = []byte("t") // headerPrefix + num (uint64 big endian) + hash + headerTDSuffix -> td
	headerHashSuffix   = []byte("n") // headerPrefix + num (uint64 big endian) + headerHashSuffix -> hash
	headerNumberPrefix = []byte("H") // headerNumberPrefix + hash -> num (uint64 big endian)

	blockBodyPrefix     = []byte("b") // blockBodyPrefix + num (uint64 big endian) + hash -> block body
	blockReceiptsPrefix = []byte("r") // blockReceiptsPrefix + num (uint64 big endian) + hash -> block receipts

	txLookupPrefix        = []byte("l") // txLookupPrefix + hash -> transaction/receipt lookup metadata
	SnapshotAccountPrefix = []byte("a") // SnapshotAccountPrefix + account hash -> account trie value
	SnapshotStoragePrefix = []byte("o") // SnapshotStoragePrefix + account hash + storage hash -> storage trie value
	codePrefix            = []byte("c") // codePrefix + code hash -> contract code

	preimagePrefix = []byte("secure-key-")  // preimagePrefix + hash -> preimage
	configPrefix   = []byte("klay-config-") // config prefix for the db

	pruningEnabledKey        = []byte("PruningEnabled")
	pruningMarkPrefix        = []byte("Pruning-")                                // KIP-111 pruning markings
	pruningMarkValue         = []byte{0x01}                                      // A nonempty value to store a pruning mark
	pruningMarkKeyLen        = len(pruningMarkPrefix) + 8 + common.ExtHashLength // prefix + num (uint64) + node hash
	lastPrunedBlockNumberKey = []byte("lastPrunedBlockNumber")

	// Chain index prefixes (use `i` + single byte to avoid mixing data types).
	BloomBitsIndexPrefix = []byte("iB") // BloomBitsIndexPrefix is the data table of a chain indexer to track its progress

	preimageCounter    = metrics.NewRegisteredCounter("db/preimage/total", nil)
	preimageHitCounter = metrics.NewRegisteredCounter("db/preimage/hits", nil)

	childChainTxHashPrefix          = []byte("ccTxHash")
	lastServiceChainTxReceiptKey    = []byte("LastServiceChainTxReceipt")
	lastIndexedBlockKey             = []byte("LastIndexedBlockKey")
	receiptFromParentChainKeyPrefix = []byte("receiptFromParentChain")

	parentOperatorFeePayerPrefix = []byte("parentOperatorFeePayer")
	childOperatorFeePayerPrefix  = []byte("childOperatorFeePayer")

	valueTransferTxHashPrefix = []byte("vt-tx-hash-key-") // Prefix + hash -> hash

	// bloomBitsPrefix + bit (uint16 big endian) + section (uint64 big endian) + hash -> bloom bits
	bloomBitsPrefix = []byte("B")

	senderTxHashToTxHashPrefix = []byte("SenderTxHash")

	governancePrefix     = []byte("governance")
	governanceHistoryKey = []byte("governanceIdxHistory")
	governanceStateKey   = []byte("governanceState")

	databaseDirPrefix  = []byte("databaseDirectory")
	migrationStatusKey = []byte("migrationStatus")

	migrationOldDBPathKey = []byte("migrationOldDBPath")

	stakingInfoPrefix = []byte("stakingInfo")

	supplyCheckpointPrefix        = []byte("supplyCheckpoint")
	lastSupplyCheckpointNumberKey = []byte("lastSupplyCheckpointNumber")
)

// TxLookupEntry is a positional metadata to help looking up the data content of
// a transaction or receipt given only its hash.
type TxLookupEntry struct {
	BlockHash  common.Hash
	BlockIndex uint64
	Index      uint64
}

// TxLookupKey = txLookupPrefix + hash
func TxLookupKey(hash common.Hash) []byte {
	return append(txLookupPrefix, hash.Bytes()...)
}

// AccountSnapshotKey = SnapshotAccountPrefix + hash
func AccountSnapshotKey(hash common.Hash) []byte {
	return append(SnapshotAccountPrefix, hash.Bytes()...)
}

// StorageSnapshotKey = SnapshotStoragePrefix + account hash + storage hash
func StorageSnapshotKey(accountHash, storageHash common.Hash) []byte {
	return append(append(SnapshotStoragePrefix, accountHash.Bytes()...), storageHash.Bytes()...)
}

// StorageSnapshotsKey = SnapshotStoragePrefix + account hash + storage hash
func StorageSnapshotsKey(accountHash common.Hash) []byte {
	return append(SnapshotStoragePrefix, accountHash.Bytes()...)
}

func SenderTxHashToTxHashKey(senderTxHash common.Hash) []byte {
	return append(senderTxHashToTxHashPrefix, senderTxHash.Bytes()...)
}

// CodeKey = codePrefix + hash
func CodeKey(hash common.Hash) []byte {
	return append(codePrefix, hash.Bytes()...)
}

// IsCodeKey reports whether the given byte slice is the key of contract code,
// if so return the raw code hash as well.
func IsCodeKey(key []byte) (bool, []byte) {
	if bytes.HasPrefix(key, codePrefix) && len(key) == common.HashLength+len(codePrefix) {
		return true, key[len(codePrefix):]
	}
	return false, nil
}

// BloomBitsKey = bloomBitsPrefix + bitSectionHashKey(bit, section, hash)
func BloomBitsKey(bit uint, section uint64, hash common.Hash) []byte {
	return append(append([]byte{}, bloomBitsPrefix...), bitSectionHashKey(bit, section, hash)...)
}

// TrieNodeKey = if Legacy, hash32. Otherwise, exthash
func TrieNodeKey(hash common.ExtHash) []byte {
	if hash.IsZeroExtended() {
		return hash.Unextend().Bytes()
	} else {
		return hash.Bytes()
	}
}

type PruningMark struct {
	Number uint64
	Hash   common.ExtHash
}

// pruningMarkKey is the key of a pruning mark in its table: number (uint64 big
// endian) + hash. The number comes first to sort the marks by block number, so
// that a range of block numbers can be iterated.
func pruningMarkKey(mark PruningMark) []byte {
	return append(common.Int64ToByteBigEndian(mark.Number), mark.Hash.Bytes()...)
}

// parsePruningMarkKey parses a stored pruning mark key, with its prefix.
func parsePruningMarkKey(key []byte) PruningMark {
	if len(key) != pruningMarkKeyLen {
		logger.Crit("Invalid pruningMarkKey", "key", hexutil.Encode(key))
	}
	prefixLen := len(pruningMarkPrefix)
	bNumber := key[prefixLen : prefixLen+8]
	bHash := key[prefixLen+8:]
	return PruningMark{
		Number: binary.BigEndian.Uint64(bNumber),
		Hash:   common.BytesToExtHash(bHash),
	}
}

type SupplyCheckpoint struct {
	Minted   *big.Int
	BurntFee *big.Int
}

func (c *SupplyCheckpoint) Copy() *SupplyCheckpoint {
	return &SupplyCheckpoint{
		Minted:   new(big.Int).Set(c.Minted),
		BurntFee: new(big.Int).Set(c.BurntFee),
	}
}

func supplyCheckpointKey(blockNumber uint64) []byte {
	return append(supplyCheckpointPrefix, common.Int64ToByteBigEndian(blockNumber)...)
}

// The functions below make the variable part of the keys of the tables
// (table.go) of storage, and decode their values.

// numberKey is the key of a block number: uint64 big endian.
func numberKey(number uint64) []byte {
	return common.Int64ToByteBigEndian(number)
}

// numHashKey is the key of the data of one block: number (uint64 big endian) +
// hash.
func numHashKey(number uint64, hash common.Hash) []byte {
	return append(common.Int64ToByteBigEndian(number), hash.Bytes()...)
}

// hashPairKey is the key of a storage snapshot: account hash + storage hash.
func hashPairKey(accountHash, storageHash common.Hash) []byte {
	return append(accountHash.Bytes(), storageHash.Bytes()...)
}

// bitSectionHashKey is the key of bloom bits: bit (uint16 big endian) + section
// (uint64 big endian) + hash.
func bitSectionHashKey(bit uint, section uint64, hash common.Hash) []byte {
	key := make([]byte, 10, 10+common.HashLength)
	binary.BigEndian.PutUint16(key, uint16(bit))
	binary.BigEndian.PutUint64(key[2:], section)
	return append(key, hash.Bytes()...)
}

var (
	pruningEnabledValue   = []byte("42") // A nonempty value to store the live pruning flag
	snapshotDisabledValue = []byte("42") // A nonempty value to store the snapshot disabled flag
)

var errValueLength = errors.New("unexpected value length")

func decodeHash(b []byte) (common.Hash, error)       { return common.BytesToHash(b), nil }
func decodeAddress(b []byte) (common.Address, error) { return common.BytesToAddress(b), nil }
func decodeString(b []byte) (string, error)          { return string(b), nil }

// decodeExactHash reads only values of exactly the hash length.
func decodeExactHash(b []byte) (common.Hash, error) {
	if len(b) != common.HashLength {
		return common.Hash{}, errValueLength
	}
	return common.BytesToHash(b), nil
}

// decodeBigUint64 reads a uint64 stored as big.Int bytes.
func decodeBigUint64(b []byte) (uint64, error) { return new(big.Int).SetBytes(b).Uint64(), nil }

// decodeUint64BE reads a uint64 stored as 8 bytes, big endian.
func decodeUint64BE(b []byte) (uint64, error) {
	if len(b) != 8 {
		return 0, errValueLength
	}
	return binary.BigEndian.Uint64(b), nil
}

func encodeReceipt(r *types.Receipt) ([]byte, error) {
	return rlp.EncodeToBytes((*types.ReceiptForStorage)(r))
}

func decodeReceipt(b []byte) (*types.Receipt, error) {
	r := new(types.ReceiptForStorage)
	if err := rlp.Decode(bytes.NewReader(b), r); err != nil {
		return nil, err
	}
	return (*types.Receipt)(r), nil
}

// encodeReceipts stores the receipts of a block as the RLP list of their
// storage form.
func encodeReceipts(receipts types.Receipts) ([]byte, error) {
	stored := make([]*types.ReceiptForStorage, len(receipts))
	for i, r := range receipts {
		stored[i] = (*types.ReceiptForStorage)(r)
	}
	return rlp.EncodeToBytes(stored)
}

func decodeReceipts(b []byte) (types.Receipts, error) {
	var stored []*types.ReceiptForStorage
	if err := rlp.DecodeBytes(b, &stored); err != nil {
		return nil, err
	}
	receipts := make(types.Receipts, len(stored))
	for i, r := range stored {
		receipts[i] = (*types.Receipt)(r)
	}
	return receipts, nil
}

func decodeRLP[V any](b []byte) (V, error) {
	var v V
	err := rlp.DecodeBytes(b, &v)
	return v, err
}

// decodeRLPPtr decodes into a new V.
func decodeRLPPtr[V any](b []byte) (*V, error) {
	v := new(V)
	if err := rlp.Decode(bytes.NewReader(b), v); err != nil {
		return nil, err
	}
	return v, nil
}

// decodeJSONPtr decodes into a new V.
func decodeJSONPtr[V any](b []byte) (*V, error) {
	v := new(V)
	if err := json.Unmarshal(b, v); err != nil {
		return nil, err
	}
	return v, nil
}
