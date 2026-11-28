// Package migrate applies db/migrations to a database as typle-r's npm run db:migrate does (scripts/check-migrations.cjs,
// then prisma migrate deploy), recording them in Prisma's own table _prisma_migrations: a database migrated by typle-r
// and one migrated here are the same, and either tool can take over from the other.
package migrate

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Migration is one directory of db/migrations: its name and its migration.sql.
type Migration struct {
	Name string
	SQL  string
}

// Local reads the migrations of dir (db/migrations), in the order of their names, which start with a zero-padded number.
func Local(dir fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(dir, ".")
	if err != nil {
		return nil, err
	}
	var migrations []Migration
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		data, err := fs.ReadFile(dir, path.Join(entry.Name(), "migration.sql"))
		if err != nil {
			return nil, err
		}
		migrations = append(migrations, Migration{Name: entry.Name(), SQL: string(data)})
	}
	slices.SortFunc(migrations, func(a, b Migration) int { return strings.Compare(a.Name, b.Name) })
	return migrations, nil
}

// Prisma's table, as prisma migrate deploy makes it.
const createTable = `CREATE TABLE IF NOT EXISTS "_prisma_migrations" (
  "id" VARCHAR(36) PRIMARY KEY NOT NULL,
  "checksum" VARCHAR(64) NOT NULL,
  "finished_at" TIMESTAMPTZ,
  "migration_name" VARCHAR(255) NOT NULL,
  "logs" TEXT,
  "rolled_back_at" TIMESTAMPTZ,
  "started_at" TIMESTAMPTZ NOT NULL DEFAULT now(),
  "applied_steps_count" INTEGER NOT NULL DEFAULT 0
)`

// Checksum is Prisma's checksum of a migration: the SHA-256 of its migration.sql, in lowercase hex.
func Checksum(sql string) string {
	sum := sha256.Sum256([]byte(sql))
	return hex.EncodeToString(sum[:])
}

func uuid() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// Deploy applies the migrations the database has not applied, in order, and returns their names. It refuses, applying
// nothing, when the database has applied a migration newer than every local one (this code is older than the
// database, check-migrations.cjs) or has one that failed (as prisma migrate deploy, P3009).
func Deploy(ctx context.Context, conn *pgx.Conn, migrations []Migration) ([]string, error) {
	if _, err := conn.Exec(ctx, createTable); err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, `SELECT migration_name, finished_at IS NOT NULL FROM "_prisma_migrations" WHERE rolled_back_at IS NULL`)
	if err != nil {
		return nil, err
	}
	applied := map[string]bool{}
	var failed []string
	for rows.Next() {
		var name string
		var finished bool
		if err := rows.Scan(&name, &finished); err != nil {
			rows.Close()
			return nil, err
		}
		if finished {
			applied[name] = true
		} else {
			failed = append(failed, name)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(failed) > 0 {
		return nil, fmt.Errorf("the database has migrations that failed: %s; fix them before migrating again", strings.Join(failed, ", "))
	}
	if len(migrations) > 0 {
		latest := migrations[len(migrations)-1].Name
		var newer []string
		for name := range applied {
			if name > latest {
				newer = append(newer, name)
			}
		}
		if len(newer) > 0 {
			slices.Sort(newer)
			return nil, fmt.Errorf("the database has migrations this checkout does not have: %s.\nThis code is older than the database. Deploy the latest main instead; no migration was applied", strings.Join(newer, ", "))
		}
	}
	var done []string
	for _, m := range migrations {
		if applied[m.Name] {
			continue
		}
		id := uuid()
		if _, err := conn.Exec(ctx, `INSERT INTO "_prisma_migrations" (id, checksum, migration_name, started_at, applied_steps_count) VALUES ($1, $2, $3, $4, 0)`,
			id, Checksum(m.SQL), m.Name, time.Now()); err != nil {
			return done, err
		}
		// A migration opens its own transaction where it needs one; the file is sent as one simple query, as psql and
		// Prisma send it.
		if _, err := conn.PgConn().Exec(ctx, m.SQL).ReadAll(); err != nil {
			conn.Exec(ctx, `UPDATE "_prisma_migrations" SET logs = $2 WHERE id = $1`, id, err.Error())
			return done, fmt.Errorf("%s: %w", m.Name, err)
		}
		if _, err := conn.Exec(ctx, `UPDATE "_prisma_migrations" SET finished_at = now(), applied_steps_count = 1 WHERE id = $1`, id); err != nil {
			return done, err
		}
		done = append(done, m.Name)
	}
	return done, nil
}
