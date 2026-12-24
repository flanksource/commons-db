package connections

import (
	"context"
	"os"
	"path/filepath"

	"github.com/flanksource/commons-db/connection/plugin"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/query"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/gorm"
)

// acmePlugin notes in started that it ran, and answers for one connection, uat,
// with a database beneath it.
const acmePlugin = `#!/bin/sh
touch "$(dirname "$0")/started"
while read -r line; do
  id=$(printf '%s' "$line" | sed 's/.*"id":\([0-9]*\).*/\1/')
  case "$line" in
    *'"initialize"'*) result='{"protocol":"flanksource.connections/v1","type":"acme","label":"Acme","version":"1.0"}' ;;
    *'"connections/list"'*) result='{"items":[{"ref":"connection://acme/uat","name":"uat","type":"acme","properties":{"country":"kenya"}}]}' ;;
    *) result='{"connection":{"type":"sql_server","url":{"value":"sqlserver://db"},"password":{"value":"hunter2"}}}' ;;
  esac
  printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$id" "$result"
done
`

var _ = Describe("connections from plugins", func() {
	var dir string
	var service *Service

	install := func(typ, script string) {
		GinkgoHelper()
		Expect(os.WriteFile(filepath.Join(dir, "connection-"+typ), []byte(script), 0o700)).To(Succeed())
	}
	open := func() *plugin.Registry {
		registry := plugin.Open(plugin.Options{Binaries: plugin.Discover(plugin.SearchPath{Dirs: dir})})
		DeferCleanup(func(ctx SpecContext) { _ = registry.Close(ctx) })
		return registry
	}
	started := func() bool { _, err := os.Stat(filepath.Join(dir, "started")); return err == nil }
	names := func(options ListOptions) []string {
		GinkgoHelper()
		listed, err := service.List(options)
		Expect(err).NotTo(HaveOccurred())
		var found []string
		for _, connection := range listed {
			found = append(found, connection.Type+":"+connection.Name)
		}
		return found
	}
	serve := func() {
		GinkgoHelper()
		ctx := dbcontext.NewContext(context.Background())
		var err error
		service, err = New(Options{Plugins: open(), Context: func() dbcontext.Context { return ctx },
			DecodeBody: func(_ context.Context, body map[string]any) (map[string]any, error) { return body, nil },
			Profiles:   func(context.Context) ([]query.Profile, error) { return nil, nil },
			Virtual:    configCatalog{connections: []*models.Connection{{Name: "archive", Type: models.ConnectionTypeFolder, Virtual: true}}}})
		Expect(err).NotTo(HaveOccurred())
	}

	BeforeEach(func() { dir = GinkgoT().TempDir() })

	It("lists them beside the host's, starting a plugin only for its own type", func() {
		install("acme", acmePlugin)
		serve()
		Expect(names(ListOptions{Type: models.ConnectionTypeFolder})).To(Equal([]string{"folder:archive"}))
		Expect(started()).To(BeFalse())
		Expect(names(ListOptions{Types: "acme"})).To(Equal([]string{"acme:uat"}))
		Expect(names(ListOptions{})).To(Equal([]string{"folder:archive", "acme:uat"}))
	})

	It("resolves a reference to a child, redacted", func() {
		install("acme", acmePlugin)
		serve()
		connection, err := service.ResolveReference("connection://acme/uat/db")
		Expect(err).NotTo(HaveOccurred())
		Expect(*connection).To(And(HaveField("Type", "sql_server"), HaveField("Name", "uat/db"), HaveField("Password", ""), HaveField("ReadOnly", true)))
		reference, ok := plugin.ReferenceOf(connection)
		Expect(ok).To(BeTrue())
		Expect(reference.String()).To(Equal("connection://acme/uat/db"))
	})

	It("answers for the id it lists one with", func() {
		install("acme", acmePlugin)
		serve()
		listed, err := service.List(ListOptions{Types: "acme"})
		Expect(err).NotTo(HaveOccurred())
		Expect(listed).To(HaveLen(1))
		Expect(service.Get(listed[0].ID.String())).To(HaveValue(And(HaveField("ID", listed[0].ID), HaveField("Name", "uat"), HaveField("Namespace", "acme"))))
		_, err = service.Get(uuid.NewString())
		Expect(err).To(MatchError(ContainSubstring("not found")))
	})

	It("refuses a reference that also names a stored connection, wherever it is resolved", func(ctx SpecContext) {
		install("acme", acmePlugin)
		serve()
		database := newConnectionTestDB(nil)
		Expect(database.Create(&models.Connection{ID: uuid.New(), Name: "uat", Namespace: "acme", Type: "http"}).Error).To(Succeed())
		service.database = func() (*gorm.DB, error) { return database, nil }
		_, err := service.ResolveReference("connection://acme/uat")
		Expect(err).To(MatchError(ContainSubstring("names both a stored connection")))
		_, err = dbcontext.FindConnectionByURL(open().Attach(dbcontext.NewContext(ctx).WithDB(database, nil)), "connection://acme/uat")
		Expect(err).To(MatchError(ContainSubstring("names both a stored connection")))
	})

	It("lists a plugin that fails as a connection that says why, hiding nothing else", func() {
		install("acme", "#!/bin/sh\necho 'no config' >&2\nexit 3\n")
		serve()
		listed, err := service.List(ListOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(listed).To(HaveLen(2))
		Expect(listed[0].Name).To(Equal("acme"))
		Expect(listed[0].Warnings).To(ConsistOf(ContainSubstring("no config")))
	})

	It("describes every plugin, with those that cannot be used", func(ctx SpecContext) {
		install("acme", acmePlugin)
		install("postgres", acmePlugin)
		Expect(ListPlugins(ctx, open())).To(ConsistOf(
			Plugin{Type: "acme", Path: filepath.Join(dir, "connection-acme"), Version: "1.0", Label: "Acme"},
			And(HaveField("Type", "postgres"), HaveField("Version", ""), HaveField("Problem", ContainSubstring("built in"))),
		))
	})
})
