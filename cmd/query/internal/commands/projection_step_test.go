package commands_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/commons-db/cmd/query/internal/commands"
	"github.com/flanksource/commons-db/plugin"
	"github.com/flanksource/commons-db/plugin/datasource"
	"github.com/flanksource/commons-db/plugin/datasource/datasourcetest"
	"github.com/flanksource/commons-db/plugin/fixturestep"
	ginkgo "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// serveProjectionStep serves the step and exits, when this process was started
// as the plugin projectionStep installs.
func serveProjectionStep() {
	if os.Args[len(os.Args)-1] != commands.ProjectionStep {
		return
	}
	err := commands.ServeProjectionStep(context.Background(), commands.Options{
		Args: []string{"--config-dir", os.Getenv("PROJECTION_CONFIG"), "--db="}, Stdout: os.Stderr, Stderr: os.Stderr,
		BuildInfo: commands.BuildInfo{Version: "1.2.3", Commit: "unknown", Date: "unknown"},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

var _ = ginkgo.Describe("the projection fixture step", func() {
	var dir string
	var registry *fixturestep.Registry
	write := func(name, content string) {
		path := filepath.Join(dir, name)
		Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	read := func(name string) string {
		body, err := os.ReadFile(filepath.Join(dir, name))
		Expect(err).NotTo(HaveOccurred())
		return string(body)
	}
	manifest := func(name, query string) string {
		return "apiVersion: projections.flanksource.com/v1alpha1\nkind: Projection\nmetadata: {name: " + name + "}\nspec:\n  source:\n    query: " + query +
			"\n  target: {path: ../target.yaml, select: '$.entries[*]', filter: 'true'}\n  match: [source.name == target.id]\n  set:\n    $.id: {value: source.name}\n    $.from: {value: context.name}\n"
	}
	run := func(ctx context.Context, config string, connections map[string]fixturestep.Connection) (fixturestep.Outcome, string, error) {
		var log strings.Builder
		outcome, err := registry.Execute(ctx, "projection", fixturestep.ExecuteRequest{
			Step: "refresh", Config: json.RawMessage(config), FixtureDir: filepath.Join(dir, "playbooks"), Connections: connections,
		}, fixturestep.Events{Log: func(line fixturestep.Log) { log.WriteString(line.Text) }})
		return outcome, log.String(), err
	}

	ginkgo.BeforeEach(func() {
		dir = ginkgo.GinkgoT().TempDir()
		ginkgo.GinkgoT().Setenv(datasource.DirVariable, dir)
		script := fmt.Sprintf("#!/bin/sh\nexport PROJECTION_CONFIG='%s'\nexec '%s' -test.run='^TestCommands$' %s\n",
			filepath.Join(dir, "config"), os.Args[0], commands.ProjectionStep)
		Expect(os.WriteFile(filepath.Join(dir, commands.ProjectionStep), []byte(script), 0o700)).To(Succeed())
		Expect(datasourcetest.Install(dir, "fake", "TestCommands", "warning")).To(Succeed())
		registry = fixturestep.Open(fixturestep.Options{Host: "test", Binaries: fixturestep.Family(nil).Discover(plugin.SearchPath{Dirs: dir})})
		ginkgo.DeferCleanup(registry.Close)
		write("playbooks/.profiles/items.yaml", "profile: items\nprovider:\n  type: fake\n  options: {table: items, arguments: {min: 3}}\n")
		write("target.yaml", "entries: [{id: gone}]\n")
		write("projections/items.yaml", manifest("items", "{profile: {name: items, all: true}}"))
	})

	ginkgo.It("describes itself", func(ctx ginkgo.SpecContext) {
		info, err := registry.Info(ctx, "projection")
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Version).To(Equal("1.2.3"))
		Expect(info.Connections).To(Equal([]fixturestep.ConnectionKey{{Key: "connection"}}))
	})

	ginkgo.It("previews and then applies, with what the rows leave out as findings", func(ctx ginkgo.SpecContext) {
		config := `{"paths":["../projections"],"context":{"name":"beta"},"dryRun":%t}`
		preview, _, err := run(ctx, fmt.Sprintf(config, true), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(read("target.yaml")).To(Equal("entries: [{id: gone}]\n"))

		applied, log, err := run(ctx, fmt.Sprintf(config, false), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(read("target.yaml")).To(And(ContainSubstring("item-3"), ContainSubstring("item-4"), ContainSubstring("beta")))
		Expect(log).To(ContainSubstring("items"))
		for _, outcome := range []fixturestep.Outcome{preview, applied} {
			Expect(outcome.Status).To(Equal(fixturestep.StatusPassed))
			Expect(outcome.Outputs["totals"]).To(Equal(map[string]any{"projections": int64(1), "failed": int64(0), "sources": int64(2), "matched": int64(0),
				"changed": int64(0), "created": int64(2), "missing": int64(0), "stale": int64(1), "warnings": int64(1)}))
			Expect(outcome.View).NotTo(BeEmpty())
			Expect(outcome.Findings).To(HaveExactElements(
				HaveField("Message", "items: fake: two items have no name"),
				HaveField("Message", "items: 1 entries no source matches: gone"),
			))
			Expect(outcome.Findings).To(HaveEach(HaveField("Severity", fixturestep.SeverityWarning)))
		}
	})

	ginkgo.It("fails when one projection fails, and applies the others", func(ctx ginkgo.SpecContext) {
		write("projections/broken.yaml", manifest("broken", "{exec: {script: exit 8}}"))
		outcome, _, err := run(ctx, `{"paths":["../projections"],"context":{"name":"beta"}}`, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(outcome.Status).To(Equal(fixturestep.StatusFailed))
		Expect(outcome.Message).To(Equal("1 of 2 projections failed: broken"))
		Expect(outcome.Findings).To(ContainElement(HaveField("Severity", fixturestep.SeverityError)))
		Expect(read("target.yaml")).To(ContainSubstring("item-3"))
	})

	ginkgo.It("skips a projection without a target, and fails when none has one", func(ctx ginkgo.SpecContext) {
		write("projections/looked-at.yaml", "apiVersion: projections.flanksource.com/v1alpha1\nkind: Projection\nmetadata: {name: looked-at}\nspec: {source: {query: {profile: {name: items, all: true}}}}\n")
		outcome, _, err := run(ctx, `{"paths":["../projections"],"context":{"name":"beta"},"dryRun":true}`, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(outcome.Status).To(Equal(fixturestep.StatusPassed))
		outcome, _, err = run(ctx, `{"paths":["../projections"],"name":"looked-at","context":{"name":"beta"}}`, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(outcome.Status).To(Equal(fixturestep.StatusFailed))
		Expect(outcome.Message).To(ContainSubstring("has a target"))
	})

	ginkgo.It("verifies without reading a source", func(ctx ginkgo.SpecContext) {
		outcome, _, err := run(ctx, `{"paths":["../projections"],"action":"verify"}`, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(outcome.Status).To(Equal(fixturestep.StatusPassed))
		Expect(outcome.Outputs["projections"]).To(Equal([]any{"items"}))
		write("projections/broken.yaml", manifest("broken", "{exec: {script: ''}}"))
		outcome, _, err = run(ctx, `{"paths":["../projections"],"action":"verify"}`, nil)
		Expect(err != nil || outcome.Status == fixturestep.StatusFailed).To(BeTrue())
	})

	ginkgo.It("reads profiles through its connection, refusing one their provider cannot use", func(ctx ginkgo.SpecContext) {
		outcome, _, err := run(ctx, `{"paths":["../projections"]}`, map[string]fixturestep.Connection{"connection": {Reference: "connection://fake/beta", Name: "beta", Type: "fake"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(outcome.Status).To(Equal(fixturestep.StatusFailed))
		Expect(outcome.Findings[0].Message).To(ContainSubstring("does not take a connection override"))
	})
})
