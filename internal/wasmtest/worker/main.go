//go:build js && wasm

// Command worker links what a Worker uses of commons-db, so that "make wasm" can
// measure it.
package main

import (
	"fmt"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/connection/inject"
	"github.com/flanksource/commons-db/connection/store"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
)

func main() {
	client, err := connection.CreateHTTPClient(context.New(), connection.HTTPConnection{})
	fmt.Println(client != nil, err)
	fmt.Println(inject.Headers(&models.Connection{}))
	fmt.Println(store.New())
}
