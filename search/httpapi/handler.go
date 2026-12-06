// Package httpapi serves search.Search over HTTP for a host to mount: GET ?q=&kind=&limit=.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/flanksource/commons-db/search"
)

// MaxLimit caps the per-kind limit a request may ask for.
const MaxLimit = 100

// ErrInvalidKind is the error for a kind filter naming an unknown kind, or including and excluding one at once.
var ErrInvalidKind = errors.New("invalid kind")

// Options configures New. Sources builds the sources of the request's caller (its error fails the request, so a
// host reports a source it cannot open with search.Failed instead); Authorize admits each kind, a refused kind
// being skipped with the reason rather than failing the request.
type Options struct {
	Sources   func(ctx context.Context) ([]search.Source, error)
	Authorize func(ctx context.Context, kind search.Kind) error
}

type API struct{ options Options }

func New(options Options) (*API, error) {
	if options.Sources == nil || options.Authorize == nil {
		return nil, fmt.Errorf("new search HTTP handler: sources and authorization callbacks are required")
	}
	return &API{options: options}, nil
}

// Handler answers a search.Result. kind is repeatable or comma-separated; `!kind` excludes; none searches every
// kind. limit is per kind (default 20, at most MaxLimit).
func (a *API) Handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeError(w, http.StatusMethodNotAllowed, fmt.Errorf("search accepts GET, not %s", r.Method))
			return
		}
		query := r.URL.Query()
		kinds, err := ParseKinds(query["kind"])
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		limit, err := parseLimit(query.Get("limit"))
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		sources, err := a.options.Sources(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, fmt.Errorf("open search sources: %w", err))
			return
		}
		result := search.Search(r.Context(), sources, search.Options{Text: query.Get("q"), Kinds: kinds, Limit: limit, Authorize: a.options.Authorize})
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(result)
	}
}

// ParseKinds reads a kind filter: values repeated or comma-separated, `!` excluding. Only inclusions keep those
// kinds; only exclusions keep every other kind; none is nil (every kind).
func ParseKinds(values []string) ([]search.Kind, error) {
	include, exclude := map[search.Kind]bool{}, map[search.Kind]bool{}
	for _, value := range values {
		for _, item := range strings.Split(value, ",") {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			target := include
			if strings.HasPrefix(item, "!") {
				target, item = exclude, strings.TrimPrefix(item, "!")
			}
			kind := search.Kind(item)
			if !slices.Contains(search.Kinds, kind) {
				return nil, fmt.Errorf("%w %q: want %s", ErrInvalidKind, item, kindList())
			}
			target[kind] = true
		}
	}
	if len(include) == 0 && len(exclude) == 0 {
		return nil, nil
	}
	kinds := []search.Kind{}
	for _, kind := range search.Kinds {
		if include[kind] && exclude[kind] {
			return nil, fmt.Errorf("%w: %s is both included and excluded", ErrInvalidKind, kind)
		}
		if (len(include) == 0 || include[kind]) && !exclude[kind] {
			kinds = append(kinds, kind)
		}
	}
	return kinds, nil
}

func kindList() string {
	names := make([]string, len(search.Kinds))
	for i, kind := range search.Kinds {
		names[i] = string(kind)
	}
	return strings.Join(names, ", ")
}

func parseLimit(raw string) (int, error) {
	if raw == "" {
		return 0, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit <= 0 || limit > MaxLimit {
		return 0, fmt.Errorf("invalid limit %q: want 1-%d", raw, MaxLimit)
	}
	return limit, nil
}

func writeError(w http.ResponseWriter, status int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}
