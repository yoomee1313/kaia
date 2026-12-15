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
	"bytes"
	"errors"
	"fmt"
	"math/big"

	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/rlp"
)

// A frozen header in the derived format leaves out the parent hash and number,
// which are the frozen hash of the previous block and the item number. It
// starts with derivedHeaderPrefix; an RLP list starts with at least 0xc0.
const (
	derivedHeaderPrefix   = 0x02
	headerParentHashField = 0
	headerNumberField     = 7
)

func splitRLPList(data []byte) ([]rlp.RawValue, error) {
	content, rest, err := rlp.SplitList(data)
	if err != nil {
		return nil, err
	}
	if len(rest) != 0 {
		return nil, errors.New("trailing bytes after list")
	}
	var elems []rlp.RawValue
	for len(content) > 0 {
		_, _, tail, err := rlp.Split(content)
		if err != nil {
			return nil, err
		}
		elems = append(elems, content[:len(content)-len(tail)])
		content = tail
	}
	return elems, nil
}

func derivedHeaderFields(number uint64, parent common.Hash) (rlp.RawValue, rlp.RawValue) {
	p, _ := rlp.EncodeToBytes(parent)
	n, _ := rlp.EncodeToBytes(new(big.Int).SetUint64(number))
	return p, n
}

func encodeDerivedHeader(number uint64, parent common.Hash, header []byte) ([]byte, error) {
	elems, err := splitRLPList(header)
	if err != nil {
		return nil, err
	}
	if len(elems) <= headerNumberField {
		return nil, fmt.Errorf("header has %d fields", len(elems))
	}
	wantParent, wantNumber := derivedHeaderFields(number, parent)
	if !bytes.Equal(elems[headerParentHashField], wantParent) || !bytes.Equal(elems[headerNumberField], wantNumber) {
		return nil, errors.New("header parent hash or number does not match the freezer")
	}
	rest := append(append([]rlp.RawValue{}, elems[headerParentHashField+1:headerNumberField]...), elems[headerNumberField+1:]...)
	enc, err := rlp.EncodeToBytes(rest)
	if err != nil {
		return nil, err
	}
	return append([]byte{derivedHeaderPrefix}, enc...), nil
}

func decodeDerivedHeader(data []byte, number uint64, parent common.Hash) ([]byte, error) {
	rest, err := splitRLPList(data)
	if err != nil {
		return nil, err
	}
	if len(rest) < headerNumberField-1 {
		return nil, fmt.Errorf("derived header has %d fields", len(rest))
	}
	parentRLP, numberRLP := derivedHeaderFields(number, parent)
	elems := append([]rlp.RawValue{parentRLP}, rest[:headerNumberField-1]...)
	elems = append(append(elems, numberRLP), rest[headerNumberField-1:]...)
	return rlp.EncodeToBytes(elems)
}

// frozenHeader returns the header item to freeze: the derived format if it
// restores the header exactly, otherwise the header unchanged.
func frozenHeader(number uint64, parent common.Hash, header []byte) []byte {
	if number == 0 {
		return header
	}
	enc, err := encodeDerivedHeader(number, parent, header)
	if err == nil {
		var restored []byte
		if restored, err = decodeDerivedHeader(enc[1:], number, parent); err == nil {
			if bytes.Equal(restored, header) {
				return enc
			}
			err = errors.New("restored header differs")
		}
	}
	logger.Warn("Freezing header without deriving its fields", "number", number, "err", err)
	return header
}

// Receipts are stored in one of three formats. The key-value format of older
// versions is an RLP list, which starts with at least 0xc0, so a prefix byte
// below that tells the others apart.
const (
	// slimReceiptsPrefix leaves out the blooms, derived from the logs.
	slimReceiptsPrefix = 0x01
	// derivedReceiptsPrefix also leaves out every field derived from the block
	// and its transactions. It is read together with the block body.
	derivedReceiptsPrefix = 0x02
)

type slimReceiptRLP struct {
	Status          uint
	TxHash          common.Hash
	ContractAddress common.Address
	Logs            []*types.LogForStorage
	GasUsed         uint64
}

// derivedReceiptRLP keeps the contract address, since deriving it would need a
// signature recovery. It is empty unless the transaction created a contract.
type derivedReceiptRLP struct {
	Status          uint
	ContractAddress []byte
	Logs            []derivedLogRLP
	GasUsed         uint64
}

type derivedLogRLP struct {
	Address common.Address
	Topics  []common.Hash
	Data    []byte
}

var (
	errSlimReceiptsBloom    = errors.New("receipt bloom does not match its logs")
	errDerivedReceiptsField = errors.New("receipt field does not match the block")
)

