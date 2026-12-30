package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/alphanusa/public_jentera_be/db"
	"github.com/alphanusa/public_jentera_be/internal/common"

	"github.com/gofiber/fiber/v3/log"
	"github.com/pressly/goose/v3"
)

const usage = `Usage: migration <command> [args]

Commands:
  up                      apply all pending migrations
  down                    roll back the latest migration
  redo                    roll back the latest migration and apply it again
  up-to <version>         apply migrations up to and including <version>
  down-to <version>       roll back every migration newer than <version> (0 rolls back all)
  status                  list migrations and when they were applied
  version                 print the current database version
  create <module> <name>  create db/migrations/<module>/<timestamp>_<name>.sql (run from the repo root)`

func main() {
	common.InitLogger()

	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	command, args := os.Args[1], os.Args[2:]
	switch command {
	case "up", "down", "redo", "up-to", "down-to", "status", "version", "create":
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s\n", command, usage)
		os.Exit(2)
	}

	// create only writes a file, so it needs neither env nor database.
	if command == "create" {
		if err := create(args); err != nil {
			log.Fatal(err)
		}
		return
	}

	if err := common.EnvInit(); err != nil {
		log.Fatal(err)
	}
	rawDB, err := common.OpenMigrationDB()
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = rawDB.Close() }()
	provider, err := db.NewProvider(rawDB)
	if err != nil {
		log.Fatal(err)
	}

	if err := run(context.Background(), provider, command, args); err != nil {
		_ = rawDB.Close()
		log.Fatal(err)
	}
}

func run(ctx context.Context, p *goose.Provider, command string, args []string) error {
	switch command {
	case "up":
		_, err := p.Up(ctx)
		return err
	case "down":
		_, err := p.Down(ctx)
		return err
	case "redo":
		if _, err := p.Down(ctx); err != nil {
			return err
		}
		_, err := p.UpByOne(ctx)
		return err
	case "up-to", "down-to":
		version, err := versionArg(args)
		if err != nil {
			return err
		}
		if command == "up-to" {
			_, err = p.UpTo(ctx, version)
		} else {
			_, err = p.DownTo(ctx, version)
		}
		return err
	case "status":
		statuses, err := p.Status(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("%-24s %s\n", "Applied At", "Migration")
		for _, s := range statuses {
			applied := "Pending"
			if !s.AppliedAt.IsZero() {
				applied = s.AppliedAt.Format("2006-01-02 15:04:05 MST")
			}
			fmt.Printf("%-24s %s\n", applied, filepath.Base(s.Source.Path))
		}
		return nil
	case "version":
		version, err := p.GetDBVersion(ctx)
		if err != nil {
			return err
		}
		fmt.Println(version)
		return nil
	}
	return fmt.Errorf("unknown command %q", command)
}

func versionArg(args []string) (int64, error) {
	if len(args) != 1 {
		return 0, fmt.Errorf("expected one version argument, for example 20260301000000")
	}
	version, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil || version < 0 {
		return 0, fmt.Errorf("invalid version %q", args[0])
	}
	return version, nil
}

// create writes an empty, timestamped SQL migration into the module's folder. A new
// module folder must also be added to the embeds in db/migration.go.
func create(args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: migration create <module> <name>")
	}
	dir := filepath.Join("db", "migrations", args[0])
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return fmt.Errorf("%s does not exist: run from the repo root, or create the folder and register it in db/migration.go first", dir)
	}
	return goose.Create(nil, dir, args[1], "sql")
}
