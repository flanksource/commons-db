package commands_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"

	"github.com/flanksource/clicky"
	"github.com/flanksource/commons-db/cmd/query/internal/commands"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
)

// orderProfile declares one param of each shape a flag has to carry: an enum
// with a default, a required value, one named like a global flag, and a list.
const orderProfile = `profile: %s
provider:
  type: http
  options: {url: %s}
query: /orders?region={{.params.region}}&tenant={{.params.tenant}}
params:
  - {name: region, description: Region the orders were placed in, options: [eu, us], default: eu}
  - {name: tenant, description: Tenant to read, required: true}
  - {name: format, description: Export layout}
  - {name: limit, description: Order lines per order}
  - {name: tags, type: list}
columns:
  - {name: order_id, type: string}
`

// eventsProfile is a SQL profile, so its filterable column is a server-side
// filter (an HTTP profile has none).
const eventsProfile = `profile: acme-events
provider: {type: sql}
query: select 'open' as status
columns:
  - {name: status, type: string, filter: {field: status}}
`

var _ = Describe("Profile commands at the root", func() {
	build := commands.BuildInfo{Version: "dev", Commit: "unknown", Date: "unknown"}
	const orderID = "o-1"

	var (
		server      *httptest.Server
		profilesDir string
		requests    []string
		mu          sync.Mutex
	)

	writeProfile := func(name string) {
		profile := fmt.Sprintf(orderProfile, name, server.URL)
		Expect(os.WriteFile(filepath.Join(profilesDir, name+".yaml"), []byte(profile), 0o600)).To(Succeed())
	}

	BeforeEach(func() {
		requests = nil
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			requests = append(requests, r.URL.RequestURI())
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `[{"order_id":%q,"status":"open"}]`, orderID)
		}))
		DeferCleanup(server.Close)
		profilesDir = filepath.Join(GinkgoT().TempDir(), "profiles")
		Expect(os.MkdirAll(profilesDir, 0o700)).To(Succeed())
		// "trace" collides with the built-in trace command, and "trace-profile"
		// with the suffix that collision hands out first.
		for _, name := range []string{"acme-orders", "trace", "trace-profile"} {
			writeProfile(name)
		}
		Expect(os.WriteFile(filepath.Join(profilesDir, "acme-events.yaml"), []byte(eventsProfile), 0o600)).To(Succeed())
		// A retired provider is listed but can never run.
		Expect(os.WriteFile(filepath.Join(profilesDir, "acme-retired.yaml"),
			[]byte("profile: acme-retired\nprovider: {type: legacy-trace}\n"), 0o600)).To(Succeed())
	})

	newRoot := func(stdout io.Writer, args ...string) *commands.Root {
		root, err := commands.New(commands.Options{
			Args: append([]string{
				"--config-dir", filepath.Join(GinkgoT().TempDir(), "config"),
				"--profiles-dir", profilesDir, "--db=",
			}, args...),
			Stdout: stdout, Stderr: io.Discard, BuildInfo: build,
		})
		Expect(err).NotTo(HaveOccurred())
		return root
	}

	lookup := func(root *commands.Root, path ...string) *cobra.Command {
		command, _, err := root.Find(path)
		Expect(err).NotTo(HaveOccurred(), "%v", path)
		return command
	}

	It("aliases each profile at the root, CLI-only, beside its routed entity command", func() {
		root := newRoot(io.Discard, "profiles")

		alias := lookup(root, "acme-orders")
		Expect(alias.Name()).To(Equal("acme-orders"))
		Expect(alias.GroupID).To(Equal("profiles"))
		Expect(alias.Short).To(Equal("Run the acme-orders profile (http)"))
		Expect(clicky.IsLocalOnly(alias)).To(BeTrue())

		entityCommand := lookup(root, "profiles", "profile-acme-orders")
		Expect(entityCommand.Name()).To(Equal("profile-acme-orders"))
		Expect(clicky.IsLocalOnly(entityCommand)).To(BeFalse())
	})

	DescribeTable("maps each param and filter to a flag with help",
		func(profile, flag, usage, defaultValue string) {
			command := lookup(newRoot(io.Discard, "profiles"), profile)
			declared := command.Flags().Lookup(flag)
			Expect(declared).NotTo(BeNil(), flag)
			Expect([]string{declared.Usage, declared.DefValue}).To(Equal([]string{usage, defaultValue}))
		},
		Entry("an enum param with its default", "acme-orders", "region", "Region the orders were placed in (one of: eu, us)", "eu"),
		Entry("a required param", "acme-orders", "tenant", "Tenant to read (required)", ""),
		Entry("a param named like a global flag", "acme-orders", "param.format", "Export layout", ""),
		Entry("a param named like a paging flag", "acme-orders", "param.limit", "Order lines per order", ""),
		Entry("the run's page size", "acme-orders", "limit", "Rows per page; defaults to the profile's page size", "0"),
		Entry("the run's resume position", "acme-orders", "cursor", "Resume after the position a previous page reported (requires a declared order)", ""),
		Entry("the run's full export", "acme-orders", "all", "Read forward through every page, stopping at the profile's export ceiling", "false"),
		Entry("a list param", "acme-orders", "tags", "tags (comma-separated)", ""),
		Entry("a column filter, keyed as its request is", "acme-events", "filter.status", "Filter by status (comma-separated; prefix ! to exclude)", ""),
	)

	It("gives no command to a profile that cannot run", func() {
		root := newRoot(io.Discard, "profiles")
		command, _, err := root.Find([]string{"acme-retired"})
		Expect(err).To(HaveOccurred(), "found %q", command.Name())
	})

	It("suffixes a profile only when a root command already answers to its slug", func() {
		root := newRoot(io.Discard, "profiles")

		Expect(lookup(root, "trace").GroupID).To(Equal("commands"))
		Expect(lookup(root, "trace").Short).NotTo(ContainSubstring("profile (http)"))
		Expect(lookup(root, "trace-profile").Short).To(Equal("Run the trace profile (http)"))
		Expect(lookup(root, "trace-profile-profile").Short).To(Equal("Run the trace-profile profile (http)"))
	})

	It("lists the runnable profiles in their own section of the root help", func() {
		var stdout bytes.Buffer
		root := newRoot(&stdout, "--help", "--no-color")
		Expect(root.Execute()).To(Succeed())

		help := stdout.String()
		Expect(help).To(ContainSubstring("Profiles:"))
		Expect(help).To(MatchRegexp(`(?m)^\s+acme-orders\s+Run the acme-orders profile \(http\)$`))
		Expect(help).NotTo(ContainSubstring("profile-acme-orders"))
		Expect(help).NotTo(ContainSubstring("acme-retired"))
	})

	It("refuses to run without a required param", func() {
		root := newRoot(io.Discard, "acme-orders", "--no-progress")
		Expect(root.Execute()).To(MatchError(ContainSubstring(`required flag(s) "tenant" not set`)))
	})

	It("passes flag values to the profile run as its params", func() {
		// The rows render to the process stdout, and a --format file sink would
		// outlive this spec in clicky's process-global options, so the request
		// the provider received is what proves the flags became params.
		root := newRoot(io.Discard, "acme-orders", "--region", "us", "--tenant", "acme", "--param.limit", "3", "--no-progress")
		Expect(root.Execute()).To(Succeed())
		Expect(requests).To(ConsistOf("/orders?region=us&tenant=acme"))
	})

	It("pages by the run's rules", func() {
		root := newRoot(io.Discard, "acme-orders", "--tenant", "acme", "--all", "--limit", "5", "--no-progress")
		Expect(root.Execute()).To(MatchError("--all reads every page, so it cannot be combined with --limit, --offset or --cursor"))
		Expect(requests).To(BeEmpty())
	})
})