func bloomMatches(r *types.ReceiptForStorage) bool {
	return types.CreateBloom(types.Receipts{(*types.Receipt)(r)}) == r.Bloom
}

func encodeSlimReceipts(receipts []*types.ReceiptForStorage) ([]byte, error) {
	slim := make([]slimReceiptRLP, len(receipts))
	for i, r := range receipts {
		if !bloomMatches(r) {
			return nil, errSlimReceiptsBloom
		}
		slim[i] = slimReceiptRLP{r.Status, r.TxHash, r.ContractAddress, make([]*types.LogForStorage, len(r.Logs)), r.GasUsed}
		for j, log := range r.Logs {
			slim[i].Logs[j] = (*types.LogForStorage)(log)
		}
	}
	enc, err := rlp.EncodeToBytes(slim)
	if err != nil {
		return nil, err
	}
	return append([]byte{slimReceiptsPrefix}, enc...), nil
}

func encodeDerivedReceipts(receipts []*types.ReceiptForStorage, hash common.Hash, number uint64, txs types.Transactions) ([]byte, error) {
	if len(receipts) != len(txs) {
		return nil, fmt.Errorf("%w: %d receipts, %d transactions", errDerivedReceiptsField, len(receipts), len(txs))
	}
	derived := make([]derivedReceiptRLP, len(receipts))
	logIndex := uint(0)
	for i, r := range receipts {
		txHash := txs[i].Hash()
		if r.TxHash != txHash {
			return nil, fmt.Errorf("%w: tx hash of receipt %d", errDerivedReceiptsField, i)
		}
		if !bloomMatches(r) {
			return nil, errSlimReceiptsBloom
		}
		derived[i] = derivedReceiptRLP{Status: r.Status, Logs: make([]derivedLogRLP, len(r.Logs)), GasUsed: r.GasUsed}
		if r.ContractAddress != (common.Address{}) {
			derived[i].ContractAddress = r.ContractAddress.Bytes()
		}
		for j, log := range r.Logs {
			if log.BlockNumber != number || log.BlockHash != hash || log.TxHash != txHash || log.TxIndex != uint(i) || log.Index != logIndex || log.Removed {
				return nil, fmt.Errorf("%w: log %d of receipt %d", errDerivedReceiptsField, j, i)
			}
			derived[i].Logs[j] = derivedLogRLP{Address: log.Address, Topics: log.Topics, Data: log.Data}
			logIndex++
		}
	}
	enc, err := rlp.EncodeToBytes(derived)
	if err != nil {
		return nil, err
	}
	return append([]byte{derivedReceiptsPrefix}, enc...), nil
}

// blockReceiptsItem returns the receipts item of a block in the smallest format
// that restores them exactly.
func blockReceiptsItem(hash common.Hash, number uint64, txs types.Transactions, receipts types.Receipts) []byte {
	storage := make([]*types.ReceiptForStorage, len(receipts))
	for i, r := range receipts {
		storage[i] = (*types.ReceiptForStorage)(r)
	}
	return slimReceiptsItem(hash, number, txs, storage, nil)
}

// frozenReceipts returns the receipts item to freeze. An item in the key-value
// format, written by an older version, is converted.
func frozenReceipts(hash common.Hash, number uint64, txs types.Transactions, data []byte) []byte {
	if len(data) > 0 && (data[0] == slimReceiptsPrefix || data[0] == derivedReceiptsPrefix) {
		return data
	}
	var receipts []*types.ReceiptForStorage
	if err := rlp.DecodeBytes(data, &receipts); err != nil {
		logger.Warn("Freezing undecodable receipts unchanged", "number", number, "err", err)
		return data
	}
	return slimReceiptsItem(hash, number, txs, receipts, data)
}

// slimReceiptsItem converts receipts into the derived format if it restores
// them exactly, else into the slim format if that does, else returns data, or
// their key-value encoding if data is nil.
func slimReceiptsItem(hash common.Hash, number uint64, txs types.Transactions, receipts []*types.ReceiptForStorage, data []byte) []byte {
	enc, err := encodeDerivedReceipts(receipts, hash, number, txs)
	if err == nil {
		return enc
	}
	logger.Warn("Storing receipts without deriving their fields", "number", number, "err", err)
	if enc, err := encodeSlimReceipts(receipts); err == nil {
		return enc
	}
	logger.Warn("Storing receipts without slimming", "number", number, "err", err)
	if data == nil {
		data = encodeRLP(receipts)
	}
	return data
}

// encodeStorageReceipts serializes the receipts in their key-value form of
// older versions.
func encodeStorageReceipts(receipts types.Receipts) []byte {
	stored := make([]*types.ReceiptForStorage, len(receipts))
	for i, r := range receipts {
		stored[i] = (*types.ReceiptForStorage)(r)
	}
	return encodeRLP(stored)
}

