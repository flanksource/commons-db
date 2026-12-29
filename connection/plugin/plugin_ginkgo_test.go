package plugin_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/connection/crd"
	"github.com/flanksource/commons-db/connection/plugin"
	"github.com/flanksource/commons-db/connection/plugin/plugintest"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

func setenv(name, value string) {
	GinkgoHelper()
	Expect(os.Setenv(name, value)).To(Succeed())
	DeferCleanup(os.Unsetenv, name)
}

var _ = Describe("discovery", func() {
	program := func(dir, name string, mode os.FileMode) string {
		GinkgoHelper()
		path := filepath.Join(dir, name)
		Expect(os.WriteFile(path, []byte("#!/bin/sh\necho started > \"$0.ran\"\n"), mode)).To(Succeed())
		return path
	}

	It("takes the first of a type, plugin directories before $PATH, and starts none", func() {
		plugins, bin := GinkgoT().TempDir(), GinkgoT().TempDir()
		first, second := program(plugins, "connection-acme", 0o700), program(bin, "connection-acme", 0o700)
		zeta := program(bin, "connection-zeta", 0o700)
		program(bin, "connection-notes", 0o600)
		program(bin, "acme", 0o700)
		Expect(os.Mkdir(filepath.Join(bin, "connection-dir"), 0o700)).To(Succeed())
		Expect(plugin.Discover(plugin.SearchPath{Dirs: plugins, Path: strings.Join([]string{bin, plugins, "/nowhere"}, string(os.PathListSeparator))})).To(Equal([]plugin.Binary{
			{Type: "acme", Path: first, Hidden: []string{second}},
			{Type: "zeta", Path: zeta},
		}))
		Expect(filepath.Glob(filepath.Join(plugins, "*.ran"))).To(BeEmpty())
	})

	It("skips relative directories, so a working directory adds nothing", func() {
		dir := GinkgoT().TempDir()
		program(dir, "connection-acme", 0o700)
		GinkgoT().Chdir(dir)
		list := string(os.PathListSeparator)
		Expect(plugin.Discover(plugin.SearchPath{Dirs: "." + list, Path: "." + list + "./" + list})).To(BeEmpty())
	})

	It("does not call a link to the same program hidden", func() {
		dir, links := GinkgoT().TempDir(), GinkgoT().TempDir()
		path := program(dir, "connection-acme", 0o700)
		Expect(os.Symlink(path, filepath.Join(links, "connection-acme"))).To(Succeed())
		Expect(plugin.Discover(plugin.SearchPath{Dirs: dir, Path: links})).To(Equal([]plugin.Binary{{Type: "acme", Path: path}}))
	})

	DescribeTable("refuses to replace a built-in type", func(name string) {
		dir := GinkgoT().TempDir()
		program(dir, name, 0o700)
		registry := plugin.Open(plugin.Options{Binaries: plugin.Discover(plugin.SearchPath{Dirs: dir})})
		Expect(registry.Types()).To(BeEmpty())
		Expect(registry.Binaries()).To(ConsistOf(HaveField("Problem", ContainSubstring("is built in"))))
	}, Entry(nil, "connection-postgres"), Entry(nil, "connection-sql_server"), Entry(nil, "connection-sql-server"))
})

var _ = Describe("references", func() {
	DescribeTable("parse", func(text string, expected plugin.Reference, ok bool) {
		parsed, parses := plugin.ParseReference(text)
		Expect(parsed).To(Equal(expected))
		Expect(parses).To(Equal(ok))
		if ok {
			Expect(parsed.String()).To(Equal(text))
		}
	},
		Entry(nil, "connection://acme/uat-east", plugin.Reference{Type: "acme", Name: "uat-east"}, true),
		Entry(nil, "connection://acme/uat-east/db", plugin.Reference{Type: "acme", Name: "uat-east", Child: "db"}, true),
		Entry(nil, "connection://mydb", plugin.Reference{}, false),
		Entry(nil, "connection://acme/", plugin.Reference{}, false),
		Entry(nil, "connection://acme/a/b/c", plugin.Reference{}, false),
		Entry(nil, "uat-east", plugin.Reference{}, false),
	)
})

