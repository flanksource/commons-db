package profiles

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/flanksource/commons-db/query"
	"github.com/samber/oops"
)

// sampleJSONPathPath is a child of the reserved "sample" name rather than a
// sibling of it, so evaluating a path costs no second profile name: the exec
// handler only claims single-segment /profile/{name}, and the sample handler
// only claims that segment exactly.
const sampleJSONPathPath = "/profile/" + sampleProfileName + "/jsonpath"

type sampleJSONPathHandler struct {
	prefix string
	next   http.Handler
}

// The row travels in the request because it came out of /profile/sample moments
// earlier. Re-running someone's backend query on every keystroke to fetch a row
// the caller is already holding would make the preview cost real money.
type sampleJSONPathRequest struct {
	JSONPath string    `json:"jsonpath"`
	Source   string    `json:"source,omitempty"`
	Row      query.Row `json:"row"`
}

// Matches carries every match rather than the 0/1/N collapse a column cell gets,
// so an author can tell "selected nothing" from "selected one null".
type sampleJSONPathResponse struct {
	Matches []any  `json:"matches"`
	Count   int    `json:"count"`
	Error   string `json:"error,omitempty"`

	// FilterField, FilterNested and FilterWhere are the pushdown the path buys.
	// A path that picks one entry of a repeated field reports the container it
	// picks from, because the author has to declare that container as `nested`
	// before the selection can be applied — the preview is where they find that
	// out, rather than after saving a column whose filter silently went missing.
	FilterField  string            `json:"filterField,omitempty"`
	FilterNested string            `json:"filterNested,omitempty"`
	FilterWhere  map[string]string `json:"filterWhere,omitempty"`
}

func newSampleJSONPathHandler(prefix string, next http.Handler) *sampleJSONPathHandler {
	return &sampleJSONPathHandler{prefix: strings.TrimRight(prefix, "/"), next: next}
}

func (h *sampleJSONPathHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != h.prefix+sampleJSONPathPath {
		h.next.ServeHTTP(w, r)
		return
	}
	if r.Method != http.MethodPost {
		writeSampleError(w, http.StatusMethodNotAllowed, oops.With("operation", "profile.sample.jsonpath").Errorf("jsonpath evaluation requires POST"))
		return
	}
	defer func() { _ = r.Body.Close() }()
	var request sampleJSONPathRequest
	if status, err := decodeSampleRequest(w, r, &request, "jsonpath"); err != nil {
		writeSampleError(w, status, oops.With("operation", "profile.sample.jsonpath").Wrap(err))
		return
	}

	response := sampleJSONPathResponse{Matches: []any{}}
	// A half-written path is the normal state of the input this serves, so an
	// unparseable one is an answer — the parser's own message, which is the
	// useful part — not a failed request.
	if expression := strings.TrimSpace(request.JSONPath); expression == "" {
		response.Error = "enter a JSONPath expression"
	} else if matches, err := query.EvalJSONPath(expression, request.Source, request.Row); err != nil {
		response.Error = err.Error()
	} else {
		response.Matches = matches
		response.Count = len(matches)
		if target, ok := query.FilterTargetForJSONPath(expression, request.Source); ok {
			response.FilterField = target.Field
			response.FilterNested = target.Container
			response.FilterWhere = target.Where
		}
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
