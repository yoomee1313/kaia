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

package cn

import (
	"bytes"
	"encoding/binary"
	"errors"
	"time"

	"github.com/kaiachain/kaia/blockchain"
	"github.com/kaiachain/kaia/blockchain/types"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
)

// The bloom bits of a section whose blocks are all frozen are stored without
// the section head hash in their keys. Kaia has no reorgs, so the hash only
// told apart the sections a rewind abandoned, and those are deleted with it.
// FrozenBloomSections holds how many sections are stored so.

const (
	bloomBitsShortKeyLen = 2 + 8
	bloomBitsLongKeyLen  = bloomBitsShortKeyLen + common.HashLength

	// frozenBloomBatchSections is the number of sections one step rewrites.
	frozenBloomBatchSections = 8

	frozenBloomInterval = time.Minute
)

// bloomBitsSection is the number of blocks of a bloom bits section. Tests lower it.
var bloomBitsSection = params.BloomBitsBlocks

// bloomBitsShortKey = bit (uint16 big endian) + section (uint64 big endian)
func bloomBitsShortKey(bit uint, section uint64) []byte {
	return bloomBitsKey(bit, section, common.Hash{})[:bloomBitsShortKeyLen]
}

// frozenBloomSections returns the number of sections whose bloom bits are
// stored without the section head hash.
func frozenBloomSections(db database.Tables) uint64 {
	data, err := db.Table(database.FrozenBloomSections).Get(nil)
	if err != nil || len(data) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(data)
}

func writeFrozenBloomSections(db database.Tables, sections uint64) {
	if err := db.Table(database.FrozenBloomSections).Put(nil, binary.BigEndian.AppendUint64(nil, sections)); err != nil {
		logger.Crit("Failed to store frozen bloom bits", "err", err)
	}
}

// readBloomBits returns the bloom bits of a bit of a section with head.
func readBloomBits(db database.Tables, bit uint, section uint64, head common.Hash) ([]byte, error) {
	bits := db.Table(database.BloomBits)
	if section < frozenBloomSections(db) {
		return bits.Get(bloomBitsShortKey(bit, section))
	}
	return bits.Get(bloomBitsKey(bit, section, head))
}

// trimFrozenBloomBits rewrites the bloom bits of the frozen sections without
// the section head hash, once a minute, until quit is closed.
func trimFrozenBloomBits(db database.Tables, quit chan struct{}) {
	ticker := time.NewTicker(frozenBloomInterval)
	defer ticker.Stop()
	for {
		unfreezeBloomBits(db)
		for shortenFrozenBloomBits(db, frozenBloomBatchSections) {
			select {
			case <-quit:
				return
			default:
			}
		}
		select {
		case <-ticker.C:
		case <-quit:
			return
		}
	}
}

// shortenFrozenBloomBits rewrites the bloom bits of up to n frozen sections
// without the section head hash. It stops at a section the bloom indexer has
// not stored yet, and returns whether it rewrote a section.
func shortenFrozenBloomBits(db database.Tables, n int) bool {
	frozen, resume := blockchain.PauseFreezer(db)
	defer resume()

	bits := db.Table(database.BloomBits)
	batch := bits.NewBatch()
	defer batch.Release()

	cdb := blockchain.NewChainDB(db)
	first := frozenBloomSections(db)
	next := first
	for ; next < first+uint64(n) && (next+1)*bloomBitsSection <= frozen; next++ {
		head := cdb.ReadCanonicalHash((next+1)*bloomBitsSection - 1)
		indexed, err := shortenBloomSection(bits, batch, next, head)
		if err != nil {
			logger.Error("Failed to rewrite frozen bloom bits", "section", next, "err", err)
			return false
		}
		if !indexed {
			break
		}
	}
	if next == first {
		return false
	}
	if err := batch.Write(); err != nil {
		logger.Crit("Failed to store frozen bloom bits", "err", err)
	}
	writeFrozenBloomSections(db, next)
	return true
}

// shortenBloomSection moves the bloom bits of a section to the keys without
// the section head hash, and deletes those a rewind left. It reports false if
// the bloom indexer has not stored the section yet.
func shortenBloomSection(bits database.Database, batch database.Batch, section uint64, head common.Hash) (bool, error) {
	if has, _ := bits.Has(bloomBitsKey(0, section, head)); !has {
		if has, _ := bits.Has(bloomBitsShortKey(0, section)); !has {
			return false, nil
		}
	}
	for bit := uint(0); bit < types.BloomBitLength; bit++ {
		if err := shortenBloomBit(bits, batch, bloomBitsShortKey(bit, section), head); err != nil {
			return false, err
		}
	}
	return true, nil
}

func shortenBloomBit(bits database.Database, batch database.Batch, short []byte, head common.Hash) error {
	it := bits.NewIterator(short, nil)
	defer it.Release()
	for it.Next() {
		key := it.Key()
		if len(key) != bloomBitsLongKeyLen {
			continue
		}
		if bytes.Equal(key[bloomBitsShortKeyLen:], head[:]) {
			if err := batch.Put(short, common.CopyBytes(it.Value())); err != nil {
				return err
			}
		}
		if err := batch.Delete(common.CopyBytes(key)); err != nil {
			return err
		}
	}
	return it.Error()
}

// unfreezeBloomBits deletes the short bloom bits of the sections that are no
// longer frozen, after a rewind truncated the freezer. The bloom indexer
// stores them again, with the hash.
func unfreezeBloomBits(db database.Tables) {
	frozen, resume := blockchain.PauseFreezer(db)
	defer resume()
	first, next := frozen/bloomBitsSection, frozenBloomSections(db)
	if next <= first {
		return
	}
	batch := db.Table(database.BloomBits).NewBatch()
	defer batch.Release()
	for section := first; section < next; section++ {
		for bit := uint(0); bit < types.BloomBitLength; bit++ {
			if err := batch.Delete(bloomBitsShortKey(bit, section)); err != nil {
				logger.Crit("Failed to delete frozen bloom bits", "err", err)
			}
		}
		if _, err := database.WriteBatchesOverThreshold(batch); err != nil {
			logger.Crit("Failed to delete frozen bloom bits", "err", err)
		}
	}
	if err := batch.Write(); err != nil {
		logger.Crit("Failed to delete frozen bloom bits", "err", err)
	}
	writeFrozenBloomSections(db, first)
}

// RestoreBloomSectionHeads gives the bloom bits of the frozen sections their
// section head hashes back, for a version without the freezer, once the
// blocks are unfrozen.
func RestoreBloomSectionHeads(db database.Tables) error {
	if blockchain.FrozenBlocks(db) != 0 {
		return errors.New("the blocks are still frozen")
	}
	bits := db.Table(database.BloomBits)
	batch := bits.NewBatch()
	defer batch.Release()
	cdb := blockchain.NewChainDB(db)
	sections := frozenBloomSections(db)
	for section := uint64(0); section < sections; section++ {
		head := cdb.ReadCanonicalHash((section+1)*bloomBitsSection - 1)
		for bit := uint(0); bit < types.BloomBitLength; bit++ {
			short := bloomBitsShortKey(bit, section)
			data, err := bits.Get(short)
			if err != nil {
				continue
			}
			if err := errors.Join(batch.Put(bloomBitsKey(bit, section, head), data), batch.Delete(short)); err != nil {
				return err
			}
			if _, err := database.WriteBatchesOverThreshold(batch); err != nil {
				return err
			}
		}
	}
	if err := batch.Write(); err != nil {
		return err
	}
	return db.Table(database.FrozenBloomSections).Delete(nil)
}
