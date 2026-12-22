//go:build helperbundle

package helperbundle

import _ "embed"

// Embedded is the bundle staged by `node scripts/mobile-source.mjs helpers`; it is empty in a local build made
// without the helpers. A string stays in the binary's read-only pages, so it costs no memory until it is read.
//
//go:embed helpers.bundle
var Embedded string
