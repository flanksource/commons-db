//go:build !wasm && !onepassword_bundled && !onepassword_sideload

package context

// onePassword is nil: `op` reads 1Password, with a service account or without.
var onePassword onePasswordClient
