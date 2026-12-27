// Command schema writes a Clicky UI request schema to stdout.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"os"

	"github.com/flanksource/commons-db/curl"
)

func main() {
	flag.Parse()
	if flag.NArg() != 1 {
		log.Fatal("usage: schema <protocol>")
	}
	schema, err := curl.Schema(curl.Protocol(flag.Arg(0)))
	if err != nil {
		log.Fatal(err)
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(schema); err != nil {
		log.Fatal(err)
	}
}
