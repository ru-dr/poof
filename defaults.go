// Package poof holds the default configuration, built into the binary. see poof.yaml.
package poof

import _ "embed"

// DefaultConfig is poof.yaml as shipped: used when no POOF_CONFIG file is given.
//
//go:embed poof.yaml
var DefaultConfig []byte
