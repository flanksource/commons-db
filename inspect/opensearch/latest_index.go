package opensearchinspect

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	inspection "github.com/flanksource/commons-db/inspect"
	logsopensearch "github.com/flanksource/commons-db/logs/opensearch"
	"github.com/opensearch-project/opensearch-go/v2/opensearchapi"
)

// Mapping inspection reads one index, never the whole set behind a target.
//
// `_field_caps` on `jaeger-span-*` fans out to every retained daily index, and
// on a cluster short of heap that one request is enough to trip the parent
// breaker. The newest index carries the mapping today's documents are written
// with, which is the mapping a query has to agree with; the search itself still
// runs over the whole target.

// LatestIndex is the newest concrete index behind a target, by creation date.
type LatestIndex struct {
	Index   string    `json:"index"`
	Created time.Time `json:"created"`
}

// NoIndexError reports a target no index is behind.
type NoIndexError struct{ Pattern string }

func (e NoIndexError) Error() string {
	return fmt.Sprintf("no OpenSearch index matches %q", e.Pattern)
}

// clock is the inspection caches' time source.
var clock = time.Now

// Built on first use rather than at init, so its freshness window is read
// after -P properties have been applied.
var latestIndexCache = sync.OnceValue(func() *inspection.Memo[LatestIndex] {
	return inspection.NewMemo(inspection.MemoOptions[LatestIndex]{
		Policy: inspection.Policy(inspection.CacheClassOpenSearchLatestIndex),
		Now:    func() time.Time { return clock() },
	})
})

// concreteIndex reports a target that already names exactly one index.
func concreteIndex(target Target) bool {
	return target.Kind == "index" && !strings.ContainsAny(target.Name, "*,")
}

// inspectedIndex is the one index whose mapping answers for target.
func (i *Inspector) inspectedIndex(ctx context.Context, target Target, refresh bool) (string, error) {
	if concreteIndex(target) {
		return target.Name, nil
	}
	latest, err := i.newestIndex(ctx, target, refresh)
	return latest.Index, err
}

// newestIndex is the newest concrete index behind target and when it was made.
func (i *Inspector) newestIndex(ctx context.Context, target Target, refresh bool) (LatestIndex, error) {
	if i.cacheKey == "" {
		return i.loadLatestIndex(ctx, target.QueryName())
	}
	result, err := latestIndexCache().Get(ctx, inspection.GetOptions[LatestIndex]{
		Key:     targetCacheKey(i.cacheKey, target, "latest-index", nil),
		Refresh: refresh,
		Load: func(loadContext context.Context) (LatestIndex, error) {
			return i.loadLatestIndex(loadContext, target.QueryName())
		},
		Describe: func(latest LatestIndex) string { return "inspected: " + latest.Index },
	})
	if err != nil && !result.Cache.Cached {
		return LatestIndex{}, err
	}
	return result.Value, nil
}

func (i *Inspector) loadLatestIndex(ctx context.Context, pattern string) (LatestIndex, error) {
	response, err := i.send(ctx, "list indices", func() (*opensearchapi.Response, error) {
		return i.client.Cat.Indices(
			i.client.Cat.Indices.WithContext(ctx),
			i.client.Cat.Indices.WithIndex(pattern),
			i.client.Cat.Indices.WithH("index", "creation.date"),
			i.client.Cat.Indices.WithS("creation.date:desc"),
			i.client.Cat.Indices.WithFormat("json"),
		)
	})
	if err != nil {
		return LatestIndex{}, fmt.Errorf("find the newest index of %q: %w", pattern, err)
	}
	defer func() { _ = response.Body.Close() }()
	var rows []struct {
		Index   string `json:"index"`
		Created string `json:"creation.date"`
	}
	if err := json.NewDecoder(response.Body).Decode(&rows); err != nil {
		return LatestIndex{}, fmt.Errorf("decode the indices of %q: %w", pattern, err)
	}
	var latest LatestIndex
	for _, row := range rows {
		millis, err := strconv.ParseInt(row.Created, 10, 64)
		if err != nil {
			return LatestIndex{}, fmt.Errorf("index %s has creation date %q: %w", row.Index, row.Created, err)
		}
		created := time.UnixMilli(millis).UTC()
		if latest.Index == "" || created.After(latest.Created) || (created.Equal(latest.Created) && row.Index > latest.Index) {
			latest = LatestIndex{Index: row.Index, Created: created}
		}
	}
	if latest.Index == "" {
		return LatestIndex{}, NoIndexError{Pattern: pattern}
	}
	return latest, nil
}

// send issues one inspection request, resending it while the cluster answers
// 429 (see logsopensearch.RetryTooManyRequests). The caller closes the body of
// the response it returns.
func (i *Inspector) send(ctx context.Context, operation string, request func() (*opensearchapi.Response, error)) (*opensearchapi.Response, error) {
	return logsopensearch.RetryTooManyRequests(ctx, func() (*opensearchapi.Response, error) {
		response, err := request()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", operation, err)
		}
		if !response.IsError() {
			return response, nil
		}
		defer func() { _ = response.Body.Close() }()
		return nil, logsopensearch.ReadError(logsopensearch.ErrorResponse{
			Operation: operation, Host: logsopensearch.ClientHost(i.client),
			StatusCode: response.StatusCode, Status: response.Status(), Body: response.Body,
		})
	})
}

// targetCacheKey keys one inspection of target on this connection under the
// prefix a search drops when it finds the mapping stale.
func targetCacheKey(identity string, target Target, kind string, value any) string {
	return logsopensearch.InspectionTargetPrefix(identity, target.QueryName()) +
		cacheKey(identity, kind, struct {
			Target Target
			Value  any
		}{Target: target, Value: value})
}
