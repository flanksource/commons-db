package commands_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/flanksource/commons-db/cmd/query/internal/commands"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("file-first connections", func() {
	It("manages files without loading profiles or opening the configured database", func() {
		base := GinkgoT().TempDir()
		GinkgoT().Setenv("XDG_CONFIG_HOME", base)
		badProfiles := filepath.Join(base, "bad-profiles")
		Expect(os.WriteFile(badProfiles, []byte("invalid"), 0600)).To(Succeed())
		run := func(args ...string) error {
			root, err := commands.New(commands.Options{Args: append([]string{"--profiles-dir", badProfiles, "--db", "invalid", "connections"}, args...), Stdout: io.Discard, Stderr: io.Discard, BuildInfo: commands.BuildInfo{Version: "dev", Commit: "test", Date: "test"}})
			if err != nil {
				return err
			}
			return root.Execute()
		}
		Expect(run("add", "sqlite", "--name", "local", "--url", "file:example.db")).To(Succeed())
		path := filepath.Join(base, "flanksource", "connections", "local.yaml")
		Expect(path).To(BeAnExistingFile())
		Expect(run("list")).To(Succeed())
		Expect(run("edit", "local", "--url", "file:changed.db", "--insecure-tls=false")).To(MatchError("--insecure-tls is not supported for sqlite connections"))
		Expect(run("edit", "local", "--url", "file:changed.db")).To(Succeed())
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring("file:changed.db"))
		Expect(run("add", "sqlite", "--name", "local", "--url", "file:other.db")).NotTo(Succeed())
		Expect(run("validate", "local")).NotTo(Succeed())
		Expect("changed.db").NotTo(BeAnExistingFile())
		Expect(run("delete", "local")).To(Succeed())
		Expect(path).NotTo(BeAnExistingFile())
		Expect(run("list", "--source=unknown")).NotTo(Succeed())
	})
})

// acmePlugin logs in calls what it is asked, and answers with an http
// connection to $ACME_URL whose credential it leases.
const acmePlugin = `#!/bin/sh
while read -r line; do
  id=$(printf '%s' "$line" | sed 's/.*"id":\([0-9][0-9]*\).*/\1/')
  case "$line" in
    *'"initialize"'*) call=initialize; result='{"protocol":"flanksource.connections/v1","type":"acme","label":"Acme","version":"1.0"}' ;;
    *'"connections/list"'*) call=list; result='{"items":[{"ref":"connection://acme/uat","name":"uat","type":"acme"}]}' ;;
    *'"lease/release"'*) call=release; result='{}' ;;
    *) call=resolve; result='{"connection":{"type":"http","url":{"value":"'"$ACME_URL"'"}},"lease":{"id":"lease-'"$id"'","expiresAt":"2099-01-01T00:00:00Z"}}' ;;
  esac
  echo "$call" >> "$(dirname "$0")/calls"
  printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$id" "$result"
done
`

var _ = Describe("connection plugins", func() {
	var base, plugins string

	BeforeEach(func() {
		base, plugins = GinkgoT().TempDir(), GinkgoT().TempDir()
		GinkgoT().Setenv("XDG_CONFIG_HOME", base)
		GinkgoT().Setenv("CONNECTION_PLUGINS_DIR", plugins)
		Expect(os.WriteFile(filepath.Join(plugins, "connection-acme"), []byte(acmePlugin), 0o700)).To(Succeed())
	})

	run := func(args ...string) string {
		GinkgoHelper()
		var output bytes.Buffer
		root, err := commands.New(commands.Options{Args: append([]string{"--config-dir", base, "--profiles-dir", filepath.Join(base, "profiles"), "--db="}, args...),
			Stdout: &output, Stderr: io.Discard, BuildInfo: commands.BuildInfo{Version: "dev", Commit: "test", Date: "test"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(root.Execute()).To(Succeed(), output.String())
		return output.String()
	}
	calls := func() []string {
		GinkgoHelper()
		data, err := os.ReadFile(filepath.Join(plugins, "calls"))
		if !errors.Is(err, os.ErrNotExist) {
			Expect(err).NotTo(HaveOccurred())
		}
		return strings.Fields(string(data))
	}

	It("are listed, with their connections", func() {
		Expect(run("connections", "plugins")).To(ContainSubstring(filepath.Join(plugins, "connection-acme")))
		Expect(run("connections", "list")).To(ContainSubstring("uat"))
	})

	It("answer for a profile's connection, and are released with the command", func() {
		var served atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			served.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"site":"from-acme"}]`)
		}))
		DeferCleanup(server.Close)
		GinkgoT().Setenv("ACME_URL", server.URL)
		Expect(os.MkdirAll(filepath.Join(base, "profiles"), 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(base, "profiles", "sites.yaml"),
			[]byte("profile: sites\nprovider: {type: http, connection: \"connection://acme/uat\"}\nquery: /\n"), 0o600)).To(Succeed())
		Expect(run("sites", "--help")).NotTo(BeEmpty())
		Expect(calls()).To(BeEmpty(), "describing the command starts no plugin")

		run("sites")

		Expect(served.Load()).To(BeNumerically(">", 0))
		made := strings.Join(calls(), " ")
		Expect(made).To(MatchRegexp(`^initialize( resolve)+( release)+$`))
		Expect(strings.Count(made, "release")).To(Equal(strings.Count(made, "resolve")))
	})
})
