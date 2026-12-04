package connections

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
)

func TestDiscoverJiraCallsMyselfWithTheStoredCredentials(t *testing.T) {
	const email, token = "dev@example.com", "api-token-value"
	var path, user, password string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		user, password, _ = r.BasicAuth()
		_, _ = w.Write([]byte(`{"accountId":"acct-1","displayName":"Dev One","emailAddress":"dev@example.com"}`))
	}))
	defer server.Close()
	ctx := dbcontext.NewContext(context.Background())

	got := discoverServer(context.Background(), ctx, &models.Connection{
		Type: models.ConnectionTypeJira, URL: server.URL, Username: email, Password: token,
	})
	if got.Status != "available" || got.Product != "Jira" || got.User != "Dev One" || got.Details["site"] != server.URL {
		t.Fatalf("discovery = %#v", got)
	}
	if path != "/rest/api/3/myself" || user != email || password != token {
		t.Fatalf("request = %s as %s:%s", path, user, password)
	}
}

func TestDiscoverJiraReportsARejectedCredentialWithoutLeakingIt(t *testing.T) {
	const token = "api-token-value"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("rejected " + token))
	}))
	defer server.Close()
	ctx := dbcontext.NewContext(context.Background())

	got := discoverServer(context.Background(), ctx, &models.Connection{
		Type: models.ConnectionTypeJira, URL: server.URL, Username: "dev@example.com", Password: token,
	})
	if got.Status != "error" || !strings.Contains(got.Message, "HTTP 401") || strings.Contains(got.Message, token) {
		t.Fatalf("discovery = %#v", got)
	}
}
