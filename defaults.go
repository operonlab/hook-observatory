// Package hookobservatory carries the shipped defaults inside the binary, so an install without the source next to it
// does not run with every handler on.
package hookobservatory

import _ "embed"

//go:embed config.example.yaml
var DefaultConfig []byte
