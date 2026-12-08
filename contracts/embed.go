// Package contracts holds the JSON Schemas of the events this service exchanges
// on the event bus, and validates event detail objects against them.
package contracts

import "embed"

// FS holds the event schemas (events/*.json) and samples (events/samples/*.json).
//
//go:embed events/*.json events/samples/*.json
var FS embed.FS
