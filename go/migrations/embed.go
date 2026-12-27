// Package migrations embeds the PostgreSQL schema migrations so the server
// binary is self-contained and can migrate on startup or via cmd/cb-migrate.
package migrations

import "embed"

// FS contains all *.sql migration files in name order.
//
//go:embed *.sql
var FS embed.FS
