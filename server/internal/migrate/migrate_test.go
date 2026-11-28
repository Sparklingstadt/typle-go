package migrate

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
)

// TYPLE_TEST_MIGRATE_DATABASE_URL is an empty database these tests may fill and empty (not the shared test database).
func connect(t *testing.T) *pgx.Conn {
	t.Helper()
	connection := os.Getenv("TYPLE_TEST_MIGRATE_DATABASE_URL")
	if connection == "" {
		t.Skip("TYPLE_TEST_MIGRATE_DATABASE_URL is not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, connection)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(ctx) })
	// Start from an empty database.
	if _, err := conn.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestDeployTypleRMigrations(t *testing.T) {
	ctx := context.Background()
	conn := connect(t)
	migrations, err := Local(os.DirFS(filepath.Join("..", "..", "..", "db", "migrations")))
	if err != nil || len(migrations) == 0 {
		t.Fatalf("local migrations: %v %d", err, len(migrations))
	}
	done, err := Deploy(ctx, conn, migrations)
	if err != nil || len(done) != len(migrations) {
		t.Fatalf("first deploy: %v, applied %d of %d", err, len(done), len(migrations))
	}
	var tables int
	conn.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_name IN ('typle_workspaces', 'typle_records', 'typle_auth_sessions')`).Scan(&tables)
	if tables != 3 {
		t.Fatalf("tables after deploy: %d", tables)
	}
	var checksum string
	conn.QueryRow(ctx, `SELECT checksum FROM _prisma_migrations WHERE migration_name = $1`, migrations[0].Name).Scan(&checksum)
	if checksum != Checksum(migrations[0].SQL) || len(checksum) != 64 {
		t.Fatalf("checksum %q", checksum)
	}
	if done, err := Deploy(ctx, conn, migrations); err != nil || len(done) != 0 {
		t.Fatalf("second deploy: %v %v", err, done)
	}
	// A checkout without the newest migration is older than the database: nothing is applied.
	if _, err := Deploy(ctx, conn, migrations[:len(migrations)-1]); err == nil {
		t.Fatal("an older checkout was not refused")
	}
}

func TestFailedMigrationStops(t *testing.T) {
	ctx := context.Background()
	conn := connect(t)
	dir := fstest.MapFS{
		"0001_ok/migration.sql":     {Data: []byte("CREATE TABLE t (x int);")},
		"0002_broken/migration.sql": {Data: []byte("CREATE TABLE t (x int);")},
	}
	migrations, _ := Local(dir)
	done, err := Deploy(ctx, conn, migrations)
	if err == nil || len(done) != 1 {
		t.Fatalf("deploy with a broken migration: %v %v", err, done)
	}
	// As Prisma, a failed migration must be resolved before anything else is applied.
	if _, err := Deploy(ctx, conn, migrations); err == nil {
		t.Fatal("deploy after a failure was not refused")
	}
}
