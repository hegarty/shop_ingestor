// Package migrations embeds shop_ingestor's schema migration files so the
// migrate binary (and, in future, any other binary that needs them) can
// read them without relying on a filesystem path being correct at runtime.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS

// Table records which of these migrations are applied. It is this
// service's own table: shop_analytics shares the database and also numbers
// its migrations from 0001, so a shared schema_migrations would make the
// second service skip the first's versions (shop_platform db.MigrateTable).
const Table = "shop_ingestor_schema_migrations"
