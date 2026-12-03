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
	"math/big"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/common/hexutil"
	"github.com/kaiachain/kaia/params"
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

// headerKey = headerPrefix + num (uint64 big endian) + hash
func headerKey(number uint64, hash common.Hash) []byte {
	return append(append(headerPrefix, common.Int64ToByteBigEndian(number)...), hash.Bytes()...)
}

// headerTDKey = headerPrefix + num (uint64 big endian) + hash + headerTDSuffix
func headerTDKey(number uint64, hash common.Hash) []byte {
	return append(headerKey(number, hash), headerTDSuffix...)
}

// headerHashKey = headerPrefix + num (uint64 big endian) + headerHashSuffix
func headerHashKey(number uint64) []byte {
	return append(append(headerPrefix, common.Int64ToByteBigEndian(number)...), headerHashSuffix...)
}

// headerNumberKey = headerNumberPrefix + hash
func headerNumberKey(hash common.Hash) []byte {
	return append(headerNumberPrefix, hash.Bytes()...)
}

// blockBodyKey = blockBodyPrefix + num (uint64 big endian) + hash
func blockBodyKey(number uint64, hash common.Hash) []byte {
	return append(append(blockBodyPrefix, common.Int64ToByteBigEndian(number)...), hash.Bytes()...)
}

