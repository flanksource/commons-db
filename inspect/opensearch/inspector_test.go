package opensearchinspect

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	opensearch "github.com/opensearch-project/opensearch-go/v2"
)

func TestInspectorTargetsAndFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_resolve/index/*":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"indices":[{"name":"logs-2","aliases":["logs"],"attributes":[]},{"name":".system","attributes":["hidden"]}],"aliases":[{"name":"logs","indices":["logs-2"]}],"data_streams":[{"name":"traces","backing_indices":[".ds-traces-1"]}]}`))
		case "/_cat/indices/logs":
			_, _ = w.Write([]byte(`[{"index":"logs-2","creation.date":"1764460800000"}]`))
		case "/logs-2/_field_caps":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"fields":{"service.name":{"keyword":{"searchable":true,"aggregatable":true}},"duration":{"long":{"searchable":true,"aggregatable":true},"double":{"searchable":true,"aggregatable":true}}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := opensearch.NewClient(opensearch.Config{Addresses: []string{server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	inspector, err := New(client, Options{})
	if err != nil {
		t.Fatal(err)
	}
	targets, err := inspector.Targets(context.Background(), TargetRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(targets.Targets) != 4 || targets.Targets[0].Kind != "alias" {
		t.Fatalf("targets = %#v", targets)
	}
	fields, err := inspector.Fields(context.Background(), FieldRequest{Target: Target{Name: "logs", Kind: "alias"}})
	if err != nil {
		t.Fatal(err)
	}
	if fields.Inspected != "logs-2" || len(fields.Fields) != 2 || !fields.Fields[0].Conflicting || fields.Fields[1].Name != "service.name" {
		t.Fatalf("fields = %#v", fields)
	}
}

func TestInspectorRequestsOnlyNamedFields(t *testing.T) {
	var requested string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/_cat/indices/traces-*" {
			_, _ = w.Write([]byte(`[{"index":"traces-1","creation.date":"1"}]`))
			return
		}
		requested = r.URL.Query().Get("fields")
		_, _ = w.Write([]byte(`{"fields":{"startTimeMillis":{"long":{"searchable":true,"aggregatable":true}}}}`))
	}))
	defer server.Close()
	client, err := opensearch.NewClient(opensearch.Config{Addresses: []string{server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	inspector, err := New(client, Options{})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := inspector.Fields(context.Background(), FieldRequest{
		Target: Target{Name: "traces-*", Kind: "pattern"},
		Names:  []string{"startTimeMillis"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if requested != "startTimeMillis" {
		t.Fatalf("field_caps fields = %q, want startTimeMillis", requested)
	}
	if len(catalog.Fields) != 1 || catalog.Fields[0].Name != "startTimeMillis" || catalog.Fields[0].Types[0] != "long" {
		t.Fatalf("catalog = %#v", catalog)
	}
}

func TestInspectorCarriesNamedFieldMappingFormat(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/_cat/indices/traces-*":
			_, _ = w.Write([]byte(`[{"index":"traces-2026","creation.date":"1"}]`))
		case "/traces-2026/_field_caps":
			_, _ = w.Write([]byte(`{"fields":{"startTimeMillis":{"date":{"searchable":true,"aggregatable":true}}}}`))
		case "/traces-2026/_mapping/field/startTimeMillis":
			if r.URL.Query().Get("include_defaults") != "true" {
				t.Errorf("include_defaults = %q, want true", r.URL.Query().Get("include_defaults"))
			}
			_, _ = w.Write([]byte(`{"traces-2026":{"mappings":{"startTimeMillis":{"full_name":"startTimeMillis","mapping":{"startTimeMillis":{"type":"date","format":"epoch_millis"}}}}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := opensearch.NewClient(opensearch.Config{Addresses: []string{server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	inspector, err := New(client, Options{})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := inspector.Fields(context.Background(), FieldRequest{
		Target: Target{Name: "traces-*", Kind: "pattern"}, Names: []string{"startTimeMillis"}, IncludeFormats: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Fields) != 1 || catalog.Fields[0].Format != "epoch_millis" || catalog.Fields[0].FormatConflicting {
		t.Fatalf("catalog = %#v", catalog)
	}
}

// A field name is part of the mapping request's URL path, and Kubernetes
// annotations put a slash in one.
func TestInspectorReadsFormatOfFieldNamesUnsafeInAPath(t *testing.T) {
	const slashed, percent = "annotations.kubectl_kubernetes_io/restartedAt", "used%"
	for _, prefix := range []string{"", "/proxy"} {
		t.Run("base path "+prefix, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case prefix + "/_cat/indices/logs-*":
					_, _ = w.Write([]byte(`[{"index":"logs-1","creation.date":"1"}]`))
				case prefix + "/logs-1/_field_caps":
					_, _ = w.Write([]byte(`{"fields":{"` + slashed + `":{"date":{}},"` + percent + `":{"date":{}}}}`))
				case prefix + "/logs-1/_mapping/field/annotations.kubectl_kubernetes_io*restartedAt,used*":
					_, _ = w.Write([]byte(`{"logs-1":{"mappings":{
						"` + slashed + `":{"full_name":"` + slashed + `","mapping":{"restartedAt":{"type":"date","format":"epoch_millis"}}},
						"` + percent + `":{"full_name":"` + percent + `","mapping":{"` + percent + `":{"type":"date","format":"epoch_second"}}},
						"used_at":{"full_name":"used_at","mapping":{"used_at":{"type":"date","format":"basic_date"}}}}}}`))
				default:
					http.Error(w, "no handler found for uri ["+r.URL.Path+"]", http.StatusBadRequest)
				}
			}))
			defer server.Close()
			client, err := opensearch.NewClient(opensearch.Config{Addresses: []string{server.URL + prefix}})
			if err != nil {
				t.Fatal(err)
			}
			inspector, err := New(client, Options{})
			if err != nil {
				t.Fatal(err)
			}
			catalog, err := inspector.Fields(context.Background(), FieldRequest{
				Target: Target{Name: "logs-*", Kind: "pattern"}, Names: []string{slashed, percent}, IncludeFormats: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(catalog.Fields) != 2 || catalog.Fields[0].Format != "epoch_millis" || catalog.Fields[1].Format != "epoch_second" {
				t.Fatalf("catalog = %#v", catalog)
			}
		})
	}
}

// The mapping is the only thing that tells a nested tag list apart from a plain
// array of objects: their leaves are reported identically, and a selection that
// reads one as the other either matches nothing or matches the wrong documents.
func TestInspectorCarriesContainerToLeaves(t *testing.T) {
	const caps = `{"fields":{
		"tags":{"nested":{"searchable":false,"aggregatable":false}},
		"tags.key":{"keyword":{"searchable":true,"aggregatable":true}},
		"tags.value":{"keyword":{"searchable":true,"aggregatable":true}},
		"otel":{"object":{"searchable":false,"aggregatable":false}},
		"otel.key":{"keyword":{"searchable":true,"aggregatable":true}},
		"labels":{"object":{"searchable":false,"aggregatable":false}},
		"labels.app":{"text":{"searchable":true,"aggregatable":false}},
		"labels.app.keyword":{"keyword":{"searchable":true,"aggregatable":true}},
		"attrs":{"flat_object":{"searchable":true,"aggregatable":false}},
		"spans":{"nested":{"searchable":false,"aggregatable":false}},
		"spans.process":{"object":{"searchable":false,"aggregatable":false}},
		"spans.process.name":{"keyword":{"searchable":true,"aggregatable":true}},
		"mixed":{"object":{"searchable":false,"aggregatable":false},"nested":{"searchable":false,"aggregatable":false}},
		"mixed.key":{"keyword":{"searchable":true,"aggregatable":true}},
		"message":{"text":{"searchable":true,"aggregatable":false}}
	}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/logs/_field_caps" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(caps))
	}))
	defer server.Close()
	client, err := opensearch.NewClient(opensearch.Config{Addresses: []string{server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	inspector, err := New(client, Options{})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := inspector.Fields(context.Background(), FieldRequest{Target: Target{Name: "logs", Kind: "index"}})
	if err != nil {
		t.Fatal(err)
	}
	byName := make(map[string]Field, len(catalog.Fields))
	for _, field := range catalog.Fields {
		byName[field.Name] = field
	}

	for name, want := range map[string]Field{
		"tags.key":           {Container: "tags", ContainerType: ContainerNested},
		"otel.key":           {Container: "otel", ContainerType: ContainerObject},
		"labels.app":         {Container: "labels", ContainerType: ContainerObject},
		"labels.app.keyword": {Container: "labels", ContainerType: ContainerObject},
		"spans.process.name": {Container: "spans.process", ContainerType: ContainerObject},
		"mixed.key":          {Container: "", ContainerType: ""},
		"message":            {Container: "", ContainerType: ""},
		"attrs":              {Container: "", ContainerType: ""},
	} {
		got := byName[name]
		if got.Container != want.Container || got.ContainerType != want.ContainerType {
			t.Errorf("%s: container = %q/%q, want %q/%q",
				name, got.Container, got.ContainerType, want.Container, want.ContainerType)
		}
	}
	if !byName["tags.key"].Nested() || byName["otel.key"].Nested() {
		t.Errorf("only a leaf under a nested mapping is nested: %#v %#v", byName["tags.key"], byName["otel.key"])
	}
}

func TestInspectorRejectsInvalidTarget(t *testing.T) {
	client, _ := opensearch.NewClient(opensearch.Config{Addresses: []string{"http://127.0.0.1:1"}})
	inspector, _ := New(client, Options{})
	if _, err := inspector.Fields(context.Background(), FieldRequest{Target: Target{Name: "*", Kind: "wildcard"}}); err == nil {
		t.Fatal("invalid target must fail before making a request")
	}
}
