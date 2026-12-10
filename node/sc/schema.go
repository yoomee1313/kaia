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
	"bytes"
	"encoding/binary"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/rlp"
	"github.com/kaiachain/kaia/storage/database"
)

// writeChildChainTxHash writes stores a transaction hash of a transaction which contains
// AnchoringData, with the key made with given child chain block hash.
func writeChildChainTxHash(db database.Tables, ccBlockHash common.Hash, ccTxHash common.Hash) {
	if err := db.Table(database.ChildChainTxHashes).Put(ccBlockHash.Bytes(), ccTxHash.Bytes()); err != nil {
		logger.Crit("Failed to store ChildChainTxHash", "ccBlockHash", ccBlockHash.String(), "ccTxHash", ccTxHash.String(), "err", err)
	}
}

// convertChildChainBlockHashToParentChainTxHash returns a transaction hash of a transaction which contains
// AnchoringData, with the key made with given child chain block hash.
func convertChildChainBlockHashToParentChainTxHash(db database.Tables, scBlockHash common.Hash) common.Hash {
	data, _ := db.Table(database.ChildChainTxHashes).Get(scBlockHash.Bytes())
	if len(data) == 0 {
		return common.Hash{}
	}
	return common.BytesToHash(data)
}

// writeLastIndexedBlockNumber writes the block number which is indexed lastly.
func writeLastIndexedBlockNumber(db database.Tables, blockNum uint64) {
	if err := db.Table(database.LastIndexedBlock).Put(nil, common.Int64ToByteBigEndian(blockNum)); err != nil {
		logger.Crit("Failed to store LastIndexedBlockNumber", "blockNumber", blockNum, "err", err)
	}
}

// getLastIndexedBlockNumber returns the last block number which is indexed.
func getLastIndexedBlockNumber(db database.Tables) uint64 {
	data, _ := db.Table(database.LastIndexedBlock).Get(nil)
	if len(data) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(data)
}

// writeHandleTxHashFromRequestTxHash writes handle value transfer tx hash
// with corresponding request value transfer tx hash.
func writeHandleTxHashFromRequestTxHash(db database.Tables, rTx, hTx common.Hash) {
	if err := db.Table(database.HandleTxHashes).Put(rTx.Bytes(), hTx.Bytes()); err != nil {
		logger.Crit("Failed to store handle value transfer tx hash", "request tx hash", rTx.String(), "handle tx hash", hTx.String(), "err", err)
	}
}

// readHandleTxHashFromRequestTxHash returns handle value transfer tx hash
// with corresponding the given request value transfer tx hash.
func readHandleTxHashFromRequestTxHash(db database.Tables, rTx common.Hash) common.Hash {
	data, _ := db.Table(database.HandleTxHashes).Get(rTx.Bytes())
	if len(data) == 0 {
		return common.Hash{}
	}
	return common.BytesToHash(data)
}

// writeReceiptFromParentChain writes a receipt received from parent chain to child chain
// with corresponding block hash. It assumes that a child chain has only one parent chain.
func writeReceiptFromParentChain(db database.Tables, blockHash common.Hash, receipt *types.Receipt) {
	receiptForStorage := (*types.ReceiptForStorage)(receipt)
	byte, err := rlp.EncodeToBytes(receiptForStorage)
	if err != nil {
		logger.Crit("Failed to RLP encode receipt received from parent chain", "receipt.TxHash", receipt.TxHash, "err", err)
	}
	if err = db.Table(database.ReceiptsFromParentChain).Put(blockHash.Bytes(), byte); err != nil {
		logger.Crit("Failed to store receipt received from parent chain", "receipt.TxHash", receipt.TxHash, "err", err)
	}
}

// readReceiptFromParentChain returns a receipt received from parent chain to child chain
// with corresponding block hash. It assumes that a child chain has only one parent chain.
func readReceiptFromParentChain(db database.Tables, blockHash common.Hash) *types.Receipt {
	data, _ := db.Table(database.ReceiptsFromParentChain).Get(blockHash.Bytes())
	if data == nil || len(data) == 0 {
		return nil
	}
	serviceChainTxReceipt := new(types.ReceiptForStorage)
	if err := rlp.Decode(bytes.NewReader(data), serviceChainTxReceipt); err != nil {
		logger.Error("Invalid Receipt RLP received from parent chain", "err", err)
		return nil
	}
	return (*types.Receipt)(serviceChainTxReceipt)
}

// writeAnchoredBlockNumber writes the block number whose data has been anchored to the parent chain.
func writeAnchoredBlockNumber(db database.Tables, blockNum uint64) {
	if err := db.Table(database.AnchoredBlock).Put(nil, common.Int64ToByteBigEndian(blockNum)); err != nil {
		logger.Crit("Failed to store LatestServiceChainBlockNum", "blockNumber", blockNum, "err", err)
	}
}

// readAnchoredBlockNumber returns the latest block number whose data has been anchored to the parent chain.
func readAnchoredBlockNumber(db database.Tables) uint64 {
	data, _ := db.Table(database.AnchoredBlock).Get(nil)
	if len(data) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(data)
}

// writeParentOperatorFeePayer writes a fee payer of parent operator.
func writeParentOperatorFeePayer(db database.Tables, feePayer common.Address) {
	if err := db.Table(database.ParentOperatorFeePayer).Put(nil, feePayer.Bytes()); err != nil {
		logger.Crit("Failed to store parent operator fee payer", "feePayer", feePayer.String(), "err", err)
	}
}

// readParentOperatorFeePayer returns a fee payer of parent operator.
func readParentOperatorFeePayer(db database.Tables) common.Address {
	data, _ := db.Table(database.ParentOperatorFeePayer).Get(nil)
	if data == nil || len(data) == 0 {
		return common.Address{}
	}
	return common.BytesToAddress(data)
}

// writeChildOperatorFeePayer writes a fee payer of child operator.
func writeChildOperatorFeePayer(db database.Tables, feePayer common.Address) {
	if err := db.Table(database.ChildOperatorFeePayer).Put(nil, feePayer.Bytes()); err != nil {
		logger.Crit("Failed to store parent operator fee payer", "feePayer", feePayer.String(), "err", err)
	}
}

// readChildOperatorFeePayer returns a fee payer of child operator.
func readChildOperatorFeePayer(db database.Tables) common.Address {
	data, _ := db.Table(database.ChildOperatorFeePayer).Get(nil)
	if data == nil || len(data) == 0 {
		return common.Address{}
	}
	return common.BytesToAddress(data)
}

// anchorDB is the anchoring data in a database, for the KAS anchor.
type anchorDB struct {
	db database.Tables
}

func (a anchorDB) WriteAnchoredBlockNumber(blockNum uint64) {
	writeAnchoredBlockNumber(a.db, blockNum)
}

func (a anchorDB) ReadAnchoredBlockNumber() uint64 {
	return readAnchoredBlockNumber(a.db)
}
