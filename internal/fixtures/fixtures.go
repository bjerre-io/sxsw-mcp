// Package fixtures: a made-up D1 database for tests.
package fixtures

import _ "embed"

//go:embed d1.sql
var D1 string
