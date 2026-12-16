// Package schemas embeds the published JSON Schemas so the binary validates against the
// same files the repository publishes.
package schemas

import _ "embed"

//go:embed config.json
var Config []byte

//go:embed result.json
var Result []byte

// EngineResult is the result file a command run by provider exec may write.
//
//go:embed engine-result.json
var EngineResult []byte

// EvidenceIndex is the index.json glassops evidence pack writes.
//
//go:embed evidence-index.json
var EvidenceIndex []byte

// EvidenceRollup is what glassops evidence rollup --json prints.
//
//go:embed evidence-rollup.json
var EvidenceRollup []byte

// OpResults is the results statement glassops op signs for a read operation.
//
//go:embed op-results.json
var OpResults []byte