// decodeReceipts decodes a receipts item in any format. body is read for the
// derived format only.
func decodeReceipts(data []byte, hash common.Hash, number uint64, body func() *types.Body) (types.Receipts, error) {
	if len(data) == 0 {
		return nil, errors.New("empty receipts item")
	}
	switch data[0] {
	case derivedReceiptsPrefix:
		return decodeDerivedReceipts(data[1:], hash, number, body)
	case slimReceiptsPrefix:
		var slim []slimReceiptRLP
		if err := rlp.DecodeBytes(data[1:], &slim); err != nil {
			return nil, err
		}
		receipts := make(types.Receipts, len(slim))
		for i, s := range slim {
			r := &types.Receipt{Status: s.Status, Logs: make([]*types.Log, len(s.Logs)), TxHash: s.TxHash, ContractAddress: s.ContractAddress, GasUsed: s.GasUsed}
			for j, log := range s.Logs {
				r.Logs[j] = (*types.Log)(log)
			}
			r.Bloom = types.CreateBloom(types.Receipts{r})
			receipts[i] = r
		}
		return receipts, nil
	}
	var storageReceipts []*types.ReceiptForStorage
	if err := rlp.DecodeBytes(data, &storageReceipts); err != nil {
		return nil, err
	}
	receipts := make(types.Receipts, len(storageReceipts))
	for i, receipt := range storageReceipts {
		receipts[i] = (*types.Receipt)(receipt)
	}
	return receipts, nil
}

func decodeDerivedReceipts(data []byte, hash common.Hash, number uint64, body func() *types.Body) (types.Receipts, error) {
	var derived []derivedReceiptRLP
	if err := rlp.DecodeBytes(data, &derived); err != nil {
		return nil, err
	}
	b := body()
	if b == nil {
		return nil, errors.New("block body missing")
	}
	if len(b.Transactions) != len(derived) {
		return nil, fmt.Errorf("%d receipts, %d transactions", len(derived), len(b.Transactions))
	}
	receipts := make(types.Receipts, len(derived))
	logIndex := uint(0)
	for i, d := range derived {
		txHash := b.Transactions[i].Hash()
		r := &types.Receipt{Status: d.Status, Logs: make([]*types.Log, len(d.Logs)), TxHash: txHash, GasUsed: d.GasUsed}
		if len(d.ContractAddress) != 0 {
			r.ContractAddress = common.BytesToAddress(d.ContractAddress)
		}
		for j, l := range d.Logs {
			r.Logs[j] = &types.Log{
				Address: l.Address, Topics: l.Topics, Data: l.Data,
				BlockNumber: number, TxHash: txHash, TxIndex: uint(i), BlockHash: hash, Index: logIndex,
			}
			logIndex++
		}
		r.Bloom = types.CreateBloom(types.Receipts{r})
		receipts[i] = r
	}
	return receipts, nil
}

// slimTxLookupEntry is a TxLookupEntry without the block hash, which is the
// canonical hash of the block number.
type slimTxLookupEntry struct {
	BlockIndex uint64
	Index      uint64
}

// encodeTxLookupEntry encodes the lookup entry of the index-th transaction of
// the block. It leaves out the block hash, which the canonical chain gives.
func encodeTxLookupEntry(block *types.Block, index int) []byte {
	return encodeRLP(slimTxLookupEntry{BlockIndex: block.NumberU64(), Index: uint64(index)})
}

// decodeTxLookupEntry decodes a tx lookup entry, full or slim. A slim entry
// names the block by number only; the canonical block must hold the
// transaction, in case the entry outlived a reorg.
func (c *ChainDB) decodeTxLookupEntry(hash common.Hash, data []byte) (common.Hash, uint64, uint64) {
	var entry txLookupEntry
	if err := rlp.DecodeBytes(data, &entry); err == nil {
		return entry.BlockHash, entry.BlockIndex, entry.Index
	}
	var slim slimTxLookupEntry
	if err := rlp.DecodeBytes(data, &slim); err != nil {
		logger.Error("Invalid transaction lookup entry RLP", "hash", hash, "err", err)
		return common.Hash{}, 0, 0
	}
	blockHash := c.ReadCanonicalHash(slim.BlockIndex)
	if common.EmptyHash(blockHash) {
		return common.Hash{}, 0, 0
	}
	body := c.readBody(blockHash, slim.BlockIndex)
	if body == nil || uint64(len(body.Transactions)) <= slim.Index || body.Transactions[slim.Index].Hash() != hash {
		return common.Hash{}, 0, 0
	}
	return blockHash, slim.BlockIndex, slim.Index
}
