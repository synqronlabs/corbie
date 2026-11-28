package migrations

import "embed"

// FS contains the versioned ClickHouse migrations embedded in service binaries.
//
//go:embed *.sql
var FS embed.FS
