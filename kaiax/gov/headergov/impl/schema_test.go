package impl

import (
	"testing"

	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDeleteLegacyGovernance(t *testing.T) {
	db := database.NewMemoryDBManager()
	tb := openTables(db)
	for _, num := range []uint64{100, 200, 300} {
		require.NoError(t, tb.legacyGovs.Put(common.Int64ToByteLittleEndian(num), []byte("{}")))
	}
	writeStoredUint64Array(tb.legacyIdxHistory, StoredUint64Array{100, 300, 200}) // not sorted

	// not the last index: only the governance is deleted
	deleteLegacyGovernance(tb.legacyIdxHistory, tb.legacyGovs, 200)
	assert.Equal(t, StoredUint64Array{100, 200, 300}, ReadLegacyIdxHistory(tb.legacyIdxHistory))
	ok, err := tb.legacyGovs.Has(common.Int64ToByteLittleEndian(200))
	require.NoError(t, err)
	assert.False(t, ok)

	// the last index
	deleteLegacyGovernance(tb.legacyIdxHistory, tb.legacyGovs, 300)
	assert.Equal(t, StoredUint64Array{100, 200}, ReadLegacyIdxHistory(tb.legacyIdxHistory))
	ok, err = tb.legacyGovs.Has(common.Int64ToByteLittleEndian(300))
	require.NoError(t, err)
	assert.False(t, ok)

	// no index history
	deleteLegacyGovernance(openTables(database.NewMemoryDBManager()).legacyIdxHistory, tb.legacyGovs, 100)
}

func TestSchemaKeys(t *testing.T) {
	db := database.NewMemoryDBManager()
	tb := openTables(db)
	WriteVoteDataBlockNums(tb.voteNums, StoredUint64Array{1})
	WriteGovDataBlockNums(tb.govNums, StoredUint64Array{1})
	WriteLowestVoteScannedEpochIdx(tb.lowestScanned, 1)
	writeStoredUint64Array(tb.legacyIdxHistory, StoredUint64Array{1})
	require.NoError(t, tb.legacyGovs.Put(common.Int64ToByteLittleEndian(1), []byte("{}")))

	// stored under the keys from before the tables
	for _, key := range [][]byte{
		[]byte("governanceVoteDataBlockNums"),
		[]byte("governanceDataBlockNums"),
		[]byte("governanceLowestVoteScannedEpochIdx"),
		[]byte("governanceIdxHistory"),
		append([]byte("governance"), common.Int64ToByteLittleEndian(1)...),
	} {
		ok, err := db.GetMiscDB().Has(key)
		require.NoError(t, err)
		assert.True(t, ok, "%q", key)
	}
}
