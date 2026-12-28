package cloudflare

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// Database is a D1 database.
type Database struct {
	ID   string `json:"uuid"`
	Name string `json:"name"`
}

// FindDatabase is the D1 database of a name, or nil.
func (c *Client) FindDatabase(ctx context.Context, name string) (*Database, error) {
	return find(ctx, c, c.account+"/d1/database", url.Values{"name": {name}}, func(d Database) bool { return d.Name == name })
}

// CreateDatabase creates a D1 database. jurisdiction is where its data must
// stay, such as eu, or empty for anywhere. It cannot be changed later.
func (c *Client) CreateDatabase(ctx context.Context, name, jurisdiction string) (*Database, error) {
	in := map[string]string{"name": name}
	if jurisdiction != "" {
		in["jurisdiction"] = jurisdiction
	}
	var out Database
	if err := c.do(ctx, http.MethodPost, c.account+"/d1/database", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Exec runs SQL in a D1 database, such as a schema. It is not repeated when it
// is unknown whether it ran.
func (c *Client) Exec(ctx context.Context, databaseID, sql string, params ...string) error {
	in := map[string]any{"sql": sql}
	if len(params) > 0 {
		in["params"] = params
	}
	var results []struct {
		Success *bool `json:"success"`
	}
	if err := c.do(ctx, http.MethodPost, c.account+"/d1/database/"+url.PathEscape(databaseID)+"/query", in, &results); err != nil {
		return err
	}
	for i, result := range results {
		if result.Success != nil && !*result.Success {
			return fmt.Errorf("cloudflare: statement %d of the SQL failed", i+1)
		}
	}
	return nil
}

// SecretStore holds the secrets of an account.
type SecretStore struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// FindSecretStore is the store of a name, or nil.
func (c *Client) FindSecretStore(ctx context.Context, name string) (*SecretStore, error) {
	return find(ctx, c, c.account+"/secrets_store/stores", url.Values{"search": {name}}, func(s SecretStore) bool { return s.Name == name })
}

// CreateSecretStore creates a store.
func (c *Client) CreateSecretStore(ctx context.Context, name string) (*SecretStore, error) {
	var out SecretStore
	if err := c.do(ctx, http.MethodPost, c.account+"/secrets_store/stores", map[string]string{"name": name}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Secret is a secret of a store. Its value can be written and never read.
type Secret struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// FindSecret is the secret of a name in a store, or nil.
func (c *Client) FindSecret(ctx context.Context, storeID, name string) (*Secret, error) {
	return find(ctx, c, c.secrets(storeID), url.Values{"search": {name}}, func(s Secret) bool { return s.Name == name })
}

// PutSecret creates a secret that only Workers can use, or gives the one that is
// there a new value. Who can use that one stays as it is.
func (c *Client) PutSecret(ctx context.Context, storeID, name, value string) error {
	there, err := c.FindSecret(ctx, storeID, name)
	if err != nil {
		return err
	}
	if there != nil {
		return c.do(ctx, http.MethodPatch, c.secrets(storeID)+"/"+url.PathEscape(there.ID), map[string]string{"value": value}, nil)
	}
	return c.do(ctx, http.MethodPost, c.secrets(storeID), []map[string]any{{"name": name, "value": value, "scopes": []string{"workers"}}}, nil)
}

// DeleteSecret deletes the secret of a name in a store. It is no error when there
// is none. Cloudflare only accepts the deletion, so FindSecret can still have it for
// a while.
func (c *Client) DeleteSecret(ctx context.Context, storeID, name string) error {
	there, err := c.FindSecret(ctx, storeID, name)
	if err != nil || there == nil {
		return err
	}
	return c.delete(ctx, c.secrets(storeID)+"/"+url.PathEscape(there.ID))
}

func (c *Client) secrets(storeID string) string {
	return c.account + "/secrets_store/stores/" + url.PathEscape(storeID) + "/secrets"
}
