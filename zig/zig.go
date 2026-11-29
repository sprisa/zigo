// Package zig holds zigo's Zig module, for the zigo command to build
// libraries with.
package zig

import _ "embed"

// Source is zigo.zig, the module every zigo library is built with.
//
//go:embed zigo.zig
var Source string
