//go:build js && wasm

// Command worker links what a Worker uses of commons-db, so that "make wasm" can
// measure it. It resolves no connection:// reference, which costs about 25 MB more:
// the database lookup behind it makes the linker keep every method.
package main

import (
	"fmt"

	"k8s.io/client-go/rest"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/connection/inject"
	"github.com/flanksource/commons-db/connection/store"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
)

func main() {
	client, err := connection.CreateHTTPClient(context.New(), connection.HTTPConnection{})
	fmt.Println(client != nil, err)
	fmt.Println(connection.KubernetesAPI(context.New(), &rest.Config{Host: "https://cluster.example.com"}))
	fmt.Println(inject.Headers(&models.Connection{}))
	fmt.Println(store.New())
}
