package db

import (
	"context"
	"database/sql"
	"embed"
	"io/fs"
	"log/slog"

	"template/internal/common"

	"github.com/gofiber/fiber/v3/log"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// Setiap modul memiliki folder migrasinya sendiri di bawah db/migrations/<modul>.
// Setiap folder wajib berisi minimal satu file .sql, karena directive embed gagal
// untuk pola yang tidak cocok dengan file apa pun.
//
//go:embed migrations/auth/*.sql
var authMigrationsFS embed.FS

//go:embed migrations/user/*.sql
var userMigrationsFS embed.FS

//go:embed migrations/master/*.sql
var masterMigrationsFS embed.FS

//go:embed migrations/template/*.sql
var templateMigrationsFS embed.FS

//go:embed migrations/uploads/*.sql
var uploadsMigrationsFS embed.FS

//go:embed migrations/audit/*.sql
var auditMigrationsFS embed.FS

// migrationSources lists the migration folder of every module. A module made by
// make new-module adds its own from an init function in db/migrations_<name>.go,
// so adding a module changes no shared file. Package variables are set before any
// init function runs, so those appends always land after this list.
var migrationSources = []fs.ReadDirFS{
	subFS(authMigrationsFS, "migrations/auth"),
	subFS(userMigrationsFS, "migrations/user"),
	subFS(masterMigrationsFS, "migrations/master"),
	subFS(templateMigrationsFS, "migrations/template"),
	subFS(uploadsMigrationsFS, "migrations/uploads"),
	subFS(auditMigrationsFS, "migrations/audit"),
}

// migrationsFS merges the migrations of every module into one virtual
// "migrations" directory that goose understands. They run in file name order (the
// goose timestamp) across module folders, not in the order of migrationSources.
// It is built when called, after every init function has added its source.
func migrationsFS() fs.FS {
	return mergedMigrationsFS{sources: migrationSources}
}

// NewProvider returns a goose provider for the merged migrations of all modules.
// It holds a Postgres advisory lock while it runs, so replicas that start at the
// same time wait for each other instead of running the same migration twice. If
// the process dies, the lock goes with its connection.
func NewProvider(sqlDB *sql.DB) (*goose.Provider, error) {
	fsys, err := fs.Sub(migrationsFS(), "migrations")
	if err != nil {
		return nil, err
	}
	return newProvider(sqlDB, fsys)
}

// newProvider returns a goose provider for the migrations in fsys, set up like
// NewProvider's. opts are applied last; tests use them for a version table of
// their own.
func newProvider(sqlDB *sql.DB, fsys fs.FS, opts ...goose.ProviderOption) (*goose.Provider, error) {
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return nil, err
	}
	return goose.NewProvider(goose.DialectPostgres, sqlDB, fsys, append([]goose.ProviderOption{
		goose.WithSessionLocker(locker),
		// Apply a migration whose version sorts below the newest applied one instead
		// of refusing to start: make new-module dates its migration now, which can
		// sort below a migration dated later, and so do two branches merged in the
		// other order. Each module migrates its own schema, so such migrations do not
		// depend on each other's order.
		goose.WithAllowOutofOrder(true),
		goose.WithVerbose(true),
		goose.WithSlog(slog.Default()),
	}, opts...)...)
}

// RunMigrations menjalankan seluruh migrasi yang tergabung di migrationsFS.
// Dipanggil dari cmd/api saat startup, lewat koneksi sendiri tanpa statement_timeout.
func RunMigrations() {
	rawDB, err := common.OpenMigrationDB()
	if err != nil {
		panic(err)
	}
	defer func() { _ = rawDB.Close() }()
	provider, err := NewProvider(rawDB)
	if err != nil {
		panic(err)
	}
	if _, err := provider.Up(context.Background()); err != nil {
		panic(err)
	}
	log.Info("Migrations applied")
}
