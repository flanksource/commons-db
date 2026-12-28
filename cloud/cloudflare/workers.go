package cloudflare

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Content types of a Module.
const (
	JavaScriptModule = "application/javascript+module"
	WASM             = "application/wasm"
	Text             = "text/plain"
)

// Module is one file of a Worker.
type Module struct {
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Content     []byte `json:"content_base64"`
}

// Binding gives a Worker's code something by name. Make one with D1Binding,
// SecretBinding, TextBinding or ServiceBinding.
type Binding struct {
	Type       string `json:"type"`
	Name       string `json:"name"`
	DatabaseID string `json:"database_id,omitempty"`
	StoreID    string `json:"store_id,omitempty"`
	SecretName string `json:"secret_name,omitempty"`
	// Text can be there and empty.
	Text    *string `json:"text,omitempty"`
	Service string  `json:"service,omitempty"`
}

// D1Binding gives a Worker a D1 database.
func D1Binding(name, databaseID string) Binding {
	return Binding{Type: "d1", Name: name, DatabaseID: databaseID}
}

// SecretBinding gives a Worker a secret of the Secrets Store.
func SecretBinding(name, storeID, secret string) Binding {
	return Binding{Type: "secrets_store_secret", Name: name, StoreID: storeID, SecretName: secret}
}

// TextBinding gives a Worker a setting, which everybody who can see the Worker
// can read.
func TextBinding(name, text string) Binding {
	return Binding{Type: "plain_text", Name: name, Text: &text}
}

// ServiceBinding lets a Worker call another one.
func ServiceBinding(name, worker string) Binding {
	return Binding{Type: "service", Name: name, Service: worker}
}

// Version is what a Worker runs. It is whole: nothing carries over from the
// version before.
type Version struct {
	MainModule         string    `json:"main_module"`
	Modules            []Module  `json:"modules"`
	CompatibilityDate  string    `json:"compatibility_date"`
	CompatibilityFlags []string  `json:"compatibility_flags,omitempty"`
	Bindings           []Binding `json:"bindings"`
}

func (v Version) validate() error {
	if v.CompatibilityDate == "" {
		return errors.New("cloudflare: a version needs a compatibility date")
	}
	for _, module := range v.Modules {
		if module.Name == v.MainModule && v.MainModule != "" {
			return nil
		}
	}
	return fmt.Errorf("cloudflare: the main module %q is not one of the version's modules", v.MainModule)
}

// Worker is a Worker, which runs nothing until a version is deployed.
type Worker struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// GetWorker reads a Worker by name.
func (c *Client) GetWorker(ctx context.Context, name string) (*Worker, error) {
	var out Worker
	if err := c.do(ctx, http.MethodGet, c.worker(name), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateWorker creates a Worker that has no public address: neither workers.dev
// nor previews. PutDomain gives it one. Cloudflare keeps its logs.
func (c *Client) CreateWorker(ctx context.Context, name string) (*Worker, error) {
	in := map[string]any{"name": name, "subdomain": map[string]bool{"enabled": false, "previews_enabled": false}, "observability": map[string]bool{"enabled": true}}
	var out Worker
	if err := c.do(ctx, http.MethodPost, c.account+"/workers/workers", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UploadVersion uploads a version of a Worker and returns its ID. It gets no
// traffic until DeployVersion.
func (c *Client) UploadVersion(ctx context.Context, worker string, version Version) (string, error) {
	if err := version.validate(); err != nil {
		return "", err
	}
	if version.Bindings == nil {
		version.Bindings = []Binding{}
	}
	var out struct {
		ID string `json:"id"`
	}
	err := c.do(ctx, http.MethodPost, c.worker(worker)+"/versions", version, &out)
	return out.ID, err
}

// DeployVersion sends all of a Worker's traffic to a version.
func (c *Client) DeployVersion(ctx context.Context, worker, versionID string) error {
	in := map[string]any{"strategy": "percentage", "versions": []map[string]any{{"version_id": versionID, "percentage": 100}}}
	return c.do(ctx, http.MethodPost, c.script(worker)+"/deployments", in, nil)
}

// SetSchedules replaces the cron expressions, in UTC, that a Worker runs at.
func (c *Client) SetSchedules(ctx context.Context, worker string, crons ...string) error {
	schedules := make([]map[string]string, len(crons))
	for i, cron := range crons {
		schedules[i] = map[string]string{"cron": cron}
	}
	return c.do(ctx, http.MethodPut, c.script(worker)+"/schedules", schedules, nil)
}

// PutDomain serves a Worker at a hostname of a zone, with DNS and a certificate.
func (c *Client) PutDomain(ctx context.Context, worker, hostname string, zone Zone) error {
	in := map[string]any{"hostname": hostname, "service": worker, "zone_id": zone.ID, "zone_name": zone.Name, "enabled": true, "previews_enabled": false}
	return c.do(ctx, http.MethodPut, c.account+"/workers/domains", in, nil)
}

// DeleteWorker deletes a Worker, with its versions and deployments. It is no
// error when there is none. Cloudflare refuses it while another Worker has a
// ServiceBinding to it: delete that one first.
func (c *Client) DeleteWorker(ctx context.Context, name string) error {
	if name == "" {
		return errors.New("cloudflare: the Worker to delete has no name")
	}
	return c.delete(ctx, c.worker(name))
}

// Domain is a hostname that a Worker is served at.
type Domain struct {
	ID       string `json:"id"`
	Hostname string `json:"hostname"`
	// Worker is the name of the one that it serves.
	Worker   string `json:"service"`
	ZoneID   string `json:"zone_id"`
	ZoneName string `json:"zone_name"`
}

// FindDomain is the domain of a hostname, or nil. PutDomain takes a hostname over
// from another Worker, so look here first.
func (c *Client) FindDomain(ctx context.Context, hostname string) (*Domain, error) {
	var domains []Domain
	// The API has a filter for this list, and no pages.
	if err := c.do(ctx, http.MethodGet, c.account+"/workers/domains?"+url.Values{"hostname": {hostname}}.Encode(), nil, &domains); err != nil {
		return nil, err
	}
	for i := range domains {
		if strings.EqualFold(domains[i].Hostname, hostname) {
			return &domains[i], nil
		}
	}
	return nil, nil
}

// DeleteDomain stops serving a Worker at a domain, by the ID that FindDomain has.
// It is no error when there is none.
func (c *Client) DeleteDomain(ctx context.Context, id string) error {
	if id == "" {
		return errors.New("cloudflare: the domain to delete has no ID")
	}
	return c.delete(ctx, c.account+"/workers/domains/"+url.PathEscape(id))
}

func (c *Client) worker(name string) string {
	return c.account + "/workers/workers/" + url.PathEscape(name)
}

func (c *Client) script(name string) string {
	return c.account + "/workers/scripts/" + url.PathEscape(name)
}
