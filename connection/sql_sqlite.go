//go:build !wasm

package connection

// Share the canonical modernc driver with internal/gormsqlite so GORM and
// direct SQL connections use the same engine and function registrations.
import _ "modernc.org/sqlite"
