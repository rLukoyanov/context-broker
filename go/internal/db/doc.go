// Package db opens the pgx connection pool, runs callbacks in transactions and
// applies the embedded SQL migrations recorded in schema_migrations. Migration
// names accept zero-padding aliases (001_init.sql == 0001_init.sql) so the Go
// and TypeScript servers can share one database.
package db
