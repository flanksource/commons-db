package tracequery

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/commons-db/connection/crd"
	"github.com/flanksource/commons-db/connection/store"
	"github.com/flanksource/commons-db/inspect/opensearch/opensearchtest"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// jaegerCore is the mapping every Jaeger span index shares; the tag shapes
// below add where span and process tags are kept.
var jaegerCore = map[string]string{"traceID": "keyword", "spanID": "keyword", "startTimeMillis": "long", "duration": "long", "operationName": "keyword", "process": "object", "process.serviceName": "keyword"}

// Jaeger keeps tags as nested key/value lists, or with tags_as_fields as
// tag.<key> keyword fields with "." written as "@".
var (
	nestedTags    = map[string]string{"tags": "nested", "tags.key": "keyword", "tags.value": "keyword", "process.tags": "nested", "process.tags.key": "keyword", "process.tags.value": "keyword"}
	tagsAsFields  = map[string]string{"tag": "object", "process.tag": "object", "tag.oipa@plan@guid": "keyword"}
	bothTagShapes = mappingOf(nestedTags, tagsAsFields)
)

func mappingOf(shapes ...map[string]string) map[string]string {
	mapping := maps.Clone(jaegerCore)
	for _, shape := range shapes {
		maps.Copy(mapping, shape)
	}
	return mapping
}

// serveMapping answers the inspection requests a trace read makes from
// mapping: the _field_caps of every field or the named ones, and a named
// field's mapping, after the newest index they are read from. It reports
// whether r was one of them.
func serveMapping(w http.ResponseWriter, r *http.Request, mapping map[string]string) bool {
	if opensearchtest.ServeNewestIndex(w, r) {
		return true
	}
	if strings.HasSuffix(r.URL.Path, "/_field_caps") {
		names := strings.Split(r.URL.Query().Get("fields"), ",")
		if names[0] == "*" {
			names = slices.Collect(maps.Keys(mapping))
		}
		fields := map[string]any{}
		for _, name := range names {
			if typ, ok := mapping[name]; ok {
				fields[name] = map[string]any{typ: map[string]any{"searchable": true, "aggregatable": true}}
			}
		}
		Expect(json.NewEncoder(w).Encode(map[string]any{"fields": fields})).To(Succeed())
		return true
	}
	if strings.Contains(r.URL.Path, "/_mapping/field/") {
		field := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		Expect(json.NewEncoder(w).Encode(map[string]any{"traces-example": map[string]any{"mappings": map[string]any{field: map[string]any{"full_name": field, "mapping": map[string]any{field: map[string]any{"type": mapping[field]}}}}}})).To(Succeed())
		return true
	}
	return false
}

// jaegerIndex is a fake OpenSearch over Jaeger span documents mapped as
// mapping. It evaluates the bool, nested, term, terms, prefix, exists and
// numeric range clauses a trace read sends, and records each search body's
// query.
type jaegerIndex struct {
	// countTakes delays each count of traces.
	countTakes time.Duration
	// resultWindow is the most hits a request may ask for, when positive.
	resultWindow int
	mapping      map[string]string
	docs         []map[string]any
	mu           sync.Mutex
	queries      []any
	// reads are the queries among them that returned span documents.
	reads []any
	// delay holds every answer back; failedShards is reported in each.
	delay        time.Duration
	failedShards int
}

