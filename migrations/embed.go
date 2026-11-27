// Package migrations embeds the SQL migration files (goose format).
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
