package context

import "errors"

// ErrWebAssembly is what a WebAssembly build answers where it would need a
// process, the template engine or anything else that it does not have. Other
// builds never return it.
var ErrWebAssembly = errors.New("not available in a WebAssembly build")
