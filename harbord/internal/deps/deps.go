//go:build deps

// Package deps pins modules that packages built in parallel depend on, so go mod tidy keeps them.
package deps

import (
	_ "github.com/duckdb/duckdb-go/v2"
	_ "github.com/ledongthuc/pdf"
	_ "github.com/paulmach/orb"
	_ "github.com/santhosh-tekuri/jsonschema/v6"
	_ "golang.org/x/net/html"
	_ "golang.org/x/sync/errgroup"
	_ "golang.org/x/time/rate"
	_ "lukechampine.com/blake3"
)
