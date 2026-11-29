package profiles

import (
	stdcontext "context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"

	"github.com/flanksource/commons-db/cmd/query/devtools"
	"github.com/flanksource/commons-db/otel/span"
	"github.com/flanksource/commons-db/query"
)

// unwrapPreviewSampleLimit bounds the documents read to preview unwrap rules:
// enough to find one that carries each field, not a full sample.
const unwrapPreviewSampleLimit = 20

type sampleUnwrapResponse struct {
	Previews []span.RulePreview `json:"previews"`
	// Sampled is how many documents the rules were run over, so "no document
	// carries this field" can say how many it looked at.
	Sampled int `json:"sampled"`
}

// unwrap answers what each of the draft's unwrap rules does to its field.
//
// Sampling unwraps in the provider, so the rows /profile/sample returns no longer
// hold the value a rule acts on. This reads the same documents with the rules
// left out and then runs them through span.Unwrap — the code the provider runs —
// so the before, the after and any error are the server's, not a second
// implementation's. The draft's columns, aliases, filters and processors are left
// out too: they read unwrapped rows, and previewing a rule must not depend on
// them.
func (h *profileSampleHandler) unwrap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeSampleError(w, http.StatusMethodNotAllowed, sampleError(h.ctx, errors.New("unwrap preview requires POST")))
		return
	}
	defer func() { _ = r.Body.Close() }()
	var request profileSampleRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeSampleError(w, http.StatusBadRequest, sampleError(h.ctx, fmt.Errorf("invalid unwrap preview request: %w", err)))
		return
	}
	rules, profile, err := splitUnwrapRules(request.Profile)
	if err != nil {
		writeSampleError(w, http.StatusBadRequest, sampleError(h.ctx, err))
		return
	}
	response := sampleUnwrapResponse{Previews: []span.RulePreview{}}
	if len(rules) > 0 {
		ctx, cancel := WithProfiles(h.ctx, h.store, h.prepare, r.Context()).WithTimeout(profileSampleTimeout)
		defer cancel()
		ctx = devtools.WithRequestRecorder(ctx, r)
		result, err := query.Sample(ctx.WithName("sample-unwrap"), profile, query.SampleOptions{
			Params: request.Params, Filters: request.Filters, FilterColumns: request.FilterColumns,
			Page: query.PageRequest{Limit: unwrapPreviewSampleLimit},
		})
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, stdcontext.DeadlineExceeded) {
				status = http.StatusGatewayTimeout
			}
			writeSampleError(w, status, sampleError(ctx, err))
			return
		}
		documents := make([]map[string]any, len(result.MappingInputRows))
		for index, row := range result.MappingInputRows {
			documents[index] = row
		}
		response.Previews, response.Sampled = span.PreviewUnwrap(documents, rules), len(documents)
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// splitUnwrapRules separates the draft's provider unwrap rules from a profile
// that reads the documents as the backend holds them.
func splitUnwrapRules(profile query.Profile) ([]span.UnwrapRule, query.Profile, error) {
	raw, declared := profile.Provider.Options["unwrap"]
	if !declared {
		return nil, profile, nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, profile, fmt.Errorf("unwrap option: %w", err)
	}
	var rules []span.UnwrapRule
	if err := json.Unmarshal(encoded, &rules); err != nil {
		return nil, profile, fmt.Errorf("unwrap option must be a list of {field, as} rules: %w", err)
	}
	options := maps.Clone(profile.Provider.Options)
	delete(options, "unwrap")
	profile.Provider.Options = options
	profile.Columns, profile.Aliases, profile.Ignore, profile.Filters, profile.Processors = nil, nil, nil, nil, nil
	return rules, profile, nil
}