// blockReceiptsKey = blockReceiptsPrefix + num (uint64 big endian) + hash
func blockReceiptsKey(number uint64, hash common.Hash) []byte {
	return append(append(blockReceiptsPrefix, common.Int64ToByteBigEndian(number)...), hash.Bytes()...)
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

// preimageKey = preimagePrefix + hash
func preimageKey(hash common.Hash) []byte {
	return append(preimagePrefix, hash.Bytes()...)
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

// configKey = configPrefix + hash
func configKey(hash common.Hash) []byte {
	return append(configPrefix, hash.Bytes()...)
}

func sectionHeadKey(encodedSection []byte) []byte {
	return append(sectionHeadKeyPrefix, encodedSection...)
}

func snapshotKey(hash common.Hash) []byte {
	return append(snapshotKeyPrefix, hash[:]...)
}

func childChainTxHashKey(ccBlockHash common.Hash) []byte {
	return append(childChainTxHashPrefix, ccBlockHash.Bytes()...)
}

func receiptFromParentChainKey(blockHash common.Hash) []byte {
	return append(receiptFromParentChainKeyPrefix, blockHash.Bytes()...)
}

func valueTransferTxHashKey(rTxHash common.Hash) []byte {
	return append(valueTransferTxHashPrefix, rTxHash.Bytes()...)
}

// bloomBitsKey = bloomBitsPrefix + bit (uint16 big endian) + section (uint64 big endian) + hash
func BloomBitsKey(bit uint, section uint64, hash common.Hash) []byte {
	key := append(append(bloomBitsPrefix, make([]byte, 10)...), hash.Bytes()...)

	binary.BigEndian.PutUint16(key[1:], uint16(bit))
	binary.BigEndian.PutUint64(key[3:], section)

	return key
}

func makeKey(prefix []byte, num uint64) []byte {
	byteKey := common.Int64ToByteLittleEndian(num)
	return append(prefix, byteKey...)
}

func databaseDirKey(dbEntryType uint64) []byte {
	return append(databaseDirPrefix, common.Int64ToByteBigEndian(dbEntryType)...)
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

// TriePruningMarkKey = prefix + number + hash
// Block number comes first to sort the entries by block numbers.
// Later we can iterate through the marks and extract any given block number range.
func pruningMarkKey(mark PruningMark) []byte {
	bNumber := make([]byte, 8)
	binary.BigEndian.PutUint64(bNumber, mark.Number)
	bHash := mark.Hash.Bytes()
	return append(append(pruningMarkPrefix, bNumber...), bHash...)
}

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

// The tables below are what the DBManager reads and writes through read, has,
// write and del (table.go). Each uses the key function above.

// fixedKey is the key function of a table with one value.
func fixedKey(key []byte) func(struct{}) []byte {
	return func(struct{}) []byte { return key }
}

// numHash is the key of the data of one block.
type numHash struct {
	number uint64
	hash   common.Hash
}

// Chain: headers, canonical hashes, bodies, receipts and total blockscores.
var (
	headers = Table[numHash, *types.Header]{
		name: "header", db: headerDB,
		key:    func(k numHash) []byte { return headerKey(k.number, k.hash) },
		encode: encodeRLP[*types.Header], decode: decodeRLPPtr[types.Header],
	}
	canonicalHashes = Table[uint64, common.Hash]{
		name: "canonical hash", db: headerDB, key: headerHashKey, encode: encodeHash, decode: decodeHash,
	}
	bodies = Table[numHash, *types.Body]{
		name: "body", db: BodyDB,
		key:    func(k numHash) []byte { return blockBodyKey(k.number, k.hash) },
		encode: encodeRLP[*types.Body], decode: decodeRLPPtr[types.Body],
	}
	receipts = Table[numHash, types.Receipts]{
		name: "receipts", db: ReceiptsDB,
		key:    func(k numHash) []byte { return blockReceiptsKey(k.number, k.hash) },
		encode: encodeReceipts, decode: decodeReceipts,
	}
	totalBlockScores = Table[numHash, *big.Int]{
		name: "total blockscore", db: MiscDB,
		key:    func(k numHash) []byte { return headerTDKey(k.number, k.hash) },
		encode: encodeRLP[*big.Int], decode: decodeRLPPtr[big.Int],
	}
)

// State: trie nodes, contract code, preimages, the snapshot and pruning marks.
var (
	trieNodes = Table[common.ExtHash, []byte]{
		name: "trie node", db: StateTrieDB, key: TrieNodeKey, encode: rawBytes, decode: rawBytes,
	}
	codes = Table[common.Hash, []byte]{
		name: "contract code", db: StateTrieDB, key: CodeKey, encode: rawBytes, decode: rawBytes,
	}
	legacyCodes = Table[common.Hash, []byte]{
		name: "contract code (legacy key)", db: StateTrieDB,
		key:    func(h common.Hash) []byte { return h.Bytes() },
		encode: rawBytes, decode: rawBytes,
	}
	preimages = Table[common.Hash, []byte]{
		name: "preimage", db: StateTrieDB, key: preimageKey, encode: rawBytes, decode: rawBytes,
	}
	accountSnapshots = Table[common.Hash, []byte]{
		name: "account snapshot", db: SnapshotDB, key: AccountSnapshotKey, encode: rawBytes, decode: rawBytes,
	}
	storageSnapshots = Table[[2]common.Hash, []byte]{
		name: "storage snapshot", db: SnapshotDB,
		key:    func(k [2]common.Hash) []byte { return StorageSnapshotKey(k[0], k[1]) },
		encode: rawBytes, decode: rawBytes,
	}
	snapshotRoot = Table[struct{}, common.Hash]{
		name: "snapshot root", db: SnapshotDB, key: fixedKey(snapshotRootKey), encode: encodeHash, decode: decodeExactHash,
	}
	snapshotJournal = Table[struct{}, []byte]{
		name: "snapshot journal", db: SnapshotDB, key: fixedKey(snapshotJournalKey), encode: rawBytes, decode: rawBytes,
	}
	snapshotGenerator = Table[struct{}, []byte]{
		name: "snapshot generator", db: SnapshotDB, key: fixedKey(SnapshotGeneratorKey), encode: rawBytes, decode: rawBytes,
	}
	snapshotDisabled = Table[struct{}, struct{}]{
		name: "snapshot disabled", db: SnapshotDB, key: fixedKey(snapshotDisabledKey), encode: encodeFlag([]byte("42")), decode: decodeFlag,
	}
	snapshotRecovery = Table[struct{}, uint64]{
		name: "snapshot recovery", db: SnapshotDB, key: fixedKey(snapshotRecoveryKey), encode: EncodeUint64BE, decode: DecodeUint64BE,
	}
	snapshotSyncStatus = Table[struct{}, []byte]{
		name: "snapshot sync status", db: SnapshotDB, key: fixedKey(snapshotSyncStatusKey), encode: rawBytes, decode: rawBytes,
	}
	pruningEnabled = Table[struct{}, struct{}]{
		name: "live pruning", db: MiscDB, key: fixedKey(pruningEnabledKey), encode: encodeFlag([]byte("42")), decode: decodeFlag,
	}
	pruningMarks = Table[PruningMark, struct{}]{
		name: "pruning mark", db: MiscDB, key: pruningMarkKey, encode: encodeFlag(pruningMarkValue), decode: decodeFlag,
	}
	// lastPrunedBlock holds the number in little endian.
	lastPrunedBlock = Table[struct{}, []byte]{
		name: "last pruned block", db: MiscDB, key: fixedKey(lastPrunedBlockNumberKey), encode: rawBytes, decode: rawBytes,
	}
	// The snapshot generation writes merkle proof nodes under their hashes.
	merkleProofNodes = Table[[]byte, []byte]{
		name: "merkle proof node", db: MiscDB, key: func(k []byte) []byte { return k }, encode: rawBytes, decode: rawBytes,
	}
)

// Index: block hash to number, tx lookup entries, sender tx hashes and bloom bits.
var (
	headerNumbers = Table[common.Hash, uint64]{
		name: "hash to number", db: headerDB, key: headerNumberKey, encode: EncodeUint64BE, decode: DecodeUint64BE,
	}
	txLookups = Table[common.Hash, *TxLookupEntry]{
		name: "tx lookup", db: TxLookUpEntryDB, key: TxLookupKey, encode: encodeRLP[*TxLookupEntry], decode: decodeRLPPtr[TxLookupEntry],
	}
	senderTxHashes = Table[common.Hash, common.Hash]{
		name: "sender tx hash", db: MiscDB, key: SenderTxHashToTxHashKey, encode: encodeHash, decode: decodeHash,
	}
	// The callers make the keys of bloomBits with BloomBitsKey.
	bloomBits = Table[[]byte, []byte]{
		name: "bloom bits", db: MiscDB, key: func(k []byte) []byte { return k }, encode: rawBytes, decode: rawBytes,
	}
	validSections = Table[struct{}, []byte]{
		name: "bloom valid sections", db: MiscDB, key: fixedKey(validSectionKey), encode: rawBytes, decode: rawBytes,
	}
	sectionHeads = Table[[]byte, common.Hash]{
		name: "bloom section head", db: MiscDB, key: sectionHeadKey, encode: encodeHash, decode: decodeHash,
	}
)

// Metadata: head markers, progress of background work, the chain config, the
// database version and directories, legacy governance data and the service
// chain data.
var (
	headHeaderHash = Table[struct{}, common.Hash]{
		name: "head header", db: headerDB, key: fixedKey(headHeaderKey), encode: encodeHash, decode: decodeHash,
	}
	headBlockHash = Table[struct{}, common.Hash]{
		name: "head block", db: headerDB, key: fixedKey(headBlockKey), encode: encodeHash, decode: decodeHash,
	}
	headBlockBackupHash = Table[struct{}, common.Hash]{
		name: "head block backup", db: headerDB, key: fixedKey(headBlockBackupKey), encode: encodeHash, decode: decodeHash,
	}
	headFastBlockHash = Table[struct{}, common.Hash]{
		name: "head fast block", db: headerDB, key: fixedKey(headFastBlockKey), encode: encodeHash, decode: decodeHash,
	}
	headFastBlockBackupHash = Table[struct{}, common.Hash]{
		name: "head fast block backup", db: headerDB, key: fixedKey(headFastBlockBackupKey), encode: encodeHash, decode: decodeHash,
	}
	fastTrieProgress = Table[struct{}, uint64]{
		name: "fast sync trie progress", db: MiscDB, key: fixedKey(fastTrieProgressKey), encode: encodeBigUint64, decode: decodeBigUint64,
	}
	databaseVersion = Table[struct{}, uint64]{
		name: "database version", db: MiscDB, key: fixedKey(databaseVerisionKey), encode: encodeRLP[uint64], decode: decodeRLP[uint64],
	}
	databaseDirs = Table[DBEntryType, string]{
		name: "database directory", db: MiscDB,
		key:    func(e DBEntryType) []byte { return databaseDirKey(uint64(e)) },
		encode: encodeString, decode: decodeString,
	}
	migrationStatus = Table[struct{}, uint64]{
		name: "state trie migration", db: MiscDB, key: fixedKey(migrationStatusKey), encode: EncodeUint64BE, decode: DecodeUint64BE,
	}
	migrationOldDBPath = Table[struct{}, string]{
		name: "old state trie path", db: MiscDB, key: fixedKey(migrationOldDBPathKey), encode: encodeString, decode: decodeString,
	}
	chainConfigs = Table[common.Hash, *params.ChainConfig]{
		name: "chain config", db: MiscDB, key: configKey, encode: encodeJSON[*params.ChainConfig], decode: decodeJSONPtr[params.ChainConfig],
	}
	badBlocks = Table[struct{}, []byte]{
		name: "bad blocks", db: MiscDB, key: fixedKey(badBlockKey), encode: rawBytes, decode: rawBytes,
	}
	istanbulSnapshots = Table[common.Hash, []byte]{
		name: "istanbul snapshot (legacy)", db: MiscDB, key: snapshotKey, encode: rawBytes, decode: rawBytes,
	}
	governances = Table[uint64, []byte]{
		name: "governance (legacy)", db: MiscDB,
		key:    func(n uint64) []byte { return makeKey(governancePrefix, n) },
		encode: rawBytes, decode: rawBytes,
	}
	governanceIdxHistory = Table[struct{}, []byte]{
		name: "governance index (legacy)", db: MiscDB, key: fixedKey(governanceHistoryKey), encode: rawBytes, decode: rawBytes,
	}
	governanceState = Table[struct{}, []byte]{
		name: "governance state (legacy)", db: MiscDB, key: fixedKey(governanceStateKey), encode: rawBytes, decode: rawBytes,
	}
	childChainTxHashes = Table[common.Hash, common.Hash]{
		name: "anchoring tx", db: bridgeServiceDB, key: childChainTxHashKey, encode: encodeHash, decode: decodeHash,
	}
	lastIndexedBlock = Table[struct{}, uint64]{
		name: "last indexed block", db: bridgeServiceDB, key: fixedKey(lastIndexedBlockKey), encode: EncodeUint64BE, decode: DecodeUint64BE,
	}
	anchoredBlock = Table[struct{}, uint64]{
		name: "last anchored block", db: bridgeServiceDB, key: fixedKey(lastServiceChainTxReceiptKey), encode: EncodeUint64BE, decode: DecodeUint64BE,
	}
	receiptsFromParentChain = Table[common.Hash, *types.Receipt]{
		name: "receipt from parent chain", db: bridgeServiceDB, key: receiptFromParentChainKey, encode: encodeReceipt, decode: decodeReceipt,
	}
	handleTxHashes = Table[common.Hash, common.Hash]{
		name: "handle value transfer tx", db: bridgeServiceDB, key: valueTransferTxHashKey, encode: encodeHash, decode: decodeHash,
	}
	parentOperatorFeePayer = Table[struct{}, common.Address]{
		name: "parent operator fee payer", db: bridgeServiceDB, key: fixedKey(parentOperatorFeePayerPrefix), encode: encodeAddress, decode: decodeAddress,
	}
	childOperatorFeePayer = Table[struct{}, common.Address]{
		name: "child operator fee payer", db: bridgeServiceDB, key: fixedKey(childOperatorFeePayerPrefix), encode: encodeAddress, decode: decodeAddress,
	}
)
