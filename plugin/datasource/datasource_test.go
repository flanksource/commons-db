package datasource_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/plugin"
	"github.com/flanksource/commons-db/plugin/datasource"
	"github.com/flanksource/commons-db/plugin/datasource/datasourcetest"
)

func TestDatasource(t *testing.T) {
	datasourcetest.ServeFake()
	RegisterFailHandler(Fail)
	RunSpecs(t, "Data source plugins")
}

func binary(mode string) plugin.Binary {
	GinkgoHelper()
	dir := GinkgoT().TempDir()
	Expect(datasourcetest.Install(dir, "fake", "TestDatasource", mode)).To(Succeed())
	found := datasource.Family(nil).Discover(plugin.SearchPath{Dirs: dir})
	Expect(found).To(HaveLen(1))
	return found[0]
}

func open(mode string) *datasource.Registry {
	GinkgoHelper()
	registry := datasource.Open(datasource.Options{Host: "test", Binaries: []plugin.Binary{binary(mode)}})
	DeferCleanup(registry.Close)
	return registry
}

var _ = Describe("data sources", func() {
	items := datasource.ReadRequest{Table: "items", Limit: 2}

	It("keeps the contract", func(ctx SpecContext) {
		Expect(datasourcetest.Check(ctx, datasourcetest.Options{Binary: binary("good"), Reads: []datasource.ReadRequest{
			items, {Table: "big", Limit: 5}, {Table: "needy", Limit: 1, Arguments: map[string]any{"key": "k"}},
		}})).To(Succeed())
	})

	It("answers whole numbers past 2^53 and nested objects as they are", func(ctx SpecContext) {
		page, err := open("good").Read(ctx, "fake", datasource.ReadRequest{Table: "items", Limit: 1, Arguments: map[string]any{"min": 3}})
		Expect(err).NotTo(HaveOccurred())
		Expect(page.Rows).To(Equal(datasource.Rows{{"id": int64(1)<<53 + 4, "name": "item-3", "nested": map[string]any{"index": int64(3)}}}))
		Expect(page.Next).NotTo(BeEmpty())
	})

	It("splits a page that would not fit a frame", func(ctx SpecContext) {
		page, err := open("good").Read(ctx, "fake", datasource.ReadRequest{Table: "big", Limit: 100})
		Expect(err).NotTo(HaveOccurred())
		Expect(len(page.Rows)).To(And(BeNumerically(">", 0), BeNumerically("<", 12)))
		Expect(page.Next).NotTo(BeEmpty())
	})

	It("repeats that a read is truncated on every page, and its warnings on one", func(ctx SpecContext) {
		var truncated []bool
		warnings := 0
		for page, err := range open("partial").Pages(ctx, "fake", items) {
			Expect(err).NotTo(HaveOccurred())
			truncated = append(truncated, page.Truncated)
			warnings += len(page.Warnings)
		}
		Expect(truncated).To(Equal([]bool{true, true, true}))
		Expect(warnings).To(Equal(1))
	})

	It("restarts after a crash", func(ctx SpecContext) {
		registry := open("crash")
		_, err := registry.Read(ctx, "fake", items)
		Expect(err).To(HaveOccurred())
		Expect(registry.Info(ctx, "fake")).To(HaveField("Label", "Fake"))
	})

	It("stops waiting when the caller does", func(ctx SpecContext) {
		short, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		registry := open("slow")
		Expect(registry.Info(ctx, "fake")).To(HaveField("Type", "fake"))
		_, err := registry.Read(short, "fake", items)
		Expect(err).To(MatchError(context.DeadlineExceeded))
	})

	It("keeps what a plugin prints out of the protocol", func(ctx SpecContext) {
		page, err := open("noisy").Read(ctx, "fake", items)
		Expect(err).NotTo(HaveOccurred())
		Expect(page.Rows).To(HaveLen(2))
	})

	It("gives a refusal's reason and command", func(ctx SpecContext) {
		_, err := open("refusing").Read(ctx, "fake", items)
		Expect(plugin.ReasonOf(err)).To(Equal(plugin.ReasonAuthRequired))
		Expect(err).To(MatchError(ContainSubstring("fake login")))
	})

	DescribeTable("refuses", func(ctx SpecContext, mode string, request datasource.ReadRequest, message string) {
		_, err := open(mode).Read(ctx, "fake", request)
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("a plugin whose name is not its type", "misnamed", items, `adds data source "fake", and it says "other"`),
		Entry("a page larger than a frame", "oversized", datasource.ReadRequest{Table: "big", Limit: 100}, "more than the"),
		Entry("an unknown table", "good", datasource.ReadRequest{Table: "nope", Limit: 1}, `no table "nope" (it has: items, big, needy)`),
		Entry("an unknown argument", "good", datasource.ReadRequest{Table: "items", Limit: 1, Arguments: map[string]any{"x": 1}}, `no argument "x"`),
		Entry("a missing required argument", "good", datasource.ReadRequest{Table: "needy", Limit: 1}, `requires the argument "key"`),
		Entry("no connection where one is needed", "connected", items, "none was given"),
		Entry("a connection where none is used", "good", datasource.ReadRequest{Table: "items", Limit: 1, Connection: &datasource.Connection{Type: "aws"}}, `cannot use the "aws" connection`),
		Entry("a cursor it did not give", "good", datasource.ReadRequest{Table: "items", Limit: 1, Cursor: "gone:2"}, "has expired"),
	)

	It("skips a plugin whose type is taken", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		Expect(datasourcetest.Install(dir, "fake", "TestDatasource", "good")).To(Succeed())
		found := datasource.Family(func(string) string { return "taken" }).Discover(plugin.SearchPath{Dirs: dir})
		registry := datasource.Open(datasource.Options{Binaries: found})
		Expect(registry.Types()).To(BeEmpty())
		Expect(registry.Binaries()).To(Equal([]plugin.Binary{{Type: "fake", Path: filepath.Join(dir, "datasource-fake"), Problem: "taken"}}))
	})

	It("refuses a plugin of another major version", func(ctx SpecContext) {
		path := filepath.Join(GinkgoT().TempDir(), "datasource-fake")
		script := "#!/bin/sh\nread line\necho '{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"protocol\":\"flanksource.datasources/v2\",\"type\":\"fake\"}}'\ncat >/dev/null\n"
		Expect(os.WriteFile(path, []byte(script), 0o700)).To(Succeed())
		registry := datasource.Open(datasource.Options{Binaries: []plugin.Binary{{Type: "fake", Path: path}}})
		DeferCleanup(registry.Close)
		_, err := registry.Info(ctx, "fake")
		Expect(err).To(MatchError(ContainSubstring(`it speaks "flanksource.datasources/v2"`)))
	})
})
