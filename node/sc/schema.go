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

package sc

import (
	"encoding/binary"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
)

// bridgeTables are the tables of the bridge, opened from the chain database of
// the main or sub bridge.
type bridgeTables struct {
	// childChainTxHashes has the hash of the parent chain tx with the
	// anchoring data of a child chain block, under the block hash.
	childChainTxHashes database.Database
	// lastIndexedBlock has the last child chain block number indexed by the
	// main bridge.
	lastIndexedBlock database.Database
	// anchoredBlock has the latest block number anchored to the parent chain.
	anchoredBlock database.Database
	// receiptsFromParentChain has the receipt of the anchoring tx from the
	// parent chain, under the child chain block hash.
	receiptsFromParentChain database.Database
	// handleTxHashes has the handle value transfer tx hash, under the request
	// value transfer tx hash.
	handleTxHashes database.Database
	// parentFeePayer and childFeePayer have the fee payers of the operators.
	parentFeePayer database.Database
	childFeePayer  database.Database
}

func openBridgeTables(db database.Tables) bridgeTables {
	return bridgeTables{
		childChainTxHashes:      db.Table(database.ChildChainTxHashes),
		lastIndexedBlock:        db.Table(database.LastIndexedBlock),
		anchoredBlock:           db.Table(database.AnchoredBlock),
		receiptsFromParentChain: db.Table(database.ReceiptsFromParentChain),
		handleTxHashes:          db.Table(database.HandleTxHashes),
		parentFeePayer:          db.Table(database.ParentOperatorFeePayer),
		childFeePayer:           db.Table(database.ChildOperatorFeePayer),
	}
}

func readHash(db database.Database, key common.Hash) common.Hash {
	b, _ := db.Get(key.Bytes())
	return common.BytesToHash(b)
}

func writeHash(db database.Database, key, value common.Hash) {
	if err := db.Put(key.Bytes(), value.Bytes()); err != nil {
		logger.Crit("Failed to store tx hash", "key", key.String(), "value", value.String(), "err", err)
	}
}

// readBlockNumber returns 0 if there is no block number.
func readBlockNumber(db database.Database) uint64 {
	b, err := db.Get(nil)
	if err != nil || len(b) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(b)
}

func writeBlockNumber(db database.Database, blockNum uint64) {
	if err := db.Put(nil, common.Int64ToByteBigEndian(blockNum)); err != nil {
		logger.Crit("Failed to store block number", "blockNumber", blockNum, "err", err)
	}
}

func readReceiptFromParentChain(db database.Database, blockHash common.Hash) *types.Receipt {
	b, err := db.Get(blockHash.Bytes())
	if err != nil {
		return nil
	}
	receipt := new(types.ReceiptForStorage)
	if err := rlp.DecodeBytes(b, receipt); err != nil {
		logger.Error("Invalid Receipt RLP received from parent chain", "err", err)
		return nil
	}
	return (*types.Receipt)(receipt)
}

func writeReceiptFromParentChain(db database.Database, blockHash common.Hash, receipt *types.Receipt) {
	b, err := rlp.EncodeToBytes((*types.ReceiptForStorage)(receipt))
	if err != nil {
		logger.Crit("Failed to encode receipt from parent chain", "err", err)
	}
	if err := db.Put(blockHash.Bytes(), b); err != nil {
		logger.Crit("Failed to store receipt received from parent chain", "receipt.TxHash", receipt.TxHash, "err", err)
	}
}

func readFeePayer(db database.Database) common.Address {
	b, _ := db.Get(nil)
	return common.BytesToAddress(b)
}

func writeFeePayer(db database.Database, feePayer common.Address) {
	if err := db.Put(nil, feePayer.Bytes()); err != nil {
		logger.Crit("Failed to store operator fee payer", "feePayer", feePayer.String(), "err", err)
	}
}

// anchorDB keeps the anchored block number for the KAS anchor.
type anchorDB struct{ db database.Database }

func (a anchorDB) ReadAnchoredBlockNumber() uint64          { return readBlockNumber(a.db) }
func (a anchorDB) WriteAnchoredBlockNumber(blockNum uint64) { writeBlockNumber(a.db, blockNum) }
