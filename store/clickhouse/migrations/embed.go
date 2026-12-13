// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package migrations

import "embed"

// FS contains the versioned ClickHouse migrations embedded in service binaries.
//
//go:embed *.sql
var FS embed.FS
