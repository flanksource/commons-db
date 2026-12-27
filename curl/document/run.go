package document

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/flanksource/commons-db/curl"
)

type Result struct {
	Position
	curl.Statistics
	Protocol    string      `json:"protocol"`
	Headers     http.Header `json:"headers,omitempty"`
	Body        []byte      `json:"body"`
	Diagnostics string      `json:"diagnostics,omitempty"`
	Error       string      `json:"error,omitempty"`
}
type Batch struct {
	Entries         []Query
	ContinueOnError bool
	Start           func(Position) error
	Emit            func(Result) error
}

func Run(ctx context.Context, c *curl.Client, b Batch) error {
	var failures []error
	for _, entry := range b.Entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if b.Start != nil {
			if err := b.Start(entry.Position); err != nil {
				return err
			}
		}
		protocol, _, _ := strings.Cut(entry.Request.URL, ":")
		r := Result{Position: entry.Position, Protocol: protocol}
		res, err := c.Do(ctx, entry.Request)
		if res != nil {
			r.Statistics = res.Statistics
			r.Diagnostics = res.Diagnostics
			r.Headers = res.Headers
			data, readErr := io.ReadAll(res.Body)
			err = errors.Join(err, readErr, res.Body.Close())
			r.Body = data
		}
		if err != nil {
			r.Error = err.Error()
			failures = append(failures, fmt.Errorf("%s: %w", entry.Position, err))
		}
		if b.Emit != nil {
			if err := b.Emit(r); err != nil {
				return err
			}
		}
		if err != nil && !b.ContinueOnError {
			break
		}
	}
	return errors.Join(failures...)
}
