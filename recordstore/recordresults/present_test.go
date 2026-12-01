// Specs for a recorded kind's presentation: the labels, formats and filter
// controls of the profile whose rows a sink recorded, served on the kind's
// result profile.
package recordresults_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/recordresults"
	"github.com/flanksource/commons-db/recordstore/recordresults/recordresultstest"
)

// presentedProfile declares a labelled, formatted status column filtered on a
// source field, and a CEL column, over the span rows.
func presentedProfile(providerType string) query.Profile {
	profile := spanProfile(providerType)
	profile.Columns = []query.ColumnDef{
		{Name: "id", Type: query.ColumnTypeNumber, Label: "Span", Width: 12},
		{Name: "status", Type: query.ColumnTypeNumber, Source: "response.status_code", Label: "HTTP status", Format: "integer",
			Filter: &query.ColumnFilterDef{Field: "response.status_code", Kind: query.ColumnFilterKindTerms, Options: []string{"200", "500"}}},
		{Name: "suid", CEL: `row["system.unique.id"]`, Hidden: true, Filter: &query.ColumnFilterDef{Field: "system.unique.id"}},
	}
	return profile
}

var _ = Describe("PresentedColumns", func() {
	It("keeps a column's presentation and filter controls, never how the source computed or addressed it", func() {
		Expect(recordresults.PresentedColumns(presentedProfile("presented").Columns)).To(Equal([]query.ColumnDef{
			{Name: "id", Type: query.ColumnTypeNumber, Label: "Span", Width: 12},
			{Name: "status", Type: query.ColumnTypeNumber, Label: "HTTP status", Format: "integer",
				Filter: &query.ColumnFilterDef{Kind: query.ColumnFilterKindTerms, Options: []string{"200", "500"}}},
			{Name: "suid", Hidden: true},
		}))
	})
})

var _ = Describe("a recorded kind's presentation", func() {
	ctx := dbcontext.New()
	recordOptions := func(settings recordstore.Settings) recordresults.OpenOptions {
		return recordresults.OpenOptions{
			Prefix: "records", ConnectionName: "fixture", Settings: settings, RecordedKinds: true,
			Register: func(*recordresults.Registry) error { return nil },
		}
	}
	column := func(registry *recordresults.Registry, profile, name string) query.ColumnDef {
		GinkgoHelper()
		served, err := registry.Get(ctx, profile)
		Expect(err).ToNot(HaveOccurred())
		for _, column := range served.Columns {
			if column.Name == name {
				return column
			}
		}
		Fail("profile " + profile + " has no column " + name)
		return query.ColumnDef{}
	}
	recordPresented := func(results *recordresults.Results, providerType string) {
		GinkgoHelper()
		query.RegisterProvider(&spanProvider{typ: providerType, rows: []query.Row{{"id": 1, "response.status_code": 200, "system.unique.id": "a"}}})
		sink, err := results.RecordSink("sent", "run-1:sent")
		Expect(err).ToNot(HaveOccurred())
		_, err = query.Execute(query.WithRowSink(ctx, sink, query.RowSinkOptions{}), presentedProfile(providerType))
		Expect(err).ToNot(HaveOccurred())
	}

	It("is served by the recording registry on the kind's profile and its streams profile", func() {
		results := recordresultstest.OpenResults(recordOptions(recordresultstest.LocalSettings(recordstore.BackendSQLite)))
		recordPresented(results, "present-writer")

		for _, profile := range []string{"records/sent", "records/sent/streams"} {
			status := column(results.Registry, profile, "status")
			Expect([]any{status.Label, status.Format, status.Filter.Kind, status.Filter.Options, status.Filter.Field}).
				To(Equal([]any{"HTTP status", "integer", query.ColumnFilterKindTerms, []string{"200", "500"}, ""}), profile)
			Expect(column(results.Registry, profile, "suid").Hidden).To(BeTrue(), profile)
		}
	})

	It("is lost by a reopened store until PresentKind declares it again", func() {
		settings := recordresultstest.LocalSettings(recordstore.BackendSQLite)
		first, err := recordresults.Open(recordOptions(settings))
		Expect(err).ToNot(HaveOccurred())
		recordPresented(first, "present-reopen")
		Expect(first.Close()).To(Succeed())

		reopened := recordresultstest.OpenResults(recordOptions(settings))
		Expect(column(reopened.Registry, "records/sent", "status").Label).To(BeEmpty())

		Expect(reopened.Registry.PresentKind(ctx, "sent", presentedProfile("present-reopen").Columns)).To(Succeed())
		status := column(reopened.Registry, "records/sent", "status")
		Expect([]any{status.Label, status.Filter.Kind}).To(Equal([]any{"HTTP status", query.ColumnFilterKindTerms}))
		Expect(column(reopened.Registry, "records/sent/streams", "id").Label).To(Equal("Span"))
	})

	It("refuses a kind no sink recorded", func() {
		results := recordresultstest.OpenResults(recordOptions(recordresultstest.LocalSettings(recordstore.BackendSQLite)))

		Expect(results.Registry.PresentKind(ctx, "missing", presentedProfile("x").Columns)).
			To(MatchError(ContainSubstring(`record kind "missing" is not recorded`)))
	})

	It("refuses a column the kind does not record, naming it", func() {
		results := recordresultstest.OpenResults(recordOptions(recordresultstest.LocalSettings(recordstore.BackendSQLite)))
		recordPresented(results, "present-unknown")

		err := results.Registry.PresentKind(ctx, "sent", []query.ColumnDef{{Name: "latency", Label: "Latency"}})

		Expect(err).To(MatchError(And(ContainSubstring("latency"), ContainSubstring(`record kind "sent"`))))
	})

	It("refuses a kind a result type declares", func() {
		results := recordresultstest.OpenResults(recordresults.OpenOptions{
			Prefix: "records", ConnectionName: "fixture", Settings: recordresultstest.LocalSettings(recordstore.BackendSQLite),
			Register: func(registry *recordresults.Registry) error {
				return recordresults.RegisterResultType(registry, recordresults.ResultType[recordresultstest.SampleEvent]{
					Kind: "sample_event", Title: "Sample events",
				})
			},
		})

		Expect(results.Registry.PresentKind(ctx, "sample_event", []query.ColumnDef{{Name: "message", Label: "Message"}})).
			To(MatchError(ContainSubstring("a result type declares it")))
	})
})
