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
	"os"
	"testing"
	"time"

	"github.com/kaiachain/kaia/blockchain/vm"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/consensus/faker"
	"github.com/kaiachain/kaia/log"
	"github.com/kaiachain/kaia/params"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/kaiachain/kaia/storage/statedb"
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

	chain.states.SetMigrationHook(func() {
		// sleep 2 seconds to write byte codes while migrating statedb
		t.Log("taking 2 seconds for testing purpose...")
		time.Sleep(2 * time.Second)
	})

	if err := chain.States().PrepareMigration(chain.CurrentBlock().NumberU64()); err != nil {
		t.Fatalf("failed to prepare state migration: %v", err)
	}

	b := chain.CurrentBlock()
	if err := chain.States().StartMigration(b.NumberU64(), b.Root()); err != nil {
		t.Fatalf("failed to start state migration: %v", err)
	}

	// write code while statedb migration
	expectedCode := []byte{0x60, 0x80, 0x60, 0x40}
	codeHash := common.BytesToHash(expectedCode)
	statedb.NewDatabase(chain.db).WriteCode(codeHash, expectedCode)

	inMigration := func() bool { return statedb.NewDatabase(chain.db).InMigration() }
	for inMigration() {
		t.Log("It is in migration, sleeping 1 second")
		time.Sleep(1 * time.Second)
	}

	// read code after deleting the original db
	actualCode := statedb.NewDatabase(chain.db).ReadCode(codeHash)
	if actualCode == nil || bytes.Compare(expectedCode, actualCode) != 0 {
		t.Fatalf("mismatch bytecodes: (expected: %v, actual: %v)", common.Bytes2Hex(expectedCode), common.Bytes2Hex(actualCode))
	}
}

// TestBlockChain_StopStateMigrationNotRunning tests that stopping a migration
// returns an error, instead of blocking, when the database is in migration but
// no migration runs, as after a restart that could not find the migration block.
func TestBlockChain_StopStateMigrationNotRunning(t *testing.T) {
	log.EnableLogForTest(log.LvlCrit, log.LvlTrace)

	dir, testdb := createLocalTestDB(t)
	defer os.RemoveAll(dir)

	gspec := &Genesis{Config: params.TestChainConfig}
	gspec.MustCommit(testdb)

	chain, err := NewBlockChain(testdb, nil, gspec.Config, faker.NewFaker(), vm.Config{})
	if err != nil {
		t.Fatalf("Failed to create local chain, %v", err)
	}
	defer chain.Stop()

	if err := statedb.NewDatabase(chain.db).CreateMigrationDBAndSetStatus(100); err != nil {
		t.Fatalf("failed to set the migration status: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- chain.States().StopMigration() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected an error as no migration runs")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("StopStateMigration blocked")
	}
}
