package exec

import (
	"bytes"
	gocontext "context"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"maps"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/providers/internal/providerkit"
	"github.com/flanksource/commons-db/types"
)

type stderrKey struct{}

type diagnosticTail []byte

func (d *diagnosticTail) Write(chunk []byte) (int, error) {
	if len(chunk) >= maxReportedStderr {
		*d = append((*d)[:0], chunk[len(chunk)-maxReportedStderr:]...)
		return len(chunk), nil
	}
	if excess := len(*d) + len(chunk) - maxReportedStderr; excess > 0 {
		*d = (*d)[:copy(*d, (*d)[excess:])]
	}
	*d = append(*d, chunk...)
	return len(chunk), nil
}

// WithStderr forwards redacted command diagnostics to the host.
func WithStderr(ctx context.Context, writer io.Writer) context.Context {
	return ctx.WithValue(stderrKey{}, writer)
}

func stderrFrom(ctx context.Context) io.Writer {
	writer, _ := ctx.Value(stderrKey{}).(io.Writer)
	return writer
}

type environmentKey struct{}

// Environment is what a host sets for a command beside the profile's own
// variables, which win.
type Environment struct {
	Vars map[string]string
	// Sensitive are the credentials in Vars. A variable holding one is redacted
	// like the profile's own; the command may print any other.
	Sensitive []string
}

// WithEnvironment sets environment for the commands ctx runs.
func WithEnvironment(ctx context.Context, environment Environment) context.Context {
	return ctx.WithValue(environmentKey{}, environment)
}

// given adds the host's variables to the options.
func (o *ExecOptions) given(ctx context.Context) {
	environment, _ := ctx.Value(environmentKey{}).(Environment)
	var secret []types.EnvVar
	for _, name := range slices.Sorted(maps.Keys(environment.Vars)) {
		value := environment.Vars[name]
		if slices.ContainsFunc(environment.Sensitive, func(s string) bool { return s != "" && strings.Contains(value, s) }) {
			secret = append(secret, types.EnvVar{Name: name, ValueStatic: value})
			continue
		}
		o.public = append(o.public, name+"="+value)
	}
	o.Env = append(secret, o.Env...)
	o.sensitive = environment.Sensitive
}

func (execProvider) PagesForRequest(ctx context.Context, req query.ProviderRequest, page query.PageRequest) (iter.Seq2[query.Page, error], bool) {
	opts, err := providerkit.DecodeOptions[ExecOptions](req.Options)
	if err != nil {
		return query.ErrorPage(err), true
	}
	if opts.format() != formatNDJSON {
		return nil, false
	}
	if err := enabled(); err != nil {
		return query.ErrorPage(err), true
	}
	if opts, err = requestOptions(ctx, req); err != nil {
		return query.ErrorPage(err), true
	}
	return commandPages(ctx, opts, page), true
}

func commandPages(ctx context.Context, opts ExecOptions, page query.PageRequest) iter.Seq2[query.Page, error] {
	return func(yield func(query.Page, error) bool) {
		child, cancel := gocontext.WithCancel(ctx)
		reader, writer := io.Pipe()
		done := make(chan struct{})
		var commandErr error
		go func() {
			defer close(done)
			_, commandErr = runCommand(ctx.Wrap(child), opts, writer)
			_ = writer.Close()
		}()
		defer func() {
			cancel()
			_ = reader.Close()
			<-done
		}()
		pages := query.NDJSONPages(child, reader, page.Limit, commandRowDecoder(opts, page.Offset))
		if !deliverCommandPages(pages, page, yield) {
			return
		}
		<-done
		if commandErr != nil {
			yield(query.Page{}, commandErr)
		}
	}
}

func deliverCommandPages(pages iter.Seq2[query.Page, error], request query.PageRequest, yield func(query.Page, error) bool) bool {
	var boundary *query.Page
	seen := 0
	for page, err := range pages {
		if boundary != nil {
			boundary.HasMore = len(page.Rows) > 0
			boundary.Truncated = boundary.HasMore || page.Truncated || err != nil
			if !yield(*boundary, nil) || boundary.HasMore {
				return false
			}
			boundary = nil
		}
		if err != nil {
			yield(query.Page{}, err)
			return false
		}
		room := request.Ceiling - seen
		capped := request.Ceiling > 0 && len(page.Rows) > room
		if capped {
			page.Rows, page.Truncated, page.HasMore = page.Rows[:room], true, true
		}
		seen += len(page.Rows)
		if page.HasMore {
			page.NextOffset = request.Offset + seen
		}
		if request.Ceiling > 0 && seen == request.Ceiling && page.HasMore && !capped {
			// A full batch has no proof of another row until decoding continues.
			boundary = &page
			continue
		}
		if !yield(page, nil) || capped {
			return false
		}
	}
	return true
}

func commandRowDecoder(opts ExecOptions, offset int) func(json.RawMessage) ([]query.Row, error) {
	return func(value json.RawMessage) ([]query.Row, error) {
		if opts.hasEnv() && bytes.Contains(value, []byte(shellRedactionMarker)) {
			return nil, errors.New("stdout contains a value redacted by the shell runner; the row data would be corrupted")
		}
		if opts.JSONPath != "" {
			selected, err := providerkit.ApplyJSONPath(value, opts.JSONPath)
			if err != nil {
				return nil, err
			}
			value = selected
		}
		rows, err := providerkit.RowsFromJSON(value)
		if err != nil {
			return nil, err
		}
		skip := min(offset, len(rows))
		offset -= skip
		return rows[skip:], nil
	}
}
