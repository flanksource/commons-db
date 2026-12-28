package plugin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/connection/crd"
	"github.com/flanksource/commons-db/connection/plugin"
	"github.com/flanksource/commons-db/types"
)

func TestPlugin(t *testing.T) {
	if at := slices.Index(os.Args, "plugin"); at >= 0 {
		if err := plugin.Serve(context.Background(), serving(os.Args[at+1])); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	RegisterFailHandler(Fail)
	RunSpecs(t, "Connection plugins")
}

// install writes connection-<typ> into a new directory: this test binary run
// as the plugin mode names.
func install(typ, mode string) string {
	GinkgoHelper()
	path := filepath.Join(GinkgoT().TempDir(), "connection-"+typ)
	Expect(os.WriteFile(path, []byte("#!/bin/sh\nexec '"+os.Args[0]+"' -test.run='^TestPlugin$' plugin "+mode+"\n"), 0o700)).To(Succeed())
	return path
}

func open(mode string) *plugin.Registry {
	GinkgoHelper()
	registry := plugin.Open(plugin.Options{Host: "test", Binaries: plugin.Discover(plugin.SearchPath{Dirs: filepath.Dir(install("fake", mode))})})
	DeferCleanup(func(ctx SpecContext) { _ = registry.Close(ctx) })
	return registry
}

const fakePassword = "hunter2"

// fake is a plugin with two environments, each with a database beneath it.
type fake struct{ mode string }

// password is one JSON spells another way in mode quoted.
func (f fake) password() string {
	if f.mode == "quoted" {
		return `hunt"er2`
	}
	return fakePassword
}

// full adds the optional parts to fake.
type full struct{ fake }

func serving(mode string) plugin.Provider {
	if mode == "plain" {
		return fake{mode}
	}
	return full{fake{mode}}
}

func (f fake) Info() plugin.Info {
	info := plugin.Info{Type: "fake", Label: "Fake", Icon: "ghost", Version: "1.2.3", Schema: json.RawMessage(`{"type":"object"}`),
		Children: []plugin.ChildType{{Name: "db", Type: "sql_server"}}}
	if f.mode == "misnamed" {
		info.Type = "other"
	}
	return info
}

func entry(name string) plugin.Entry {
	ref := "connection://fake/" + name
	return plugin.Entry{Ref: ref, Name: name, Type: "fake", Properties: map[string]string{"country": name},
		Children: []plugin.Child{{Name: "db", Type: "sql_server", Ref: ref + "/db"}}}
}

func (f fake) List(_ context.Context, request plugin.ListRequest) (plugin.ListResponse, error) {
	if f.mode == "endless" {
		return plugin.ListResponse{Next: "again"}, nil
	}
	if request.Cursor == "" {
		first := entry("kenya")
		switch f.mode {
		case "leaky", "quoted":
			first.Properties["hint"] = "the password is " + f.password()
		case "misplaced":
			first.Children[0].Ref += "?password=" + fakePassword
		}
		return plugin.ListResponse{Items: []plugin.Entry{first}, Next: "2"}, nil
	}
	return plugin.ListResponse{Items: []plugin.Entry{entry("malawi")}}, nil
}

func (f fake) Describe(_ context.Context, reference plugin.Reference) (plugin.Entry, error) {
	if !slices.Contains([]string{"kenya", "malawi"}, reference.Name) {
		return plugin.Entry{}, plugin.Refuse(plugin.ReasonNotFound, "there is no environment %q", reference.Name)
	}
	if reference.Name == "kenya" && slices.Contains([]string{"leaky", "quoted", "misplaced"}, f.mode) {
		listed, err := f.List(context.Background(), plugin.ListRequest{})
		return listed.Items[0], err
	}
	return entry(reference.Name), nil
}

func (f fake) Resolve(ctx context.Context, reference plugin.Reference) (plugin.Resolved, error) {
	switch reference.Name {
	case "sso":
		return plugin.Resolved{}, &plugin.Error{Reason: plugin.ReasonAuthRequired, Message: "the session has expired", Command: "fake login"}
	case "approval":
		return plugin.Resolved{}, &plugin.Error{Reason: plugin.ReasonApprovalRequired, Message: "a person has to approve this", URL: "https://example.com/approve/2"}
	case "away":
		return plugin.Resolved{}, plugin.Refuse(plugin.ReasonUnavailable, "the vault is away")
	case "forbidden":
		return plugin.Resolved{}, plugin.Refuse(plugin.ReasonDenied, "not for you")
	case "key":
		return plugin.Resolved{Connection: crd.ConnectionSpec{Type: "fake", Password: types.EnvVar{ValueStatic: fakePassword}}, Lease: &plugin.Lease{ExpiresAt: time.Now().Add(time.Hour)}}, nil
	case "crash":
		os.Exit(7)
	case "env":
		return plugin.Resolved{Connection: crd.ConnectionSpec{Type: "fake", Properties: map[string]string{
			"named": os.Getenv("FAKE_CONTEXT"), "other": os.Getenv("OTHER_SECRET"), "similar": os.Getenv("FAKERY_SECRET"), "short": os.Getenv("FAKECONTEXT"), "pid": strconv.Itoa(os.Getpid())}}}, nil
	}
	if _, err := f.Describe(ctx, reference); err != nil {
		return plugin.Resolved{}, err
	}
	resolved := plugin.Resolved{Connection: crd.ConnectionSpec{Type: "fake", Properties: map[string]string{"country": reference.Name}},
		UpdatedAt: time.Unix(1_700_000_000, 0).UTC()}
	if reference.Child == "db" {
		resolved.Connection = crd.ConnectionSpec{Type: "sql_server", URL: types.EnvVar{ValueStatic: "sqlserver://db." + reference.Name}, Password: types.EnvVar{ValueStatic: f.password()}}
		resolved.Lease = &plugin.Lease{ID: "lease-" + reference.Name, ExpiresAt: time.Unix(1_800_000_000, 0).UTC()}
	}
	if f.mode == "untyped" {
		resolved.Connection = crd.ConnectionSpec{}
	}
	return resolved, nil
}

func (full) Inject(_ context.Context, reference plugin.Reference, request plugin.InjectRequest) (plugin.Injection, error) {
	injection := plugin.Injection{Env: map[string]string{"FAKE_CONTEXT": reference.Name}}
	if request.Target == plugin.TargetRunner {
		injection.Env["FAKE_CONFIG"] = plugin.DirPlaceholder + "/config"
		injection.Files = []plugin.File{{Path: "config", Content: []byte(fakePassword)}}
	}
	return injection, nil
}

func (f full) Request(_ context.Context, _ plugin.Reference, request plugin.CredentialRequest) (plugin.Resolved, error) {
	if strings.Contains(string(request.Scope), "admin") {
		return plugin.Resolved{}, &plugin.Error{Reason: plugin.ReasonApprovalRequired, Message: "admin needs approval", URL: "https://example.com/approve/1"}
	}
	resolved := plugin.Resolved{Connection: crd.ConnectionSpec{Type: "fake", Password: types.EnvVar{ValueStatic: "short-lived"}}}
	switch f.mode {
	case "unbounded":
	case "unending":
		resolved.Lease = &plugin.Lease{ID: "unending"}
	default:
		resolved.Lease = &plugin.Lease{ID: "minted", ExpiresAt: time.Unix(1_800_000_000+request.TTLSeconds, 0).UTC(), Renewable: true}
	}
	if f.mode == "untyped" {
		resolved.Connection = crd.ConnectionSpec{}
	}
	return resolved, nil
}

func (full) Renew(_ context.Context, id string) (plugin.Lease, error) {
	return plugin.Lease{ID: id, ExpiresAt: time.Unix(1_900_000_000, 0).UTC(), Renewable: true}, nil
}

// Release notes the lease in the file FAKE_RELEASED names.
func (full) Release(_ context.Context, id string) error {
	file, err := os.OpenFile(os.Getenv("FAKE_RELEASED"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(file, id); err != nil {
		return err
	}
	return file.Close()
}
