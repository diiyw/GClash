//go:build onix_compiled_html

package app

// Onix supplies a mutable DOM in this build. Keep the source parser out of the binary.
const compiledHTML = true