func (x *jaegerIndex) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer GinkgoRecover()
	if r.Method == http.MethodHead {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	Expect(r.URL.Path).NotTo(Or(HaveSuffix("/scroll"), HaveSuffix("/point_in_time")), "a trace search holds nothing in the cluster")
	Expect(r.URL.Query()).NotTo(HaveKey("scroll"))
	if serveMapping(w, r, x.mapping) {
		return
	}
	var body map[string]any
	Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
	time.Sleep(x.delay)
	shards := map[string]any{"total": 5, "successful": 5 - x.failedShards, "failed": x.failedShards}
	if aggs, ok := body["aggregations"].(map[string]any); ok {
		x.mu.Lock()
		x.queries = append(x.queries, body["query"])
		x.mu.Unlock()
		Expect(json.NewEncoder(w).Encode(map[string]any{"took": 1, "_shards": shards, "hits": map[string]any{"hits": []any{}}, "aggregations": x.aggregate(aggs, body["query"])})).To(Succeed())
		return
	}
	refused := func(hits int) bool {
		if x.resultWindow <= 0 || hits <= x.resultWindow {
			return false
		}
		w.WriteHeader(http.StatusBadRequest)
		Expect(json.NewEncoder(w).Encode(map[string]any{"status": 400, "error": map[string]any{"type": "illegal_argument_exception",
			"reason": fmt.Sprintf("Result window is too large, from + size must be less than or equal to: [%d] but was [%d].", x.resultWindow, hits)}})).To(Succeed())
		return true
	}
	if body["collapse"] != nil {
		size, _ := strconv.Atoi(r.URL.Query().Get("size"))
		if refused(int(body["from"].(float64)) + size) {
			return
		}
		x.mu.Lock()
		x.queries = append(x.queries, body["query"])
		x.mu.Unlock()
		Expect(json.NewEncoder(w).Encode(map[string]any{"took": 1, "_shards": shards, "hits": map[string]any{"hits": x.collapse(body, size)}})).To(Succeed())
		return
	}
	if size, _ := body["size"].(float64); refused(int(size)) {
		return
	}
	if body["_source"] == false || len(checksOf(body)) > 0 {
		x.respondScan(w, body, shards)
		return
	}
	after, _ := body["search_after"].([]any)
	if after == nil {
		x.mu.Lock()
		x.queries, x.reads = append(x.queries, body["query"]), append(x.reads, body["query"])
		x.mu.Unlock()
	}
	position := func(hit any) []any { return hit.(map[string]any)["sort"].([]any) }
	order := func(a, b []any) int {
		return cmp.Or(cmp.Compare(a[0].(float64), b[0].(float64)), cmp.Compare(a[1].(string), b[1].(string)))
	}
	hits := []any{}
	for _, doc := range x.docs {
		hit := map[string]any{"_index": "traces-example", "_id": doc["spanID"], "_source": doc, "sort": []any{cmp.Or(doc["startTimeMillis"], doc["startTimeUnixNano"]), doc["spanID"]}}
		if matches(body["query"].(map[string]any), doc) && (after == nil || order(position(hit), after) > 0) {
			hits = append(hits, hit)
		}
	}
	slices.SortFunc(hits, func(a, b any) int { return order(position(a), position(b)) })
	if size, ok := body["size"].(float64); ok {
		hits = hits[:min(int(size), len(hits))]
	}
	Expect(json.NewEncoder(w).Encode(map[string]any{"took": 1, "hits": map[string]any{"total": map[string]any{"value": len(hits), "relation": "eq"}, "hits": hits}})).To(Succeed())
}

// collapse is a page of the newest document of each value of a field.
func (x *jaegerIndex) collapse(body map[string]any, size int) []any {
	field, sorts := body["collapse"].(map[string]any)["field"].(string), body["sort"].([]any)
	clock := slices.Collect(maps.Keys(sorts[0].(map[string]any)))[0]
	Expect(sorts).To(Equal([]any{map[string]any{clock: "desc"}, map[string]any{field: "asc"}}))
	latest := map[string]float64{}
	for _, doc := range x.docs {
		if body["query"] == nil || matches(body["query"].(map[string]any), doc) {
			value := lookup(doc, field).(string)
			latest[value] = max(latest[value], lookup(doc, clock).(float64))
		}
	}
	values := slices.SortedFunc(maps.Keys(latest), func(a, b string) int { return cmp.Or(cmp.Compare(latest[b], latest[a]), cmp.Compare(a, b)) })
	from := min(int(body["from"].(float64)), len(values))
	hits := []any{}
	for _, value := range values[from:min(from+size, len(values))] {
		hits = append(hits, map[string]any{"_index": "traces-example", "_id": value, "sort": []any{latest[value], value}})
	}
	return hits
}