var _ = Describe("a registry", func() {
	It("describes the type, and reads every page of its list", func(ctx SpecContext) {
		registry := open("ok")
		info, err := registry.Info(ctx, "fake")
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Capabilities).To(Equal([]plugin.Capability{plugin.CapabilityInject, plugin.CapabilityTemporary, plugin.CapabilityLease, plugin.CapabilitySignIn}))
		Expect(info.Version).To(Equal("1.2.3"))
		Expect(registry.List(ctx, "fake", plugin.ListRequest{})).To(Equal([]plugin.Entry{entry("kenya"), entry("malawi")}))
	})

	It("gives up on a list that never ends", func(ctx SpecContext) {
		_, err := open("endless").List(ctx, "fake", plugin.ListRequest{})
		Expect(err).To(MatchError(ContainSubstring("more than 1000 pages")))
	})

	It("resolves a child as a connection whose name spells its reference", func(ctx SpecContext) {
		setenv("FAKE_RELEASED", filepath.Join(GinkgoT().TempDir(), "released"))
		resolve := open("ok").Attach(dbcontext.NewContext(ctx)).ConnectionResolver()
		connection, err := resolve(dbcontext.NewContext(ctx), "connection://fake/kenya/db")
		Expect(err).NotTo(HaveOccurred())
		Expect(*connection).To(And(
			HaveField("Type", "sql_server"), HaveField("Namespace", "fake"), HaveField("Name", "kenya/db"),
			HaveField("URL", "sqlserver://db.kenya"), HaveField("Password", fakePassword), HaveField("ReadOnly", true),
			HaveField("ExpiresAt", HaveValue(Equal(time.Unix(1_800_000_000, 0).UTC())))))
		other, err := resolve(dbcontext.NewContext(ctx), "connection://fake/malawi/db")
		Expect(err).NotTo(HaveOccurred())
		Expect(other.ID).NotTo(Equal(connection.ID), "what is cached about one must not answer for the other")
	})

	It("passes other references on, and refuses one that is also stored", func(ctx SpecContext) {
		stored := map[string]*models.Connection{
			"connection://default/pg":    {Name: "pg", Namespace: "default"},
			"connection://fake/kenya":    {Name: "kenya"},
			"connection://fake/malawi":   {Name: "malawi", Namespace: "fake", Source: "file:///malawi.yaml"},
			"connection://fake/kenya/db": {Name: "db"},
		}
		base := dbcontext.NewContext(ctx).WithConnectionResolver(func(_ dbcontext.Context, reference string) (*models.Connection, error) { return stored[reference], nil })
		resolve := open("ok").Attach(base).ConnectionResolver()
		Expect(resolve(base, "connection://default/pg")).To(HaveField("Name", "pg"))
		Expect(resolve(base, "connection://default/none")).To(BeNil())
		Expect(resolve(base, "connection://fake/kenya")).To(HaveField("Source", "plugin://connection-fake"), "a stored connection that only shares its name")
		_, err := resolve(base, "connection://fake/malawi")
		Expect(err).To(MatchError(And(ContainSubstring("file:///malawi.yaml"), ContainSubstring("connection-fake"))))
	})

	It("passes on why the plugin refused", func(ctx SpecContext) {
		registry := open("ok")
		_, err := registry.Resolve(ctx, plugin.Reference{Type: "fake", Name: "sso"})
		Expect(plugin.ReasonOf(err)).To(Equal(plugin.ReasonAuthRequired))
		Expect(err).To(MatchError("the session has expired; run: fake login"))
		_, err = registry.Resolve(ctx, plugin.Reference{Type: "fake", Name: "nowhere"})
		Expect(plugin.ReasonOf(err)).To(Equal(plugin.ReasonNotFound))
		_, _, err = registry.Request(ctx, plugin.CredentialRequest{Ref: "connection://fake/kenya", Scope: json.RawMessage(`{"role":"admin"}`)})
		Expect(err).To(MatchError(ContainSubstring("https://example.com/approve/1")))
	})

	It("gives another connection its credential, and why it refused that", func(ctx SpecContext) {
		attached := open("ok").Attach(dbcontext.NewContext(ctx))
		using := func(name string) (*connection.HTTPConnection, error) {
			resource := &crd.Connection{ObjectMeta: metav1.ObjectMeta{Name: "billing"}, Spec: crd.ConnectionSpec{HTTP: &crd.ConnectionHTTP{URL: "https://billing.example.com"}}}
			reference := "connection://fake/" + name
			resource.Spec.HTTP.Bearer.ValueFrom = &types.EnvVarSource{Connection: &reference}
			model, err := crd.ToModel(resource)
			Expect(err).NotTo(HaveOccurred())
			ctx := attached.WithConnectionResolver(func(ctx dbcontext.Context, reference string) (*models.Connection, error) {
				if reference == "connection://billing" {
					return &model, nil
				}
				return attached.ConnectionResolver()(ctx, reference)
			})
			return (&connection.HTTPConnection{ConnectionName: "connection://billing"}).Hydrate(ctx, "")
		}
		hydrated, err := using("key")
		Expect(err).NotTo(HaveOccurred())
		Expect(hydrated.Bearer.ValueStatic).To(Equal(fakePassword))
		for name, reason := range map[string]plugin.Reason{"approval": plugin.ReasonApprovalRequired, "away": plugin.ReasonUnavailable, "forbidden": plugin.ReasonDenied, "nowhere": plugin.ReasonNotFound} {
			_, err := using(name)
			Expect(plugin.ReasonOf(err)).To(Equal(reason), name)
			Expect(err).To(MatchError(ContainSubstring("the credential of connection://fake/" + name)))
		}
		_, err = using("approval")
		var refused *plugin.Error
		Expect(errors.As(err, &refused)).To(BeTrue())
		Expect(refused.URL).To(Equal("https://example.com/approve/2"))
	})

	It("restarts a plugin that died, and gives it no one else's credentials", func(ctx SpecContext) {
		setenv("FAKE_CONTEXT", "kenya")
		setenv("OTHER_SECRET", "secret")
		setenv("FAKERY_SECRET", "secret")
		setenv("FAKECONTEXT", "short")
		registry := open("ok")
		before, err := registry.Resolve(ctx, plugin.Reference{Type: "fake", Name: "env"})
		Expect(err).NotTo(HaveOccurred())
		Expect(before.Properties).To(And(HaveKeyWithValue("named", "kenya"), HaveKeyWithValue("short", "short"), HaveKeyWithValue("other", ""), HaveKeyWithValue("similar", "")))
		_, err = registry.Resolve(ctx, plugin.Reference{Type: "fake", Name: "crash"})
		Expect(err).To(MatchError(ContainSubstring("exit status 7")))
		after, err := registry.Resolve(ctx, plugin.Reference{Type: "fake", Name: "env"})
		Expect(err).NotTo(HaveOccurred())
		Expect(after.Properties["pid"]).NotTo(Equal(before.Properties["pid"]))
	})

	It("injects, mints, renews, and releases what is left when it closes", func(ctx SpecContext) {
		released := filepath.Join(GinkgoT().TempDir(), "released")
		setenv("FAKE_RELEASED", released)
		registry := open("ok")
		injection, err := registry.Inject(ctx, plugin.InjectRequest{Ref: "connection://fake/kenya", Mode: plugin.ModeDirect, Target: plugin.TargetRunner})
		Expect(err).NotTo(HaveOccurred())
		Expect(injection).To(Equal(plugin.Injection{Env: map[string]string{"FAKE_CONTEXT": "kenya", "FAKE_CONFIG": "${CONNECTION_DIR}/config"},
			Files: []plugin.File{{Path: "config", Content: []byte(fakePassword)}}}))
		connection, lease, err := registry.Request(ctx, plugin.CredentialRequest{Ref: "connection://fake/kenya", TTLSeconds: 60})
		Expect(err).NotTo(HaveOccurred())
		Expect(connection.Password).To(Equal("short-lived"))
		Expect(lease.ExpiresAt).To(Equal(time.Unix(1_800_000_060, 0).UTC()))
		Expect(registry.Renew(ctx, "fake", lease.ID)).To(HaveField("ExpiresAt", time.Unix(1_900_000_000, 0).UTC()))
		_, err = registry.Resolve(ctx, plugin.Reference{Type: "fake", Name: "kenya", Child: "db"})
		Expect(err).NotTo(HaveOccurred())
		Expect(registry.Release(ctx, "fake", lease.ID)).To(Succeed())
		Expect(registry.Close(ctx)).To(Succeed())
		Expect(os.ReadFile(released)).To(BeEquivalentTo("minted\nlease-kenya\n"))
	})

	It("refuses what the plugin does not support, or grants without an end", func(ctx SpecContext) {
		_, err := open("plain").Inject(ctx, plugin.InjectRequest{Ref: "connection://fake/kenya"})
		Expect(plugin.ReasonOf(err)).To(Equal(plugin.ReasonUnsupported))
		Expect(err).To(MatchError(ContainSubstring(`do not support "inject" (they support: none)`)))
		_, _, err = open("unbounded").Request(ctx, plugin.CredentialRequest{Ref: "connection://fake/kenya"})
		Expect(err).To(MatchError(ContainSubstring("has no expiry")))
	})

	It("releases a credential it refuses for having no end", func(ctx SpecContext) {
		released := filepath.Join(GinkgoT().TempDir(), "released")
		setenv("FAKE_RELEASED", released)
		_, _, err := open("unending").Request(ctx, plugin.CredentialRequest{Ref: "connection://fake/kenya"})
		Expect(err).To(MatchError(ContainSubstring("has no expiry")))
		Expect(os.ReadFile(released)).To(BeEquivalentTo("unending\n"))
	})

	It("releases a credential that is no connection", func(ctx SpecContext) {
		released := filepath.Join(GinkgoT().TempDir(), "released")
		setenv("FAKE_RELEASED", released)
		registry := open("untyped")
		_, lease, err := registry.Request(ctx, plugin.CredentialRequest{Ref: "connection://fake/kenya"})
		Expect(err).To(HaveOccurred())
		Expect(lease).To(BeNil())
		_, err = registry.Resolve(ctx, plugin.Reference{Type: "fake", Name: "kenya", Child: "db"})
		Expect(err).To(HaveOccurred())
		Expect(os.ReadFile(released)).To(BeEquivalentTo("minted\nlease-kenya\n"))
	})

	It("gives up on a plugin that stops reading, and starts it again", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		path := filepath.Join(dir, "connection-fake")
		Expect(os.WriteFile(path, []byte("#!/bin/sh\nif [ -e '"+dir+"/ran' ]; then exec '"+install("fake", "ok")+"'; fi\ntouch '"+dir+"/ran'\nread line\n"+
			"echo '{\"id\":1,\"result\":{\"protocol\":\"flanksource.connections/v1\",\"type\":\"fake\"}}'\nexec sleep 60\n"), 0o700)).To(Succeed())
		registry := plugin.Open(plugin.Options{Binaries: []plugin.Binary{{Type: "fake", Path: path}}, Timeout: time.Second})
		DeferCleanup(func(ctx SpecContext) { _ = registry.Close(ctx) })
		moreThanAPipeHolds := plugin.ListRequest{Text: strings.Repeat("x", 1<<20)}
		start := time.Now()
		_, err := registry.List(ctx, "fake", moreThanAPipeHolds)
		Expect(err).To(And(MatchError(context.DeadlineExceeded), MatchError(ContainSubstring(path))))
		short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		_, err = registry.List(short, "fake", plugin.ListRequest{})
		Expect(err).To(MatchError(context.DeadlineExceeded))
		Expect(time.Since(start)).To(BeNumerically("<", 3*time.Second))
		Eventually(ctx, func() (plugin.Entry, error) {
			return registry.Describe(ctx, plugin.Reference{Type: "fake", Name: "kenya"})
		}).WithTimeout(20 * time.Second).Should(HaveField("Name", "kenya"))
	}, SpecTimeout(40*time.Second))

	It("grants nothing once closed, when no one would release it", func(ctx SpecContext) {
		registry := open("ok")
		Expect(registry.Close(ctx)).To(Succeed())
		_, err := registry.Resolve(ctx, plugin.Reference{Type: "fake", Name: "kenya"})
		Expect(err).To(MatchError(ContainSubstring("have been stopped")))
		_, _, err = registry.Request(ctx, plugin.CredentialRequest{Ref: "connection://fake/kenya"})
		Expect(err).To(MatchError(ContainSubstring("have been stopped")))
	})

	It("refuses a plugin of another type or version", func(ctx SpecContext) {
		_, err := open("misnamed").Info(ctx, "fake")
		Expect(err).To(MatchError(And(ContainSubstring(`adds connection type "fake"`), ContainSubstring(`it says "other"`))))
		path := filepath.Join(GinkgoT().TempDir(), "connection-fake")
		Expect(os.WriteFile(path, []byte("#!/bin/sh\nread line\necho '{\"id\":1,\"result\":{\"protocol\":\"flanksource.connections/v2\",\"type\":\"fake\"}}'\n"), 0o700)).To(Succeed())
		newer := plugin.Open(plugin.Options{Binaries: []plugin.Binary{{Type: "fake", Path: path}}})
		_, err = newer.Info(ctx, "fake")
		Expect(err).To(MatchError(And(ContainSubstring("flanksource.connections/v2"), ContainSubstring("flanksource.connections/v1"))))
	})

	It("names the executable it looked for", func(ctx SpecContext) {
		var off *plugin.Registry
		Expect(off.Missing("connection://acme/uat-east")).To(MatchError(ContainSubstring("no connection-acme executable in CONNECTION_PLUGINS_DIR or $PATH")))
		Expect(open("ok").Missing("connection://fake/kenya")).To(Succeed())
		_, err := off.Info(ctx, "acme")
		Expect(err).To(MatchError(ContainSubstring("connection-acme")))
		Expect(off.Attach(dbcontext.NewContext(ctx)).ConnectionResolver()).To(BeNil())
		Expect(off.Close(ctx)).To(Succeed())
	})
})

var _ = Describe("the conformance check", func() {
	check := func(ctx context.Context, mode string) error {
		return plugintest.Check(ctx, plugintest.Options{Binary: plugin.Binary{Type: "fake", Path: install("fake", mode)}})
	}
	It("passes a plugin that keeps the protocol", func(ctx SpecContext) {
		setenv("FAKE_RELEASED", filepath.Join(GinkgoT().TempDir(), "released"))
		Expect(check(ctx, "ok")).To(Succeed())
	})
	DescribeTable("catches one that lists a credential, without repeating it", func(ctx SpecContext, mode, expected string) {
		setenv("FAKE_RELEASED", filepath.Join(GinkgoT().TempDir(), "released"))
		Expect(check(ctx, mode)).To(MatchError(And(ContainSubstring(expected), ContainSubstring("holds a credential"), Not(ContainSubstring(fake{mode}.password())))))
	},
		Entry("in a property", "leaky", "entry 0"),
		Entry("that JSON escapes", "quoted", "entry 0"),
		Entry("in a child's reference", "misplaced", "child 0 of entry 0"),
	)
})
