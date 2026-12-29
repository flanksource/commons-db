// Package plugin finds and talks to executables that add something to a host:
// connection types, data sources, fixture steps. Each sort is a Family, whose
// executables are named <prefix><type> and speak their own protocol as
// newline-delimited JSON-RPC 2.0 on stdin and stdout, logging to stderr and
// exiting when stdin closes.
//
// It is a module of its own, depending only on clicky, so that a program can
// serve a protocol without the rest of commons-db.
package plugin
