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

package blockchain

import (
	"bytes"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/consensus/faker"
	"github.com/kaiachain/kaia/log"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createLocalTestDB(t *testing.T) (string, database.DBManager) {
	dir, err := os.MkdirTemp("", "kaia-test-migration-")
	if err != nil {
		t.Fatalf("failed to create a database: %v", err)
	}
	dbc := &database.DBConfig{Dir: dir, DBType: database.LevelDB, LevelDBCacheSize: 128, PebbleDBCacheSize: 128, OpenFilesLimit: 128}
	db := database.NewDBManager(dbc)
	return dir, db
}

func TestBlockChain_migrateState(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)

	dir, testdb := createLocalTestDB(t)
	defer os.RemoveAll(dir)

	var (
		gspec = &Genesis{Config: params.TestChainConfig}
		_     = gspec.MustCommit(testdb)
	)

	chain, err := NewBlockChain(testdb, nil, gspec.Config, faker.NewFaker(), vm.Config{})
	if err != nil {
		t.Fatalf("Failed to create local chain, %v", err)
	}
	defer chain.Stop()

	chain.testMigrationHook = func() {
		// sleep 2 seconds to write byte codes while migrating statedb
		t.Log("taking 2 seconds for testing purpose...")
		time.Sleep(2 * time.Second)
	}

	if err := chain.PrepareStateMigration(); err != nil {
		t.Fatalf("failed to prepare state migration: %v", err)
	}

	b := chain.CurrentBlock()
	if err := chain.StartStateMigration(b.NumberU64(), b.Root()); err != nil {
		t.Fatalf("failed to start state migration: %v", err)
	}

	// write code while statedb migration
	expectedCode := []byte{0x60, 0x80, 0x60, 0x40}
	codeHash := common.BytesToHash(expectedCode)
	chain.stateCache.TrieDB().DiskDB().WriteCode(codeHash, expectedCode)

	for chain.db.InMigration() {
		t.Log("It is in migration, sleeping 1 second")
		time.Sleep(1 * time.Second)
	}

	// read code after deleting the original db
	actualCode := chain.db.ReadCode(codeHash)
	if actualCode == nil || bytes.Compare(expectedCode, actualCode) != 0 {
		t.Fatalf("mismatch bytecodes: (expected: %v, actual: %v)", common.Bytes2Hex(expectedCode), common.Bytes2Hex(actualCode))
	}
}

// newMigrationTestChain returns a chain on a local database.
func newMigrationTestChain(t *testing.T) *BlockChain {
	testdb := database.NewDBManager(&database.DBConfig{Dir: t.TempDir(), DBType: database.LevelDB, LevelDBCacheSize: 128, OpenFilesLimit: 128})
	t.Cleanup(testdb.Close)
	gspec := &Genesis{Config: params.TestChainConfig}
	gspec.MustCommit(testdb)
	chain, err := NewBlockChain(testdb, nil, gspec.Config, faker.NewFaker(), vm.Config{})
	require.NoError(t, err)
	t.Cleanup(chain.Stop)
	return chain
}

// stopStateMigration stops the migration of chain, and fails if it hangs.
func stopStateMigration(t *testing.T, chain *BlockChain) error {
	result := make(chan error, 1)
	go func() { result <- chain.StopStateMigration() }()
	select {
	case err := <-result:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("StopStateMigration hangs")
		return nil
	}
}

func waitMigrationEnds(t *testing.T, chain *BlockChain) {
	require.Eventually(t, func() bool { return !chain.db.InMigration() }, 5*time.Second, 10*time.Millisecond)
}

// TestBlockChain_StopStateMigration_AfterCopy tests that a migration stops after
// it has copied the state, and that the stop does not reach the next migration.
func TestBlockChain_StopStateMigration_AfterCopy(t *testing.T) {
	chain := newMigrationTestChain(t)
	b := chain.CurrentBlock()

	// The genesis state is empty, so the migration has nothing left to copy.
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	defer release()
	chain.testMigrationHook = func() { <-hold }
	require.NoError(t, chain.StartStateMigration(1, b.Root()))
	assert.NoError(t, stopStateMigration(t, chain))
	release()
	waitMigrationEnds(t, chain)
	assert.Eventually(t, func() bool { return errors.Is(migrationErr(chain), errStopStateMigration) }, time.Second, 10*time.Millisecond)

	require.NoError(t, chain.StartStateMigration(2, b.Root()))
	waitMigrationEnds(t, chain)
	assert.NoError(t, migrationErr(chain), "stopped by the stop of the last migration")
}

// TestBlockChain_StopStateMigration_NotRunning tests that stopping fails when
// the database is in migration but no migration runs, as after a restart that
// could not find the migration block.
func TestBlockChain_StopStateMigration_NotRunning(t *testing.T) {
	chain := newMigrationTestChain(t)
	require.NoError(t, chain.db.CreateMigrationDBAndSetStatus(100))
	assert.Error(t, stopStateMigration(t, chain))
}

func migrationErr(chain *BlockChain) error {
	_, _, _, _, _, _, err := chain.StateMigrationStatus()
	return err
}
