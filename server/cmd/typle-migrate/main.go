// Command typle-migrate is typle-r's npm run db:migrate in Go: it applies db/migrations to DIRECT_URL (or DATABASE_URL,
// or POSTGRES_URL), recording them in Prisma's _prisma_migrations, and refuses when the database is newer than this code.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/sparklingstadt/typle-go/server/internal/migrate"
	"github.com/sparklingstadt/typle-go/server/internal/store"
)

func main() {
	dir := flag.String("dir", "db/migrations", "the migrations")
	flag.Parse()
	connection := os.Getenv("DIRECT_URL")
	for _, name := range []string{"DATABASE_URL", "POSTGRES_URL"} {
		if connection == "" {
			connection = os.Getenv(name)
		}
	}
	if connection == "" {
		log.Fatal("Set DIRECT_URL or DATABASE_URL to the database to migrate.")
	}
	connection, err := store.ConnString(connection)
	if err != nil {
		log.Fatal(err)
	}
	migrations, err := migrate.Local(os.DirFS(*dir))
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, connection)
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close(ctx)
	done, err := migrate.Deploy(ctx, conn, migrations)
	for _, name := range done {
		fmt.Printf("applied %s\n", name)
	}
	if err != nil {
		log.Fatal(err)
	}
	if len(done) == 0 {
		fmt.Println("No pending migrations to apply.")
	}
}
