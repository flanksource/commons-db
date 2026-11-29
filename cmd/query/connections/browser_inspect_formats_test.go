package connections

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	dbcontext "github.com/flanksource/commons-db/context"
	sqlite "github.com/flanksource/commons-db/internal/gormsqlite"
	"github.com/flanksource/commons-db/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// The time-field row of the query builder reports what a native date stores,
// and only the mapping knows: `_field_caps` answers "date" for a field that
// holds epoch milliseconds and for one that holds ISO strings alike.
func TestConnectionBrowserInspectionCarriesDateFieldFormats(t *testing.T) {
	var mappingFields []string
	openSearch := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/":
			w.WriteHeader(http.StatusOK)
		case "/_resolve/index/*":
			_, _ = w.Write([]byte(`{"indices":[{"name":"spans-1","aliases":[],"attributes":[]}],"aliases":[],"data_streams":[]}`))
		case "/spans-1/_field_caps":
			_, _ = w.Write([]byte(`{"fields":{
				"startTimeMillis":{"date":{"searchable":true,"aggregatable":true}},
				"@timestamp":{"date":{"searchable":true,"aggregatable":true}},
				"duration":{"long":{"searchable":true,"aggregatable":true}},
				"service":{"keyword":{"searchable":true,"aggregatable":true}}
			}}`))
		case "/spans-1/_mapping/field/@timestamp,startTimeMillis", "/spans-1/_mapping/field/startTimeMillis,@timestamp":
			mappingFields = append(mappingFields, r.URL.Path)
			_, _ = w.Write([]byte(`{"spans-1":{"mappings":{
				"startTimeMillis":{"full_name":"startTimeMillis","mapping":{"startTimeMillis":{"type":"date","format":"epoch_millis"}}},
				"@timestamp":{"full_name":"@timestamp","mapping":{"@timestamp":{"type":"date","format":"strict_date_optional_time||epoch_millis"}}}
			}}}`))
		default:
			http.Error(w, "unexpected path: "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer openSearch.Close()

	gdb, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := gdb.Exec(`CREATE TABLE connections (
        id TEXT PRIMARY KEY, name TEXT, namespace TEXT, source TEXT, type TEXT,
        url TEXT, username TEXT, password TEXT, properties TEXT, secrets TEXT, certificate TEXT,
        insecure_tls NUMERIC, created_at DATETIME, updated_at DATETIME, created_by TEXT
    )`).Error; err != nil {
		t.Fatal(err)
	}
	conn := models.Connection{ID: uuid.New(), Name: "spans", Type: models.ConnectionTypeOpenSearch, URL: openSearch.URL, InsecureTLS: true}
	if err := gdb.Create(&conn).Error; err != nil {
		t.Fatal(err)
	}
	ctx := dbcontext.NewContext(context.Background()).WithDB(gdb, nil)
	handler := newConnectionBrowserHandler("/api/v1", ctx, http.NotFoundHandler())

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/connection/"+conn.ID.String()+"/browser/inspect?target=spans-1&targetKind=index", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("inspection status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var inspection browserInspection
	if err := json.Unmarshal(recorder.Body.Bytes(), &inspection); err != nil {
		t.Fatal(err)
	}
	if inspection.Selected == nil {
		t.Fatalf("inspection has no selected target: %s", recorder.Body.String())
	}

	got := map[string]string{}
	for _, field := range inspection.Selected.Fields {
		got[field.Name] = field.Format
	}
	want := map[string]string{
		"startTimeMillis": "epoch_millis",
		"@timestamp":      "strict_date_optional_time||epoch_millis",
		"duration":        "",
		"service":         "",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("field formats = %#v, want %#v (mapping requests: %v)", got, want, mappingFields)
	}
	if len(mappingFields) != 1 {
		t.Fatalf("mapping was read %d times for the date fields, want once: %v", len(mappingFields), mappingFields)
	}
}
