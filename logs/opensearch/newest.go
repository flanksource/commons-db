package opensearch

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/flanksource/commons-db/context"
)

// MaxResultWindow is index.max_result_window's default: how deep From and Size
// may reach into a search's hits.
const MaxResultWindow = 10_000

// NewestRequest asks which values of a keyword field were written most
// recently, one page at a time.
type NewestRequest struct {
	Index string
	Field string
	// Latest is the date field documents are ordered by, newest first.
	Latest string
	// Body scopes the question to the documents its query selects.
	Body         map[string]any
	Offset, Size int
}

// NewestValue is a value and the native sort key of its newest document.
type NewestValue struct {
	Value  string
	Latest any
}

// NewestResult is a page of values; Incomplete is as in ValuesResult.
type NewestResult struct {
	Values     []NewestValue
	Incomplete string
}

// NewestValues collapses the newest documents on a field. It answers as a terms
// aggregation ordered by newest document does, without that aggregation's need
// to rebuild the field's global ordinals after every index refresh.
func (t *Searcher) NewestValues(ctx context.Context, req NewestRequest) (NewestResult, error) {
	if req.Field == "" || req.Latest == "" {
		return NewestResult{}, ctx.Oops().Errorf("the newest values need a field and a date field")
	}
	if req.Size <= 0 || req.Offset < 0 || req.Offset+req.Size > MaxResultWindow {
		return NewestResult{}, ctx.Oops().Errorf("values %d to %d of %q are outside the first %d", req.Offset, req.Offset+req.Size, req.Field, MaxResultWindow)
	}
	body := map[string]any{
		"from": req.Offset, "_source": false, "track_total_hits": false,
		"collapse": map[string]any{"field": req.Field},
		// The value breaks ties, so a page neither repeats nor skips one.
		"sort": []any{map[string]any{req.Latest: "desc"}, map[string]any{req.Field: "asc"}},
	}
	if query, ok := req.Body["query"]; ok {
		body["query"] = query
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return NewestResult{}, fmt.Errorf("encode OpenSearch newest values: %w", err)
	}
	response, err := t.SearchRaw(ctx, Request{Index: req.Index, Query: string(encoded), Limit: strconv.Itoa(req.Size)})
	if err != nil {
		return NewestResult{}, err
	}
	result := NewestResult{Values: make([]NewestValue, 0, len(response.Hits.Hits)), Incomplete: response.incomplete(req.Index)}
	for _, hit := range response.Hits.Hits {
		if len(hit.Sort) != 2 {
			return NewestResult{}, fmt.Errorf("OpenSearch newest values of %q returned a hit without its sort keys", req.Field)
		}
		result.Values = append(result.Values, NewestValue{Value: fmt.Sprint(hit.Sort[1]), Latest: hit.Sort[0]})
	}
	return result, nil
}

// incomplete is why the response may be missing documents, empty when it is not.
func (r Response) incomplete(index string) string {
	if !r.TimedOut && r.Shards.Failed == 0 {
		return ""
	}
	return fmt.Sprintf("%s answered from only %d of %d shards (timed out: %t)", index, r.Shards.Successful, r.Shards.Total, r.TimedOut)
}
