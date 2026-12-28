package inject_test

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/connection/crd"
	"github.com/flanksource/commons-db/connection/inject"
	"github.com/flanksource/commons-db/connection/plugin"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

func TestInject(t *testing.T) {
	if slices.Contains(os.Args, "plugin") {
		if err := plugin.Serve(context.Background(), acme{}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	RegisterFailHandler(Fail)
	RunSpecs(t, "Connection injection")
}

// acme is a plugin whose connections need a config file; "escape" sends one
// outside its directory.
type acme struct{}

func (acme) Info() plugin.Info { return plugin.Info{Type: "acme", Label: "Acme"} }

func (acme) List(context.Context, plugin.ListRequest) (plugin.ListResponse, error) {
	return plugin.ListResponse{}, nil
}

func (acme) Describe(context.Context, plugin.Reference) (plugin.Entry, error) {
	return plugin.Entry{}, nil
}

func (acme) Resolve(_ context.Context, reference plugin.Reference) (plugin.Resolved, error) {
	if reference.Name == "web" {
		return plugin.Resolved{Connection: crd.ConnectionSpec{Type: "http", URL: types.EnvVar{ValueStatic: "https://web.example.com"}, Properties: map[string]string{"bearer": "acme-token"}}}, nil
	}
	return plugin.Resolved{Connection: crd.ConnectionSpec{Type: "sql_server", URL: types.EnvVar{ValueStatic: "sqlserver://" + reference.Name}}}, nil
}

func (acme) Inject(_ context.Context, reference plugin.Reference, request plugin.InjectRequest) (plugin.Injection, error) {
	path := "config/context.yaml"
	if reference.Name == "escape" {
		path = "../context.yaml"
	}
	return plugin.Injection{Env: map[string]string{"ACME_CONTEXT": reference.Name, "ACME_CONFIG": plugin.DirPlaceholder + "/config", "ACME_TOKEN": "acme-token"},
		Sensitive: []string{"ACME_TOKEN"},
		Files:     []plugin.File{{Path: path, Content: []byte(request.Target)}}}, nil
}

const kubeconfig = `{apiVersion: v1, kind: Config, current-context: a, contexts: [{name: a, context: {cluster: c, user: u}}],
clusters: [{name: c, cluster: {server: "https://k8s.example.com"}}], users: [{name: u, user: {token: k8s-token}}]}`

var stored = map[string]models.Connection{
	"cluster": {Type: "kubernetes", Certificate: kubeconfig},
	"other":   {Type: "kubernetes", Certificate: kubeconfig},
	"aws":     {Type: "aws", Username: "AKIAEXAMPLE", Password: "aws-secret", Properties: types.JSONStringMap{"region": "eu-west-1"}},
	"search":  {Type: "opensearch", URL: "https://search.example.com:9200", Username: "reader", Password: "search-secret", Properties: types.JSONStringMap{"urls": "https://a.example.com:9200,https://b.example.com:9200"}},
	"mssql":   {Type: "sql_server", URL: "sqlserver://db.example.com:1433?database=acme", Username: "sa", Password: "p@ss word"},
	"pg":      {Type: "postgres", URL: "postgres://app:p%40ss@pg.example.com:5433/acme?sslmode=require"},
	"hub":     {Type: "http", URL: "https://hub.example.com/api", Properties: types.JSONStringMap{"bearer": "hub-token"}},
	"plain":   {Type: "http", URL: "http://hub.example.com", Username: "u", Password: "p"},
	"app":     {Type: "github", Certificate: "a key"},
	"billing": {Type: "http", URL: "https://billing.example.com/api", Properties: types.JSONStringMap{"headers": `[{"name":"x-billing-key","valueFrom":{"connection":"connection://hub"}}]`}},
	"two":     {Type: "http", URL: "https://billing.example.com", Properties: types.JSONStringMap{"headers": `[{"name":"X-Key","value":"a"},{"name":"X-Tenant","value":"b"}]`}},
	"beside":  {Type: "http", URL: "https://billing.example.com", Properties: types.JSONStringMap{"bearer": "a", "headers": `[{"name":"X-Tenant","value":"b"}]`}},
}

var _ = Describe("injecting connections", func() {
	var dir string
	var ctx dbcontext.Context

	BeforeEach(func(spec SpecContext) {
		dir = GinkgoT().TempDir()
		ctx = dbcontext.NewContext(context.WithoutCancel(spec)).WithConnectionResolver(func(_ dbcontext.Context, reference string) (*models.Connection, error) {
			connection, ok := stored[filepath.Base(reference)]
			if !ok {
				return nil, nil
			}
			connection.Name = filepath.Base(reference)
			return &connection, nil
		})
	})

	plugins := func() *plugin.Registry {
		path := filepath.Join(GinkgoT().TempDir(), "connection-acme")
		Expect(os.WriteFile(path, []byte("#!/bin/sh\nexec '"+os.Args[0]+"' -test.run='^TestInject$' plugin\n"), 0o700)).To(Succeed())
		registry := plugin.Open(plugin.Options{Binaries: []plugin.Binary{{Type: "acme", Path: path}}})
		DeferCleanup(func(spec SpecContext) { _ = registry.Close(spec) })
		return registry
	}
	use := func(name string) inject.Use { return inject.Use{Reference: "connection://" + name} }
	files := func() []string {
		GinkgoHelper()
		var found []string
		Expect(filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			info, err := entry.Info()
			found = append(found, info.Mode().String())
			return err
		})).To(Succeed())
		return found
	}

	It("gives each type the variables its own client reads, and removes its files", func() {
		result, err := inject.Prepare(ctx, inject.Options{Dir: dir, BaseEnv: []string{"PATH=/bin"}}, []inject.Use{use("cluster"), use("aws"), use("search"), use("mssql")})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Env).To(And(
			HaveKeyWithValue("SQLCMDSERVER", "db.example.com,1433"), HaveKeyWithValue("SQLCMDDBNAME", "acme"),
			HaveKeyWithValue("SQLCMDUSER", "sa"), HaveKeyWithValue("SQLCMDPASSWORD", "p@ss word"),
			HaveKeyWithValue("AWS_DEFAULT_REGION", "eu-west-1"),
			HaveKeyWithValue("OPENSEARCH_URLS", `["https://a.example.com:9200","https://b.example.com:9200"]`),
			HaveKeyWithValue("OPENSEARCH_USERNAME", "reader"), Not(HaveKey("PATH")),
		))
		Expect(result.PathVars).To(Equal([]string{"AWS_SHARED_CREDENTIALS_FILE", "KUBECONFIG"}))
		Expect(os.ReadFile(result.Env["KUBECONFIG"])).To(ContainSubstring("k8s-token"))
		Expect(files()).To(Equal([]string{"-rw-------", "-rw-------"}))
		Expect(result.Sensitive).To(ConsistOf("search-secret", "p@ss word"))
		Expect(result.Cleanup()).To(Succeed())
		Expect(files()).To(BeEmpty())
		Expect(result.Cleanup()).To(Succeed(), "twice")
	})

	It("spells a postgres login as a URL and as libpq reads it", func() {
		result, err := inject.Prepare(ctx, inject.Options{Dir: dir}, []inject.Use{use("pg")})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Env).To(Equal(map[string]string{"DATABASE_URL": "postgres://app:p%40ss@pg.example.com:5433/acme?sslmode=require",
			"PGHOST": "pg.example.com", "PGPORT": "5433", "PGDATABASE": "acme", "PGUSER": "app", "PGPASSWORD": "p@ss", "PGSSLMODE": "require"}))
		Expect(result.Sensitive).To(ConsistOf("p@ss", "p%40ss"), "as either variable spells it")
	})

	It("keeps the TLS mode and other options of a keyword DSN", func() {
		stored["keywords"] = models.Connection{Type: "postgres", URL: `host=pg.example.com port = 5433 dbname=acme user=app password='p ss' sslmode=verify-full application_name='acme\'s app' connect_timeout=5`}
		DeferCleanup(func() { delete(stored, "keywords") })
		result, err := inject.Prepare(ctx, inject.Options{Dir: dir}, []inject.Use{use("keywords")})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Env).To(Equal(map[string]string{"DATABASE_URL": "postgres://app:p%20ss@pg.example.com:5433/acme?application_name=acme%27s+app&connect_timeout=5&sslmode=verify-full",
			"PGHOST": "pg.example.com", "PGPORT": "5433", "PGDATABASE": "acme", "PGUSER": "app", "PGPASSWORD": "p ss", "PGSSLMODE": "verify-full"}))
	})

	It("keeps a variable the host already sets to the same value", func() {
		result, err := inject.Prepare(ctx, inject.Options{Dir: dir, BaseEnv: []string{"OPENSEARCH_PASSWORD=search-secret", "AWS_DEFAULT_REGION=eu-west-1", "PATH=/bin"}}, []inject.Use{use("search"), use("aws")})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Env).To(And(HaveKeyWithValue("OPENSEARCH_PASSWORD", "search-secret"), HaveKeyWithValue("AWS_DEFAULT_REGION", "eu-west-1"), Not(HaveKey("PATH"))))
		Expect(result.Sensitive).To(Equal([]string{"search-secret"}))
	})

	It("maps fields to named variables, for a type that sets none or two of the same", func() {
		hub, second := use("hub"), use("mssql")
		hub.Env = map[string]string{"HUB_TOKEN": "properties.bearer", "HUB_URL": "url"}
		second.Env = map[string]string{"OTHER_HOST": "host", "OTHER_PASSWORD": "password"}
		result, err := inject.Prepare(ctx, inject.Options{Dir: dir}, []inject.Use{use("mssql"), hub, second})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Env).To(And(HaveKeyWithValue("HUB_TOKEN", "hub-token"), HaveKeyWithValue("HUB_URL", "https://hub.example.com/api"),
			HaveKeyWithValue("OTHER_HOST", "db.example.com"), HaveKeyWithValue("OTHER_PASSWORD", "p@ss word")))
		Expect(result.Sensitive).To(ContainElement("hub-token"))
	})

	DescribeTable("refuses, leaving nothing behind", func(expected string, uses ...inject.Use) {
		_, err := inject.Prepare(ctx, inject.Options{Dir: dir}, uses)
		Expect(err).To(MatchError(ContainSubstring(expected)))
		Expect(files()).To(BeEmpty())
	},
		Entry("two connections on one variable", "it sets KUBECONFIG, as connection connection://cluster does", use("cluster"), use("other")),
		Entry("a type with no variables", "a http connection sets no variables by itself", use("cluster"), use("hub")),
		Entry("a field the connection has not", "the connection has no password", inject.Use{Reference: "connection://hub", Env: map[string]string{"X": "password"}}),
		Entry("a field that is not one", `"pasword" is not a field`, inject.Use{Reference: "connection://hub", Env: map[string]string{"X": "pasword"}}),
		Entry("an unknown connection", "there is no connection-nowhere executable", use("nowhere/none")),
		Entry("a proxy for SQL", "mode: proxied is not possible for a sql_server connection", inject.Use{Reference: "connection://mssql", Mode: plugin.ModeProxied}),
		Entry("a proxy for two headers", "holds one header", inject.Use{Reference: "connection://two", Mode: plugin.ModeProxied}),
		Entry("a proxy for a header beside a token", "holds one header", inject.Use{Reference: "connection://beside", Mode: plugin.ModeProxied}),
		Entry("a proxy without TLS", "is not https", inject.Use{Reference: "connection://plain", Mode: plugin.ModeProxied}),
		Entry("a proxied credential mapped anyway", "which mode: proxied keeps from it", inject.Use{Reference: "connection://hub", Mode: plugin.ModeProxied, Env: map[string]string{"X": "url"}}),
		Entry("a GitHub App key as a token", "needs access: temporary", inject.Use{Reference: "connection://app", Mode: plugin.ModeProxied}),
		Entry("an unknown mode", `mode "indirect" is neither`, inject.Use{Reference: "connection://hub", Mode: "indirect"}),
	)

	It("keeps a proxied credential out of the environment", func() {
		expires := time.Unix(1_800_000_000, 0).UTC()
		minted := models.Connection{Type: "github", Password: "minted", ExpiresAt: &expires}
		result, err := inject.Prepare(ctx, inject.Options{Dir: dir}, []inject.Use{
			{Reference: "connection://cluster", Mode: plugin.ModeProxied}, {Reference: "connection://search", Mode: plugin.ModeProxied},
			{Reference: "connection://hub", Mode: plugin.ModeProxied}, {Reference: "connection://app", Connection: &minted, Mode: plugin.ModeProxied}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Env).To(BeEmpty())
		Expect(files()).To(BeEmpty())
		Expect(result.Kubernetes.Kubeconfig.ValueStatic).To(Equal(kubeconfig))
		basic := inject.Header{Origin: "https://a.example.com:9200", Name: "Authorization", Prefix: "Basic ", Value: "cmVhZGVyOnNlYXJjaC1zZWNyZXQ="}
		second := basic
		second.Origin = "https://b.example.com:9200"
		Expect(result.Headers).To(Equal([]inject.Header{basic, second,
			{Origin: "https://hub.example.com", Name: "Authorization", Prefix: "Bearer ", Value: "hub-token"},
			{Origin: "https://api.github.com", Name: "Authorization", Prefix: "Bearer ", Value: "minted", ExpiresAt: expires}}))
	})

	It("proxies a header that is the only credential", func() {
		result, err := inject.Prepare(ctx, inject.Options{Dir: dir}, []inject.Use{{Reference: "connection://billing", Mode: plugin.ModeProxied}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Env).To(BeEmpty())
		Expect(result.Headers).To(Equal([]inject.Header{{Origin: "https://billing.example.com", Name: "X-Billing-Key", Value: "hub-token"}}))
	})

	It("gives a temporary token to the client that reads it", func() {
		minted := func(typ string) inject.Use {
			return inject.Use{Reference: "connection://" + typ, Connection: &models.Connection{Type: typ, Password: "minted"}}
		}
		result, err := inject.Prepare(ctx, inject.Options{Dir: dir}, []inject.Use{minted("github"), minted("google_cloud")})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Env).To(Equal(map[string]string{"GITHUB_TOKEN": "minted", "GH_TOKEN": "minted", "CLOUDSDK_AUTH_ACCESS_TOKEN": "minted", "GOOGLE_OAUTH_ACCESS_TOKEN": "minted"}))
		_, err = inject.Prepare(ctx, inject.Options{Dir: dir}, []inject.Use{minted("azure")})
		Expect(err).To(MatchError(ContainSubstring("az cannot sign in")))
	})

	It("refuses what a runner cannot use", func() {
		stored["azure"] = models.Connection{Type: "azure"}
		DeferCleanup(func() { delete(stored, "azure") })
		runner := inject.Options{Dir: dir, Target: plugin.TargetRunner}
		_, err := inject.Prepare(ctx, runner, []inject.Use{use("azure")})
		Expect(err).To(MatchError(ContainSubstring("runsOn: remote")))
		_, err = inject.Prepare(ctx, runner, []inject.Use{{Reference: "connection://hub", Mode: plugin.ModeProxied}})
		Expect(err).To(MatchError(ContainSubstring("not available on a runner")))
	})

	Describe("a plugin's connection", func() {
		It("is injected as the plugin says, and its child as its own type", func() {
			registry := plugins()
			options := inject.Options{Dir: dir, Plugins: registry, Target: plugin.TargetRunner}
			result, err := inject.Prepare(registry.Attach(ctx), options, []inject.Use{use("acme/uat"), use("acme/uat/db")})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Env).To(And(HaveKeyWithValue("ACME_CONTEXT", "uat"), HaveKeyWithValue("SQLCMDSERVER", "uat")))
			Expect(result.PathVars).To(Equal([]string{"ACME_CONFIG"}))
			Expect(result.Sensitive).To(Equal([]string{"acme-token"}), "its name is no credential")
			Expect(os.ReadFile(filepath.Join(result.Env["ACME_CONFIG"], "context.yaml"))).To(BeEquivalentTo("runner"))
			Expect(result.Cleanup()).To(Succeed())
			Expect(files()).To(BeEmpty())
		})

		It("is proxied by the host, whatever the plugin would inject", func() {
			registry := plugins()
			options := inject.Options{Dir: dir, Plugins: registry}
			result, err := inject.Prepare(registry.Attach(ctx), options, []inject.Use{{Reference: "connection://acme/web", Mode: plugin.ModeProxied}})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Env).To(BeEmpty())
			Expect(files()).To(BeEmpty())
			Expect(result.Headers).To(Equal([]inject.Header{{Origin: "https://web.example.com", Name: "Authorization", Prefix: "Bearer ", Value: "acme-token"}}))
			_, err = inject.Prepare(registry.Attach(ctx), options, []inject.Use{{Reference: "connection://acme/uat", Mode: plugin.ModeProxied}})
			Expect(err).To(MatchError(ContainSubstring("mode: proxied is not possible for a sql_server connection")))
		})

		It("cannot write outside its directory", func() {
			registry := plugins()
			options := inject.Options{Dir: dir, Plugins: registry}
			_, err := inject.Prepare(registry.Attach(ctx), options, []inject.Use{use("acme/escape")})
			Expect(err).To(MatchError(ContainSubstring("outside its directory")))
			Expect(files()).To(BeEmpty())
		})
	})
})
