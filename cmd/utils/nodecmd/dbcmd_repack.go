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

package nodecmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kaiachain/kaia/cmd/utils"
	"github.com/kaiachain/kaia/common"
	"github.com/kaiachain/kaia/storage/database"
	"github.com/urfave/cli/v2"
)

var dbRepackCommand = &cli.Command{
	Name:   "repack",
	Usage:  "Copy the chain database in key order, into large tables and without compaction",
	Action: utils.MigrateFlags(dbRepack),
	Flags:  append([]cli.Flag{dbOutFlag}, utils.SnapshotFlags...),
	Description: `
db repack --out DIR
copies the chain database to DIR, a new directory: every LevelDB in it is
written in key order, so that it is built by table moves alone, with no
compaction, out of a few large tables, which a node reads faster than the many
small ones compactions leave. Each copy is read back and checked against the
keys and values copied. Other files, such as a freezer inside the chain
database, are copied as they are. A freezer elsewhere (--datadir.ancient) is
not copied.`,
}

func dbRepack(ctx *cli.Context) error {
	out := ctx.String(dbOutFlag.Name)
	if out == "" {
		return errors.New("--out is required")
	}
	db, dir := openDBForTool(ctx)
	dbc := *db.GetDBConfig()
	db.Close()
	if dbc.DBType != database.LevelDB {
		return fmt.Errorf("only a LevelDB chain database can be repacked, not %s", dbc.DBType)
	}
	if dbc.SingleDB {
		return errors.New("a single database chain cannot be repacked")
	}
	absOut, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if absOut == absDir || strings.HasPrefix(absOut, absDir+string(filepath.Separator)) {
		return fmt.Errorf("%s is inside the chain database %s", out, dir)
	}
	if _, err := os.Stat(absOut); err == nil {
		return fmt.Errorf("%s exists", out)
	}
	start := time.Now()
	n, err := database.RepackChainData(absDir, absOut, "", dbc.LevelDBCompression, os.Stdout)
	if err != nil {
		return err
	}
	fmt.Printf("repacked %s into %s: %s in %s\n", dir, out, common.StorageSize(n), time.Since(start).Round(time.Second))
	return nil
}