// aggregate answers a value lookup over the documents query matches: a field's
// values with their counts, by count or newest document first, and how many.
func (x *jaegerIndex) aggregate(aggs map[string]any, query any) map[string]any {
	list := ""
	// scoped is the aggregation inside the nested list, and the entry of it, a
	// lookup reads its values from.
	scoped := func(aggregation map[string]any) (inner, entry map[string]any) {
		for {
			if nested, ok := aggregation["nested"].(map[string]any); ok {
				list = nested["path"].(string)
			} else if filter, ok := aggregation["filter"].(map[string]any); ok {
				entry = filter
			} else {
				return aggregation, entry
			}
			aggregation = aggregation["aggregations"].(map[string]any)["__clicky_scope"].(map[string]any)
		}
	}
	if _, wanted := aggs["__clicky_values"]; !wanted {
		time.Sleep(x.countTakes)
	}
	total, entry := scoped(aggs["__clicky_total"].(map[string]any))
	values, wanted := aggs["__clicky_values"].(map[string]any)
	if wanted {
		values, _ = scoped(values)
	}
	if !wanted {
		values = map[string]any{"terms": map[string]any{"field": total["cardinality"].(map[string]any)["field"], "size": float64(0)}}
	}
	terms := values["terms"].(map[string]any)
	field, size := terms["field"].(string), int(terms["size"].(float64))
	clock := ""
	if terms["order"] != nil {
		clock = values["aggregations"].(map[string]any)["__clicky_latest"].(map[string]any)["max"].(map[string]any)["field"].(string)
	}
	counts, latest := map[string]int{}, map[string]float64{}
	for _, doc := range x.docs {
		if query != nil && !matches(query.(map[string]any), doc) {
			continue
		}
		if list != "" {
			entries, _ := lookup(doc, list).([]any)
			for _, tag := range entries {
				tagged := nest(list, tag)
				if value, ok := lookup(tagged, field).(string); ok && (entry == nil || matches(entry, tagged)) {
					counts[value]++
				}
			}
			continue
		}
		value, ok := lookup(doc, field).(string)
		if !ok {
			continue
		}
		counts[value]++
		if clock != "" {
			latest[value] = max(latest[value], lookup(doc, clock).(float64))
		}
	}
	buckets := []any{}
	for _, value := range slices.SortedFunc(maps.Keys(counts), func(a, b string) int {
		if clock != "" {
			return cmp.Or(cmp.Compare(latest[b], latest[a]), cmp.Compare(a, b))
		}
		return cmp.Or(cmp.Compare(counts[b], counts[a]), cmp.Compare(a, b))
	}) {
		if len(buckets) < size {
			buckets = append(buckets, map[string]any{"key": value, "doc_count": counts[value]})
		}
	}
	answer := map[string]any{"__clicky_total": map[string]any{"value": len(counts)}}
	if wanted {
		answer["__clicky_values"] = map[string]any{"buckets": buckets}
	}
	return answer
}

// conjuncts is every clause a query requires of one document, but its window.
func conjuncts(query any) []string {
	clause := query.(map[string]any)
	if body, ok := clause["bool"].(map[string]any); ok && body["should"] == nil && body["must_not"] == nil {
		result := []string{}
		for _, child := range body["filter"].([]any) {
			result = append(result, conjuncts(child)...)
		}
		return result
	}
	if clause["range"] != nil || clause["match_all"] != nil {
		return nil
	}
	return []string{toJSON(clause)}
}

// traceSearches is each different thing the lookups of traces by their spans
// required, besides a window.
func traceSearches(index *jaegerIndex) [][]string {
	result := [][]string{}
	for _, query := range index.queries {
		if clauses := conjuncts(query); len(clauses) > 0 && !strings.Contains(clauses[0], `{"traceID":[`) {
			if !slices.ContainsFunc(result, func(other []string) bool { return slices.Equal(other, clauses) }) {
				result = append(result, clauses)
			}
		}
	}
	return result
}

// readTraces is the trace IDs the one read of spans asked for.
func readTraces(index *jaegerIndex) []string {
	Expect(index.reads).To(HaveLen(1))
	clauses := conjuncts(index.reads[0])
	Expect(clauses).To(HaveLen(1))
	var clause struct {
		Terms struct {
			TraceID []string `json:"traceID"`
		} `json:"terms"`
	}
	Expect(json.Unmarshal([]byte(clauses[0]), &clause)).To(Succeed())
	return clause.Terms.TraceID
}

