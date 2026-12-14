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
	govs := db.Table(database.Governances)
	for _, num := range []uint64{100, 200, 300} {
		require.NoError(t, govs.Put(common.Int64ToByteLittleEndian(num), []byte("{}")))
	}
	writeStoredUint64Array(db.Table(database.GovernanceIdxHistory), StoredUint64Array{100, 300, 200}) // not sorted

	// not the last index: only the governance is deleted
	deleteLegacyGovernance(db, 200)
	assert.Equal(t, StoredUint64Array{100, 200, 300}, ReadLegacyIdxHistory(db))
	ok, err := govs.Has(common.Int64ToByteLittleEndian(200))
	require.NoError(t, err)
	assert.False(t, ok)

	// the last index
	deleteLegacyGovernance(db, 300)
	assert.Equal(t, StoredUint64Array{100, 200}, ReadLegacyIdxHistory(db))
	ok, err = govs.Has(common.Int64ToByteLittleEndian(300))
	require.NoError(t, err)
	assert.False(t, ok)

	// no index history
	deleteLegacyGovernance(database.NewMemoryDBManager(), 100)
}
