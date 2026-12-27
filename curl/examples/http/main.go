// Command http runs a local HTTP transfer.
package main

import (
	"context"
	"fmt"
	"github.com/flanksource/commons-db/curl"
	"log"
	"net/http"
	"net/http/httptest"
)

func main() {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"ok"}`)
	}))
	defer s.Close()
	c, err := curl.NewClient(curl.Options{Timeout: "5s"})
	if err != nil {
		log.Fatal(err)
	}
	res, err := c.HTTP(context.Background(), curl.HTTPRequest{URL: s.URL, Method: curl.GET})
	if err != nil {
		log.Fatal(err)
	}
	defer res.Body.Close()
	data, err := res.AsJSON()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(res.StatusCode, data["status"])
}
