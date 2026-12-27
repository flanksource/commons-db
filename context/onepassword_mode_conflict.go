//go:build !wasm && onepassword_bundled && onepassword_sideload

package context

// A build reads 1Password with one core, so this does not compile.
var _ = choose_one_of_the_tags_onepassword_bundled_and_onepassword_sideload
