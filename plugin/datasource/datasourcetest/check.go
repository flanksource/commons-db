// Package datasourcetest checks that an executable keeps
// flanksource.datasources/v1.
package datasourcetest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/flanksource/commons-db/plugin"
	"github.com/flanksource/commons-db/plugin/datasource"
)

type Options struct {
	Binary plugin.Binary
	// Reads are the reads to make. Each is made twice, whole and in pages of
	// Limit, and must answer the same rows.
	Reads []datasource.ReadRequest
}

// wholeLimit is a page as large as a plugin will fill.
const wholeLimit = 100_000

// Check runs the plugin and returns everything it does wrong, joined.
func Check(ctx context.Context, options Options) (err error) {
	registry := datasource.Open(datasource.Options{Binaries: []plugin.Binary{options.Binary}, Host: "datasourcetest"})
	defer func() { err = errors.Join(err, registry.Close()) }()
	typ := options.Binary.Type
	info, err := registry.Info(ctx, typ)
	if err != nil {
		return err
	}
	var problems []error
	if info.Label == "" {
		problems = append(problems, errors.New("initialize: the source has no label"))
	}
	for _, request := range options.Reads {
		if err := checkRead(ctx, registry, info, request); err != nil {
			problems = append(problems, fmt.Errorf("read %s: %w", request.Table, err))
		}
	}
	return errors.Join(problems...)
}

func checkRead(ctx context.Context, registry *datasource.Registry, info datasource.Info, request datasource.ReadRequest) error {
	paged, err := all(ctx, registry, info.Type, request)
	if err != nil {
		return err
	}
	request.Limit = wholeLimit
	whole, err := all(ctx, registry, info.Type, request)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(paged, whole) {
		return fmt.Errorf("%d rows in pages differ from the %d read whole: its order or its cursor is not stable", len(paged), len(whole))
	}
	table, err := info.Table(request.Table)
	if err != nil {
		return err
	}
	for i, row := range whole {
		for name := range row {
			if !slices.ContainsFunc(table.Columns, func(c datasource.Column) bool { return c.Name == name }) {
				return fmt.Errorf("row %d has the column %q, which the table does not declare", i, name)
			}
		}
	}
	return nil
}

func all(ctx context.Context, registry *datasource.Registry, typ string, request datasource.ReadRequest) (datasource.Rows, error) {
	rows := datasource.Rows{}
	for page, err := range registry.Pages(ctx, typ, request) {
		if err != nil {
			return nil, err
		}
		rows = append(rows, page.Rows...)
	}
	return rows, nil
}
