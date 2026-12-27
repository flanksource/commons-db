package tracequery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/flanksource/clicky/entity"
	"github.com/flanksource/clicky/rpc"
	opensearchinspect "github.com/flanksource/commons-db/inspect/opensearch"
)

// TraceIndexNotFound is the error code of a search whose index pattern matches
// nothing on the cluster, so a client can offer the span indexes that exist.
// The error's context names the pattern as "index".
const TraceIndexNotFound = "trace_index_not_found"

const handlerTimeout = 30 * time.Second

// Handler serves service's traces of source relative to where it is mounted
// (behind http.StripPrefix): GET / searches with the query parameters
// ParseRequest reads, and GET /{traceId} opens one trace; ?__export=<format>
// downloads either as a file, a PDF only once the program has called Use from
// clicky's formatters/pdf. An Accept of
// application/schema+json returns the Request schema instead, and clicky's
// ?__lookup=filters&__lookup_filter=<name> the values that filter offers.
func Handler(service Service, source string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.Trim(r.URL.Path, "/") == "" && r.URL.Query().Get("scope") == "loaded" {
			writeLoaded(w, r)
			return
		}
		if r.Method != http.MethodGet {
			http.Error(w, "traces are read with GET", http.StatusMethodNotAllowed)
			return
		}
		if r.Header.Get("Accept") == "application/schema+json" {
			writeJSON(w, rpc.SchemaForStruct(Request{}))
			return
		}
		values, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		lookup, isLookup, err := parseLookup(values)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		id, export := strings.Trim(r.URL.Path, "/"), values.Get(exportParam)
		values.Del(exportParam)
		scope := values.Get("scope")
		if scope != "" {
			if scope != "all" || export == "" || id != "" || isLookup || len(values["scope"]) != 1 {
				http.Error(w, "invalid trace export scope", 400)
				return
			}
			values.Del("scope")
		}
		what, formats := "a search", searchExportFormats
		if id != "" {
			what, formats = "an opened trace", exportFormats
		}
		if _, known := formats[export]; export != "" && !known {
			http.Error(w, fmt.Sprintf("%s is exported as %s, not %q", what, strings.Join(slices.Sorted(maps.Keys(formats)), ", "), export), http.StatusBadRequest)
			return
		}
		request, err := ParseRequest(values)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		request.Source = source
		if request.ContinuationToken != "" && (export != "" || id != "" || isLookup) {
			http.Error(w, "continuationToken is only for search", 400)
			return
		}
		if scope == "all" {
			if err := service.exportAll(r.Context(), w, request, export); err != nil {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			}
			return
		}
		ctx := r.Context()
		if id != "" || isLookup {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, handlerTimeout)
			defer cancel()
		}
		var result any
		var detail Detail
		var found SearchResult
		if id == "" && isLookup {
			result, err = service.Lookup(ctx, request, lookup)
		} else if id == "" {
			found, err = service.Search(ctx, request)
			result = found
		} else {
			detail, err = service.Trace(ctx, request, id)
			if err == nil && export == "ai" {
				detail.origin, err = service.origin(ctx, request)
			}
			result = detail
		}
		var missing opensearchinspect.NoIndexError
		if errors.As(err, &missing) {
			failure := entity.NewStatusError(http.StatusNotFound, TraceIndexNotFound, err.Error())
			failure.Context = map[string]any{"index": missing.Pattern}
			entity.WriteError(w, failure)
			return
		}
		if (id != "" || isLookup) && errors.Is(err, context.DeadlineExceeded) {
			http.Error(w, fmt.Sprintf("the trace read took longer than %s; narrow the time window or add a filter", handlerTimeout), http.StatusGatewayTimeout)
			return
		}
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errExpired) {
				status = http.StatusGone
			}
			if errors.Is(err, ErrTraceNotFound) {
				status = http.StatusNotFound
			}
			http.Error(w, err.Error(), status)
			return
		}
		if export != "" && id == "" && !isLookup {
			writeSearchExport(w, found, export)
			return
		}
		if export != "" {
			writeExport(w, detail, export)
			return
		}
		writeJSON(w, result)
	})
}

// parseLookup takes the lookup parameters out of values: clicky's own, and
// __group for the span filter the looked-up one belongs to.
func parseLookup(values url.Values) (lookup Lookup, isLookup bool, err error) {
	isLookup = values.Get("__lookup") == "filters"
	lookup = Lookup{Filter: values.Get("__lookup_filter"), Query: values.Get("__lookup_q")}
	if group := values.Get("__group"); group != "" {
		if lookup.Group, err = strconv.Atoi(group); err != nil {
			err = fmt.Errorf("__group: %w", err)
		}
	}
	for _, name := range []string{"__lookup", "__lookup_filter", "__lookup_q", "__group"} {
		values.Del(name)
	}
	return lookup, isLookup, err
}

// ParseRequest reads a Request from query parameters named by its JSON
// fields, each given once: integers as numbers, Modes as a JSON object and And as
// a JSON array.
func ParseRequest(values url.Values) (Request, error) {
	schema := rpc.SchemaForStruct(Request{})
	body := map[string]any{}
	for key, items := range values {
		property, ok := schema.Properties[key]
		if !ok || len(items) != 1 {
			return Request{}, fmt.Errorf("unknown or repeated trace parameter %q", key)
		}
		var err error
		switch property.Type {
		case "integer":
			body[key], err = strconv.Atoi(items[0])
		case "object":
			var modes map[string]string
			err = json.Unmarshal([]byte(items[0]), &modes)
			body[key] = modes
		case "array":
			var filters []map[string]any
			err = json.Unmarshal([]byte(items[0]), &filters)
			body[key] = filters
		default:
			body[key] = items[0]
		}
		if err != nil {
			return Request{}, fmt.Errorf("%s: %w", key, err)
		}
	}
	data, err := json.Marshal(body)
	if err != nil {
		return Request{}, err
	}
	var request Request
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	err = decoder.Decode(&request)
	return request, err
}

func writeJSON(w http.ResponseWriter, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	_ = json.NewEncoder(w).Encode(payload)
}
