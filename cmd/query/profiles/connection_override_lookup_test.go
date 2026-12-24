package profiles

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/flanksource/clicky/entity"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/profilestore"
	"github.com/google/uuid"
)

// connectionEchoLookup offers the connection it was asked to read as its only
// value, so a test can see which backend a dropdown was filled from.
type connectionEchoLookup struct{ familyLookupMock }

func (connectionEchoLookup) LookupFilterValues(
	_ dbcontext.Context, req query.ProviderRequest, _ query.FilterValueSearch,
) ([]query.FilterOption, *query.Total, error) {
	return []query.FilterOption{{Value: req.Connection}}, &query.Total{Value: 1, Exact: true}, nil
}

func newConnectionLookupTest(t *testing.T) http.Handler {
	t.Helper()
	query.RegisterProvider(connectionEchoLookup{})
	ctx := dbcontext.New().WithConnectionResolver(func(_ dbcontext.Context, reference string) (*models.Connection, error) {
		return map[string]*models.Connection{
			"connection://stored": {ID: uuid.NewSHA1(uuid.Nil, []byte("stored")), Name: "stored", Type: models.ConnectionTypeClickHouse},
			"connection://chosen": {ID: uuid.NewSHA1(uuid.Nil, []byte("chosen")), Name: "chosen", Type: models.ConnectionTypeClickHouse},
			"connection://gavel":  {ID: uuid.NewSHA1(uuid.Nil, []byte("gavel")), Name: "gavel", Type: models.ConnectionTypePostgres},
		}[reference], nil
	})
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	profile := lookupProfile("Spans")
	profile.Provider.Connection = "connection://stored"
	if err := store.Save(context.Background(), profile); err != nil {
		t.Fatalf("Save: %v", err)
	}
	service, err := New(Options{
		Store:      func() (profilestore.Store, error) { return store, nil },
		Context:    func() dbcontext.Context { return ctx },
		DecodeBody: func(_ context.Context, body map[string]any) (map[string]any, error) { return body, nil },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	service.RegisterFamily()
	t.Cleanup(func() { entity.UnregisterDynamicEntityFamily(profileFamilyName) })
	return newExecHandler("/api/v1", ctx, store, newFamilyMux())
}

const spansLookup = "/api/v1/profile/profile-spans?__lookup=filters"

func overrideLookup(reference string) string {
	return spansLookup + "&" + ConnectionParam + "=" + url.QueryEscape(reference)
}

func TestFilterLookupReadsTheChosenConnection(t *testing.T) {
	handler := newConnectionLookupTest(t)
	for target, want := range map[string]string{
		spansLookup:                           "connection://stored",
		overrideLookup("connection://chosen"): "connection://chosen",
		overrideLookup("connection://chosen") + "&__lookup_filter=filter.service&__lookup_q=c": "connection://chosen",
	} {
		offered := optionKeys(requestLookup(t, handler, target)["filter.service"])
		if len(offered) != 1 || offered[0] != want {
			t.Errorf("GET %s offered %v, want values read from %s", target, offered, want)
		}
	}
}

func TestFilterLookupRefusesAConnectionTheProfileCannotUse(t *testing.T) {
	handler := newConnectionLookupTest(t)
	for reference, want := range map[string]struct {
		status int
		code   string
	}{
		"connection://gavel": {http.StatusBadRequest, "connection_type_mismatch"},
		"connection://gone":  {http.StatusNotFound, "connection_not_found"},
	} {
		response := get(handler, overrideLookup(reference), "application/json+clicky")
		if response.Code != want.status || !strings.Contains(response.Body.String(), want.code) {
			t.Errorf("%s answered %d %s, want %d %s", reference, response.Code, response.Body.String(), want.status, want.code)
		}
	}
}
