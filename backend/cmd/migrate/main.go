// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

// Command migrate applies the embedded migrations to the database of the environment.
//
//	migrate            apply every pending migration
//	migrate down       revert every migration (the easycla schema is dropped)
//	migrate version    print the current version
//	migrate force N    record version N without running anything (one-time bootstrap)
package main

import (
	"fmt"
	"log"
	"os"
	"strconv"

	"github.com/linuxfoundation/lfx-easycla/backend/internal/db"
)

func main() {
	cfg, err := db.ConnConfigFromEnv()
	if err != nil {
		log.Fatalf("database configuration: %v", err)
	}
	mg, err := db.NewMigrator(cfg)
	if err != nil {
		log.Fatalf("migrator: %v", err)
	}
	defer func() { _ = mg.Close() }()

	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "":
		err = mg.Up()
	case "down":
		err = mg.Down()
	case "version":
		var v uint
		var dirty bool
		if v, dirty, err = mg.Version(); err == nil {
			fmt.Printf("version %d dirty %v\n", v, dirty)
		}
	case "force":
		if len(os.Args) != 3 {
			log.Fatal("usage: migrate force N")
		}
		var v int
		if v, err = strconv.Atoi(os.Args[2]); err == nil {
			err = mg.Force(v)
		}
	default:
		log.Fatalf("unknown command %q", cmd)
	}
	if err != nil {
		log.Fatalf("migrate %s: %v", cmd, err)
	}
}
