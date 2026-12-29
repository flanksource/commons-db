package datasource

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/flanksource/clicky/jsonrpc"

	"github.com/flanksource/commons-db/plugin"
)

// maxPageBytes keeps an answer, with its envelope, inside one frame.
const maxPageBytes = jsonrpc.MaxFrameBytes - 64<<10

// Provider is a data source a program serves.
type Provider interface {
	// Info describes the source; Serve fills in Protocol.
	Info() Info
	// Read answers one page. Its request names a table Info declares, with
	// arguments and a connection that Info allows.
	Read(ctx context.Context, request ReadRequest) (ReadResponse, error)
}

// Serve answers a host on this process's stdin and stdout until stdin closes.
// See plugin.Serve for what becomes of os.Stdout.
func Serve(ctx context.Context, provider Provider) error {
	if err := provider.Info().Validate(); err != nil {
		return err
	}
	return plugin.Serve(ctx, func(plugin.Notify) jsonrpc.Handler { return NewHandler(provider) })
}

// NewHandler answers the protocol's methods with provider.
func NewHandler(provider Provider) jsonrpc.Handler {
	return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		result, err := handle(ctx, provider, method, params)
		return result, plugin.ToRPC(err)
	}
}

func handle(ctx context.Context, provider Provider, method string, params json.RawMessage) (any, error) {
	info := provider.Info()
	info.Protocol = Protocol
	switch method {
	case plugin.MethodInitialize:
		return info, nil
	case MethodRead:
		return plugin.With(params, func(request ReadRequest) (any, error) {
			if err := info.allows(request); err != nil {
				return nil, err
			}
			if err := info.convertArguments(request); err != nil {
				return nil, jsonrpc.InvalidParams(err)
			}
			page, err := provider.Read(ctx, request)
			if err != nil {
				return nil, err
			}
			return sized(request, page)
		})
	}
	return nil, jsonrpc.MethodNotFound(method)
}

// convertArguments makes request's arguments, decoded from JSON, their declared types.
func (i Info) convertArguments(request ReadRequest) error {
	table, err := i.Table(request.Table)
	if err != nil {
		return err
	}
	for _, argument := range table.Arguments {
		value, given := request.Arguments[argument.Name]
		if !given {
			continue
		}
		if request.Arguments[argument.Name], err = argument.Convert(value); err != nil {
			return fmt.Errorf("table %s: %w", table.Name, err)
		}
	}
	return nil
}

// allows checks request against what i declares. Host and plugin both ask it.
func (i Info) allows(request ReadRequest) error {
	table, err := i.Table(request.Table)
	if err != nil {
		return err
	}
	if err := table.CheckArguments(request.Arguments); err != nil {
		return jsonrpc.InvalidParams(err)
	}
	if request.Limit <= 0 {
		return jsonrpc.InvalidParams(fmt.Errorf("limit must be positive, got %d", request.Limit))
	}
	return i.allowsConnection(request.Connection)
}

func (i Info) allowsConnection(connection *Connection) error {
	switch {
	case connection == nil && len(i.ConnectionTypes) > 0:
		return jsonrpc.InvalidParams(fmt.Errorf("%s is read through a connection of type %v, and none was given", i.Type, i.ConnectionTypes))
	case connection != nil && !slices.Contains(i.ConnectionTypes, connection.Type):
		return jsonrpc.InvalidParams(fmt.Errorf("%s cannot use the %q connection %s (it uses: %v)", i.Type, connection.Type, connection.Name, i.ConnectionTypes))
	}
	return nil
}

// sized is page encoded, refused when a frame cannot carry it: the host would
// otherwise drop the plugin without saying why.
func sized(request ReadRequest, page ReadResponse) (any, error) {
	if page.Rows == nil {
		page.Rows = Rows{}
	}
	encoded, err := json.Marshal(page)
	if err != nil {
		return nil, fmt.Errorf("encode %s rows: %w", request.Table, err)
	}
	if len(encoded) > maxPageBytes {
		return nil, fmt.Errorf("a page of %d %s rows takes %d bytes, more than the %d a frame holds: page it with Snapshots", len(page.Rows), request.Table, len(encoded), maxPageBytes)
	}
	return json.RawMessage(encoded), nil
}
