package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/flanksource/clicky/jsonrpc"
)

// Notify tells the host something between answers.
type Notify func(method string, params any) error

// Serve answers a host on this process's stdin and stdout until stdin closes.
// What the process prints to os.Stdout from then on goes to stderr. A writer
// made from os.Stdout earlier, such as a logger, still writes among the answers,
// which the host refuses: make it on stderr.
func Serve(ctx context.Context, handler func(Notify) jsonrpc.Handler) error {
	protocol := os.Stdout
	os.Stdout = os.Stderr
	var server *jsonrpc.Server
	server = jsonrpc.NewServer(protocol, handler(func(method string, params any) error { return server.Notify(method, params) }))
	return server.Serve(ctx, os.Stdin)
}

// With is answer over params decoded as a P. A number in a field of any type is
// a json.Number, since a float64 would round one past 2^53.
func With[P any](params json.RawMessage, answer func(P) (any, error)) (any, error) {
	var request P
	decoder := json.NewDecoder(bytes.NewReader(params))
	decoder.UseNumber()
	if err := decoder.Decode(&request); err != nil {
		return nil, jsonrpc.InvalidParams(fmt.Errorf("params are not a %T: %w", request, err))
	}
	return answer(request)
}
