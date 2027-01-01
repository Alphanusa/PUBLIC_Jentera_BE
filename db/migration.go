package db

import (
	"context"
	"database/sql"
	"embed"
	"io/fs"
	"log/slog"

	"github.com/alphanusa/public_jentera_be/internal/common"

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

//go:embed migrations/server/*.sql
var serverMigrationsFS embed.FS

//go:embed migrations/terminal/*.sql
var terminalMigrationsFS embed.FS

//go:embed migrations/approval/*.sql
var approvalMigrationsFS embed.FS

//go:embed migrations/emergency/*.sql
var emergencyMigrationsFS embed.FS

//go:embed migrations/connection/*.sql
var connectionMigrationsFS embed.FS

//go:embed migrations/oauth/*.sql
var oauthMigrationsFS embed.FS

//go:embed migrations/action/*.sql
var actionMigrationsFS embed.FS

//go:embed migrations/ai/*.sql
var aiMigrationsFS embed.FS

//go:embed migrations/task/*.sql
var taskMigrationsFS embed.FS

//go:embed migrations/push/*.sql
var pushMigrationsFS embed.FS

//go:embed migrations/recording/*.sql
var recordingMigrationsFS embed.FS

//go:embed migrations/audit/*.sql
var auditMigrationsFS embed.FS

//go:embed migrations/mcphub/*.sql
var mcphubMigrationsFS embed.FS

//go:embed migrations/wake/*.sql
var wakeMigrationsFS embed.FS

//go:embed migrations/git/*.sql
var gitMigrationsFS embed.FS

//go:embed migrations/skill/*.sql
var skillMigrationsFS embed.FS

// migrationSources lists the migration folder of every module.
var migrationSources = []fs.ReadDirFS{
	subFS(authMigrationsFS, "migrations/auth"),
	subFS(serverMigrationsFS, "migrations/server"),
	subFS(terminalMigrationsFS, "migrations/terminal"),
	subFS(approvalMigrationsFS, "migrations/approval"),
	subFS(emergencyMigrationsFS, "migrations/emergency"),
	subFS(connectionMigrationsFS, "migrations/connection"),
	subFS(oauthMigrationsFS, "migrations/oauth"),
	subFS(actionMigrationsFS, "migrations/action"),
	subFS(aiMigrationsFS, "migrations/ai"),
	subFS(taskMigrationsFS, "migrations/task"),
	subFS(pushMigrationsFS, "migrations/push"),
	subFS(recordingMigrationsFS, "migrations/recording"),
	subFS(auditMigrationsFS, "migrations/audit"),
	subFS(mcphubMigrationsFS, "migrations/mcphub"),
	subFS(wakeMigrationsFS, "migrations/wake"),
	subFS(gitMigrationsFS, "migrations/git"),
	subFS(skillMigrationsFS, "migrations/skill"),
}

// migrationsFS merges the migrations of every module into one virtual
// "migrations" directory that goose understands. They run in file name order (the
// goose timestamp) across module folders, not in the order of migrationSources.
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
		// of refusing to start, as happens when two branches are merged in the other
		// order. Each module migrates its own schema, so such migrations do not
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