func matches(clause map[string]any, doc map[string]any) bool {
	for op, raw := range clause {
		body := raw.(map[string]any)
		switch op {
		case "bool":
			return matchesBool(body, doc)
		case "nested":
			path := body["path"].(string)
			entries, _ := lookup(doc, path).([]any)
			return slices.ContainsFunc(entries, func(entry any) bool {
				return matches(body["query"].(map[string]any), nest(path, entry))
			})
		case "exists":
			return lookup(doc, body["field"].(string)) != nil
		case "range":
			return matchesRange(body, doc)
		case "match_all":
			return true
		}
		for field, want := range body {
			got := lookup(doc, field)
			switch op {
			case "term":
				if options, ok := want.(map[string]any); ok {
					Expect(options["case_insensitive"]).To(BeTrue())
					text, _ := got.(string)
					return strings.EqualFold(text, options["value"].(string))
				}
				return got == want
			case "terms":
				// OpenSearch reads each term as the type the field is mapped as.
				return got != nil && slices.ContainsFunc(want.([]any), func(term any) bool { return fmt.Sprint(term) == fmt.Sprint(got) })
			case "prefix":
				text, ok := got.(string)
				return ok && strings.HasPrefix(text, want.(string))
			case "wildcard":
				text, ok := got.(string)
				matched, err := path.Match(want.(string), text)
				return ok && err == nil && matched
			}
		}
	}
	Fail("fake index cannot evaluate " + toJSON(clause))
	return false
}

func matchesBool(body map[string]any, doc map[string]any) bool {
	all := func(key string) bool {
		clauses, _ := body[key].([]any)
		return !slices.ContainsFunc(clauses, func(c any) bool { return !matches(c.(map[string]any), doc) })
	}
	should, _ := body["should"].([]any)
	mustNot, _ := body["must_not"].([]any)
	return all("filter") && all("must") && !slices.ContainsFunc(mustNot, func(c any) bool { return matches(c.(map[string]any), doc) }) &&
		(len(should) == 0 || slices.ContainsFunc(should, func(c any) bool { return matches(c.(map[string]any), doc) }))
}

// matchesRange bounds a numeric time field by the epoch values a read encodes.
func matchesRange(body map[string]any, doc map[string]any) bool {
	for field, raw := range body {
		got, ok := lookup(doc, field).(float64)
		if !ok {
			return false
		}
		for bound, value := range raw.(map[string]any) {
			want, numeric := value.(float64)
			if !numeric {
				continue
			}
			if !map[string]bool{"gte": got >= want, "gt": got > want, "lte": got <= want, "lt": got < want}[bound] {
				return false
			}
		}
	}
	return true
}

func lookup(doc map[string]any, field string) any {
	var current any = doc
	for _, part := range strings.Split(field, ".") {
		object, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = object[part]
	}
	return current
}

func nest(path string, value any) map[string]any {
	parts := strings.Split(path, ".")
	for i := len(parts) - 1; i > 0; i-- {
		value = map[string]any{parts[i]: value}
	}
	return map[string]any{parts[0]: value}
}

func toJSON(value any) string {
	encoded, err := json.Marshal(value)
	Expect(err).NotTo(HaveOccurred())
	return string(encoded)
}

func jaegerSpan(trace, id, parent, service string, at time.Time, tags ...string) map[string]any {
	entries := []any{}
	for i := 0; i < len(tags); i += 2 {
		entries = append(entries, map[string]any{"key": tags[i], "type": "string", "value": tags[i+1]})
	}
	doc := map[string]any{"startTimeMillis": float64(at.UnixMilli()), "traceID": trace, "spanID": id, "operationName": id, "duration": float64(1000), "tags": entries, "process": map[string]any{"serviceName": service, "tags": []any{}}}
	if parent != "" {
		doc["references"] = []any{map[string]any{"refType": "CHILD_OF", "spanID": parent}}
	}
	return doc
}

// jaegerService searches index through an OpenSearch connection holding
// properties.
func jaegerService(index *jaegerIndex, properties types.JSONStringMap) Service {
	server := httptest.NewServer(index)
	DeferCleanup(server.Close)
	catalog, err := store.New(store.Layer{Name: store.LayerCWD, Dir: GinkgoT().TempDir()})
	Expect(err).NotTo(HaveOccurred())
	search, err := crd.FromModel(models.Connection{Name: "search", Type: models.ConnectionTypeOpenSearch, URL: server.URL, Properties: properties})
	Expect(err).NotTo(HaveOccurred())
	Expect(catalog.Save(store.LayerCWD, search)).To(Succeed())
	return Service{Connections: catalog}
}

