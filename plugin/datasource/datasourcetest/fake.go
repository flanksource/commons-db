package datasourcetest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flanksource/commons-db/plugin"
	"github.com/flanksource/commons-db/plugin/datasource"
)

// Install writes datasource-<typ> into dir: the test binary running it, started
// as `<binary> -test.run=<test> datasource <mode>`. The test calls ServeFake for
// those arguments before anything else.
func Install(dir, typ, test, mode string) error {
	script := fmt.Sprintf("#!/bin/sh\nexec '%s' -test.run='^%s$' datasource %s\n", os.Args[0], test, mode)
	return os.WriteFile(filepath.Join(dir, "datasource-"+typ), []byte(script), 0o700)
}

// ServeFake serves Fake and exits, when this process was started by Install.
func ServeFake() {
	at := len(os.Args) - 2
	if at < 1 || os.Args[at] != "datasource" {
		return
	}
	if err := datasource.Serve(context.Background(), &Fake{Mode: os.Args[at+1]}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

// Fake is the data source "fake". Its table items holds five rows, narrowed by
// the arguments only and min; big holds more than one frame; and needy requires
// the argument key.
type Fake struct {
	// Mode is one thing for it to do otherwise: misnamed, crash, slow, noisy,
	// refusing, oversized, warning, partial (a warning, and truncated), or
	// connected, which reads through a connection of type fake.
	Mode      string
	snapshots datasource.Snapshots
}

func (f *Fake) Info() datasource.Info {
	info := datasource.Info{Type: "fake", Label: "Fake", Version: "1.0.0", Tables: []datasource.Table{
		{Name: "items", Columns: []datasource.Column{
			{Name: "id", Type: datasource.TypeInteger}, {Name: "name", Type: datasource.TypeText}, {Name: "nested", Type: datasource.TypeJSON},
		}, Arguments: []datasource.Argument{{Name: "only", Type: datasource.TypeText}, {Name: "min", Type: datasource.TypeInteger}}},
		{Name: "big", Columns: []datasource.Column{{Name: "id", Type: datasource.TypeInteger}, {Name: "text", Type: datasource.TypeText}}},
		{Name: "needy", Columns: []datasource.Column{{Name: "key_was", Type: datasource.TypeText}},
			Arguments: []datasource.Argument{{Name: "key", Type: datasource.TypeText, Required: true}}},
	}}
	switch f.Mode {
	case "misnamed":
		info.Type = "other"
	case "connected":
		info.ConnectionTypes = []string{"fake"}
	}
	return info
}

func (f *Fake) Read(ctx context.Context, request datasource.ReadRequest) (datasource.ReadResponse, error) {
	switch f.Mode {
	case "crash":
		os.Exit(7)
	case "slow":
		select {
		case <-ctx.Done():
			return datasource.ReadResponse{}, ctx.Err()
		case <-time.After(time.Minute):
		}
	case "noisy":
		fmt.Println("this is not the protocol")
	case "refusing":
		return datasource.ReadResponse{}, &plugin.Error{Reason: plugin.ReasonAuthRequired, Message: "the login has expired", Command: "fake login"}
	case "oversized":
		return datasource.ReadResponse{Rows: big()}, nil
	}
	return f.snapshots.Read(request, func() (datasource.ReadResponse, error) {
		answer := datasource.ReadResponse{Rows: rows(request)}
		if f.Mode == "partial" || f.Mode == "warning" {
			answer.Truncated = f.Mode == "partial"
			answer.Warnings = []datasource.Warning{{Source: "fake", Message: "two items have no name", Count: 2}}
		}
		return answer, nil
	})
}

func rows(request datasource.ReadRequest) datasource.Rows {
	switch request.Table {
	case "big":
		return big()
	case "needy":
		return datasource.Rows{{"key_was": request.Arguments["key"]}}
	}
	items := datasource.Rows{}
	least, _ := request.Arguments["min"].(int64)
	for id := range 5 {
		name := fmt.Sprintf("item-%d", id)
		if only, ok := request.Arguments["only"]; ok && only != name || int64(id) < least {
			continue
		}
		items = append(items, map[string]any{"id": int64(1)<<53 + 1 + int64(id), "name": name, "nested": map[string]any{"index": int64(id)}})
	}
	return items
}

func big() datasource.Rows {
	text := strings.Repeat("x", 1<<20)
	all := datasource.Rows{}
	for id := range 12 {
		all = append(all, map[string]any{"id": int64(id), "text": text})
	}
	return all
}