var _ = Describe("OpenSearch trace pushdown", func() {
	const plan = "oipa.plan.guid"
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	window := Request{Source: "search", Index: "traces-*", Format: "jaeger", From: at.Add(-time.Minute).Format(time.RFC3339Nano), Until: at.Add(time.Minute).Format(time.RFC3339Nano)}
	nestedTag := func(path, inner string) string {
		return `{"nested":{"path":"` + path + `","query":{"bool":{"filter":[{"term":{"` + path + `.key":"` + plan + `"}}` + inner + `]}}}}`
	}
	either := func(span, resource string) string {
		return `{"bool":{"minimum_should_match":1,"should":[` + span + `,` + resource + `]}}`
	}

	// unless is the resource's clause, which counts only where the span has none.
	unless := func(own, resource string) string {
		return `{"bool":{"filter":[{"bool":{"minimum_should_match":1,"should":[` + resource + `]}}],"must_not":[` + own + `]}}`
	}

	It("tells an AI chat how to query the trace itself, without the connection's credentials", func() {
		index := &jaegerIndex{mapping: mappingOf(nestedTags), docs: []map[string]any{jaegerSpan("trace-a", "a-root", "", "oipa", at, plan, "X")}}
		response := httptest.NewRecorder()
		Handler(jaegerService(index, types.JSONStringMap{"index": "traces-*", "format": "jaeger"}), "search").ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/trace-a?__export=ai", nil))
		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		Expect(response.Body.String()).To(And(
			MatchRegexp(`Backend.*OpenSearch at http://127\.0\.0\.1:\d+`), MatchRegexp(`Index.*traces-\\?\*`), MatchRegexp(`Trace ID field.*traceID`),
			MatchRegexp(`POST http://127\.0\.0\.1:\d+/traces-\*/_search`), ContainSubstring(`"traceID": "trace-a"`), ContainSubstring("a-root"),
		))
	})

	DescribeTable("finds the traces with an included attribute through the index's tag shape", func(expr string, mapping map[string]string, expected string) {
		index := &jaegerIndex{mapping: mapping, docs: []map[string]any{jaegerSpan("trace-a", "a-root", "", "oipa", at, plan, "X")}}
		request := window
		request.Attributes = Modes{expr: Include}
		_, err := jaegerService(index, nil).Search(context.Background(), request)
		Expect(err).NotTo(HaveOccurred())
		Expect(traceSearches(index)).To(HaveExactElements(HaveExactElements(MatchJSON(expected))))
	},
		Entry("key=value as a nested term", plan+"=X", mappingOf(nestedTags),
			either(nestedTag("tags", `,{"term":{"tags.value":"X"}}`), unless(nestedTag("tags", ""), nestedTag("process.tags", `,{"term":{"process.tags.value":"X"}}`)))),
		Entry("key=prefix* as a nested prefix", plan+"=AB*", mappingOf(nestedTags),
			either(nestedTag("tags", `,{"prefix":{"tags.value":"AB"}}`), unless(nestedTag("tags", ""), nestedTag("process.tags", `,{"prefix":{"process.tags.value":"AB"}}`)))),
		Entry("a bare key as a nested key term", plan, mappingOf(nestedTags),
			either(nestedTag("tags", ""), nestedTag("process.tags", ""))),
		Entry("key=value as a tag field term", plan+"=X", mappingOf(tagsAsFields),
			either(`{"term":{"tag.oipa@plan@guid":"X"}}`, unless(`{"exists":{"field":"tag.oipa@plan@guid"}}`, `{"term":{"process.tag.oipa@plan@guid":"X"}}`))),
		Entry("key=prefix* as a tag field prefix", plan+"=AB*", mappingOf(tagsAsFields),
			either(`{"prefix":{"tag.oipa@plan@guid":"AB"}}`, unless(`{"exists":{"field":"tag.oipa@plan@guid"}}`, `{"prefix":{"process.tag.oipa@plan@guid":"AB"}}`))),
		Entry("a bare key as a tag field exists", plan, mappingOf(tagsAsFields),
			either(`{"exists":{"field":"tag.oipa@plan@guid"}}`, `{"exists":{"field":"process.tag.oipa@plan@guid"}}`)),
		Entry("key=value as either shape on an index holding both", plan+"=X", bothTagShapes,
			`{"bool":{"minimum_should_match":1,"should":[{"term":{"tag.oipa@plan@guid":"X"}},`+unless(`{"exists":{"field":"tag.oipa@plan@guid"}}`, nestedTag("tags", `,{"term":{"tags.value":"X"}}`))+
				`,`+unless(`{"exists":{"field":"tag.oipa@plan@guid"}},`+nestedTag("tags", ""), `{"term":{"process.tag.oipa@plan@guid":"X"}},`+unless(`{"exists":{"field":"process.tag.oipa@plan@guid"}}`, nestedTag("process.tags", `,{"term":{"process.tags.value":"X"}}`)))+`]}}`),
	)

	It("asks for every part of a filter at once, exclusions and wildcards too", func() {
		index := &jaegerIndex{mapping: mappingOf(nestedTags), docs: []map[string]any{jaegerSpan("trace-a", "a-root", "", "oipa", at, plan, "A")}}
		request := window
		request.Attributes = Modes{plan + "=A": Include, plan + "=B": Include, "oipa.rule.name": Exclude}
		result, err := jaegerService(index, nil).Search(context.Background(), request)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Traces).To(HaveLen(1))
		absent := strings.ReplaceAll(either(nestedTag("tags", ""), nestedTag("process.tags", "")), plan, "oipa.rule.name")
		Expect(traceSearches(index)).To(HaveExactElements(HaveExactElements(MatchJSON(`{"bool":{"filter":[{"bool":{"minimum_should_match":1,"should":[` +
			strings.Join([]string{
				nestedTag("tags", `,{"term":{"tags.value":"A"}}`), unless(nestedTag("tags", ""), nestedTag("process.tags", `,{"term":{"process.tags.value":"A"}}`)),
				nestedTag("tags", `,{"term":{"tags.value":"B"}}`), unless(nestedTag("tags", ""), nestedTag("process.tags", `,{"term":{"process.tags.value":"B"}}`)),
			}, ",") + `]}}],"must_not":[` + absent + `]}}`))))
	})

	It("names the attribute an index cannot filter on, rather than ignore it", func() {
		mapping := mappingOf(tagsAsFields)
		mapping["tag.notes"] = "text"
		index := &jaegerIndex{mapping: mapping, docs: []map[string]any{jaegerSpan("trace-a", "a-root", "", "oipa", at)}}
		request := window
		request.Attributes = Modes{"notes=x": Include}
		_, err := jaegerService(index, nil).Search(context.Background(), request)
		Expect(err).To(MatchError(ContainSubstring(`cannot filter on "notes=x"`)))
	})

	It("leaves the by-trace-ID read unchanged", func() {
		index := &jaegerIndex{mapping: mappingOf(nestedTags)}
		request := window
		request.From, request.Until = "", ""
		request.Attributes = Modes{plan + "=X": Include}
		_, err := jaegerService(index, nil).ReadSpans(context.Background(), request, ReadOptions{IDs: []string{"trace-a"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(toJSON(index.queries)).To(MatchJSON(`[{"terms":{"traceID":["trace-a"]}}]`))
	})

	It("finds traces with one span that meets every included key and service, and reads them whole", func() {
		index := &jaegerIndex{mapping: mappingOf(nestedTags), docs: []map[string]any{
			jaegerSpan("trace-a", "a-root", "", "oipa", at),
			jaegerSpan("trace-a", "a-rule", "a-root", "rules", at.Add(time.Millisecond), plan, "X", "oipa.rule.name", "Premium"),
			jaegerSpan("trace-a", "a-jdbc", "a-root", "db", at.Add(2*time.Millisecond)),
			jaegerSpan("trace-b", "b-root", "", "oipa", at, plan, "X"),
			jaegerSpan("trace-b", "b-rule", "b-root", "rules", at.Add(time.Millisecond), "oipa.rule.name", "Premium"),
		}}
		request := window
		request.Attributes = Modes{plan + "=X": Include, "oipa.rule.name=Prem*": Include}
		request.Services = Modes{"rules": Include}
		result, err := jaegerService(index, nil).Search(context.Background(), request)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Traces).To(HaveExactElements(And(HaveField("TraceID", "trace-a"), HaveField("SpanCount", 3))))
		Expect(traceSearches(index)).To(HaveExactElements(HaveLen(3)))
		Expect(readTraces(index)).To(HaveExactElements("trace-a"))
	})

	It("reports a read that ran out of time rather than an empty result", func() {
		index := &jaegerIndex{mapping: mappingOf(nestedTags), docs: []map[string]any{jaegerSpan("trace-a", "a-root", "", "web", at)}}
		service := jaegerService(index, nil)
		_, err := service.Search(context.Background(), window)
		Expect(err).NotTo(HaveOccurred())
		index.delay = 200 * time.Millisecond
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		_, err = service.Search(ctx, window)
		Expect(err).To(MatchError(context.DeadlineExceeded))
	})

	It("fails when some shards did not answer, as traces would be missing", func() {
		index := &jaegerIndex{mapping: mappingOf(nestedTags), docs: []map[string]any{jaegerSpan("trace-a", "a-root", "", "web", at)}, failedShards: 2}
		_, err := jaegerService(index, nil).Search(context.Background(), window)
		Expect(err).To(MatchError(ContainSubstring("answered from only 3 of 5 shards")))
	})

	It("reads the spans of a trace outside the window", func() {
		index := &jaegerIndex{mapping: mappingOf(nestedTags), docs: []map[string]any{
			jaegerSpan("trace-x", "x-root", "", "checkout", at.Add(-2*time.Minute)),
			jaegerSpan("trace-x", "x-db", "x-root", "db", at),
			jaegerSpan("trace-y", "y-root", "", "inventory", at),
			jaegerSpan("trace-z", "z-root", "", "payments", at),
			jaegerSpan("trace-z", "z-bill", "z-root", "billing", at.Add(2*time.Minute)),
		}}
		request := window
		request.Services = Modes{"db": Include}
		result, err := jaegerService(index, nil).Search(context.Background(), request)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Traces).To(HaveExactElements(And(HaveField("TraceID", "trace-x"), HaveField("SpanCount", 2))))
	})

	It("reads a filter on the service.name normalization derives as one on the span's service", func() {
		index := &jaegerIndex{mapping: mappingOf(nestedTags), docs: []map[string]any{
			jaegerSpan("trace-a", "a-root", "", "checkout", at),
			jaegerSpan("trace-b", "b-root", "", "inventory", at),
		}}
		request := window
		request.Attributes = Modes{"service.name=checkout": Include}
		result, err := jaegerService(index, nil).Search(context.Background(), request)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Traces).To(HaveExactElements(HaveField("TraceID", "trace-a")))
		Expect(readTraces(index)).To(HaveExactElements("trace-a"))
	})

	It("reports the service the connection's span layout names, which a service filter matches", func() {
		mapping := mappingOf(nestedTags)
		mapping["custom_service"] = "keyword"
		span := jaegerSpan("trace-s", "s-root", "", "jaeger-service", at)
		span["custom_service"] = "checkout"
		index := &jaegerIndex{mapping: mapping, docs: []map[string]any{span}}
		request := window
		request.Services = Modes{"checkout": Include}
		result, err := jaegerService(index, types.JSONStringMap{"span_layout": `{"fields":{"service":{"source":"custom_service"}}}`}).Search(context.Background(), request)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Traces).To(HaveExactElements(And(HaveField("TraceID", "trace-s"), HaveField("Service", "checkout"))))
	})

	It("bounds a window on a numeric timestamp in its source unit", func() {
		mapping := map[string]string{"traceID": "keyword", "spanID": "keyword", "startTimeUnixNano": "long", "durationNano": "long", "operationName": "keyword", "process": "object", "process.serviceName": "keyword"}
		span := func(trace string, started time.Time) map[string]any {
			return map[string]any{"traceID": trace, "spanID": trace + "-root", "startTimeUnixNano": float64(started.UnixNano()), "durationNano": float64(time.Millisecond), "operationName": "GET /", "process": map[string]any{"serviceName": "web"}}
		}
		index := &jaegerIndex{mapping: mapping, docs: []map[string]any{span("trace-in", at), span("trace-before", at.Add(-2*time.Minute))}}
		request := window
		request.Format = ""
		result, err := jaegerService(index, nil).Search(context.Background(), request)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Traces).To(HaveExactElements(HaveField("TraceID", "trace-in")))
	})

	It("reads spans whose trace ID the connection's span layout names", func() {
		mapping := mappingOf(nestedTags)
		delete(mapping, "traceID")
		mapping["custom_trace_id"] = "keyword"
		span := jaegerSpan("trace-k", "k-root", "", "web", at)
		span["custom_trace_id"] = span["traceID"]
		delete(span, "traceID")
		index := &jaegerIndex{mapping: mapping, docs: []map[string]any{span}}
		service := jaegerService(index, types.JSONStringMap{"span_layout": `{"fields":{"trace_id":{"source":"custom_trace_id"}}}`})
		result, err := service.Search(context.Background(), window)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Traces).To(HaveExactElements(HaveField("TraceID", "trace-k")))
		detail, err := service.Trace(context.Background(), window, "trace-k")
		Expect(err).NotTo(HaveOccurred())
		Expect(detail.Spans).To(HaveExactElements(HaveField("SpanID", "k-root")))
	})
})
