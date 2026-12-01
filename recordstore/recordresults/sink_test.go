// Specs for RecordSink: a query execution streams its rows into one stream of
// a dynamic kind, past what the execution's own result keeps.
package recordresults_test

import (
	"context"
	"database/sql"
	"iter"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/recordresults"
	"github.com/flanksource/commons-db/recordstore/recordresults/recordresultstest"
)

// spanProvider pages rows natively, a page per request, as a span store does.
type spanProvider struct {
	typ  string
	rows []query.Row
}

func (p *spanProvider) Type() string                  { return p.typ }
func (p *spanProvider) PagingModes() query.PagingMode { return query.PagingOffset }
func (p *spanProvider) Execute(dbcontext.Context, query.ProviderRequest) ([]query.Row, error) {
	return p.rows, nil
}

func (p *spanProvider) Pages(_ dbcontext.Context, _ query.ProviderRequest, page query.PageRequest) iter.Seq2[query.Page, error] {
	return func(yield func(query.Page, error) bool) {
		for start := page.Offset; ; start += page.Limit {
			end := min(start+page.Limit, len(p.rows))
			more := end < len(p.rows)
			if !yield(query.Page{Rows: p.rows[start:end], HasMore: more}, nil) || !more {
				return
			}
		}
	}
}

func spans(n int, status any) []query.Row {
	rows := make([]query.Row, n)
	for i := range rows {
		rows[i] = query.Row{"id": i, "system.unique.id": "suid", "response.status_code": status}
	}
	return rows
}

func spanProfile(providerType string) query.Profile {
	return query.Profile{
		Name: "spans", Provider: query.ProviderConfig{Type: providerType}, Order: query.Order{{Column: "id", Unique: true}},
		Limits:  &query.RowLimits{MaxExportRows: 5},
		Columns: []query.ColumnDef{{Name: "id", Type: query.ColumnTypeNumber}, {Name: "input.xml"}},
	}
}

var _ = Describe("RecordSink", func() {
	var results *recordresults.Results
	ctx := dbcontext.New()

	BeforeEach(func() {
		results = recordresultstest.OpenResults(recordresults.OpenOptions{
			Prefix: "records", ConnectionName: "fixture", Settings: recordresultstest.LocalSettings(recordstore.BackendSQLite),
			Register: func(*recordresults.Registry) error { return nil },
		})
	})

	recordFrom := func(provider *spanProvider, kind, stream string, threshold int) (*query.Result, recordresults.Recorded, error) {
		query.RegisterProvider(provider)
		sink, err := results.RecordSink(kind, stream)
		Expect(err).ToNot(HaveOccurred())
		result, err := query.Execute(query.WithRowSink(ctx, sink, query.RowSinkOptions{Threshold: threshold}), spanProfile(provider.typ))
		return result, sink.Recorded(), err
	}
	record := func(provider *spanProvider, kind, stream string) (*query.Result, recordresults.Recorded, error) {
		return recordFrom(provider, kind, stream, 0)
	}

	selectAll := func(statement string) []map[string]any {
		connection, err := results.Registry.ResolveConnection(ctx, "connection://records/fixture")
		Expect(err).ToNot(HaveOccurred())
		client, err := sql.Open("sqlite", connection.URL)
		Expect(err).ToNot(HaveOccurred())
		defer func() { Expect(client.Close()).To(Succeed()) }()
		rows, err := client.Query(statement)
		Expect(err).ToNot(HaveOccurred())
		defer func() { Expect(rows.Close()).To(Succeed()) }()
		columns, err := rows.Columns()
		Expect(err).ToNot(HaveOccurred())
		var all []map[string]any
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			Expect(rows.Scan(pointers...)).To(Succeed())
			row := map[string]any{}
			for i, column := range columns {
				row[column] = values[i]
			}
			all = append(all, row)
		}
		return all
	}

	It("holds every row of a multi-page read past the export ceiling while the result keeps none", func() {
		result, recorded, err := record(&spanProvider{typ: "sink-spans", rows: spans(2500, 202)}, "sent", "run-1:sent")

		Expect(err).ToNot(HaveOccurred())
		Expect([]any{len(result.Rows), result.Recorded, result.RowCount}).To(Equal([]any{0, true, int64(2500)}))
		Expect(recorded).To(Equal(recordresults.Recorded{Kind: "sent", Stream: "run-1:sent", Rows: 2500}))
		Expect(selectAll(`SELECT count(*) AS n, count(DISTINCT system_unique_id) AS ids, max(response_status_code) AS status
			FROM records_sent WHERE stream_id = 'run-1:sent'`)).
			To(Equal([]map[string]any{{"n": int64(2500), "ids": int64(1), "status": int64(202)}}))
	})

	It("creates no stream, table or profile for a result smaller than the threshold", func() {
		result, recorded, err := recordFrom(&spanProvider{typ: "sink-small", rows: spans(4, 200)}, "small", "run-1:small", 5)

		Expect(err).ToNot(HaveOccurred())
		Expect([]any{len(result.Rows), result.Recorded, recorded.Rows}).To(Equal([]any{4, false, int64(0)}))
		Expect(selectAll(`SELECT name FROM sqlite_master WHERE name = 'records_small'`)).To(BeEmpty())
		Expect(profileNames(results.Registry)).ToNot(ContainElement("records/small"))
	})

	It("creates the kind's table with its declared columns when the read returns no row", func() {
		_, recorded, err := record(&spanProvider{typ: "sink-none"}, "callbacks", "run-1:callbacks")

		Expect(err).ToNot(HaveOccurred())
		Expect(recorded.Rows).To(BeZero())
		Expect(selectAll(`SELECT id, input_xml FROM records_callbacks`)).To(BeEmpty())
	})

	It("replaces the stream on each execution, so a re-run holds only its last read", func() {
		_, _, err := record(&spanProvider{typ: "sink-first", rows: spans(7, 200)}, "polled", "run-1:polled")
		Expect(err).ToNot(HaveOccurred())

		_, recorded, err := record(&spanProvider{typ: "sink-second", rows: spans(3, 200)}, "polled", "run-1:polled")

		Expect(err).ToNot(HaveOccurred())
		Expect(recorded.Rows).To(Equal(int64(3)))
		Expect(selectAll(`SELECT count(*) AS n FROM records_polled WHERE stream_id = 'run-1:polled'`)).
			To(Equal([]map[string]any{{"n": int64(3)}}))
	})

	It("refuses a value of another type than its column's, naming the column and both types", func() {
		rows := append(spans(2, 200), spans(1, "OK")...)

		_, _, err := record(&spanProvider{typ: "sink-mixed", rows: rows}, "mixed", "run-1:mixed")

		Expect(err).To(MatchError(recordstore.ErrSchemaMismatch))
		Expect(err).To(MatchError(And(ContainSubstring(`"response.status_code"`), ContainSubstring("string"), ContainSubstring("number"))))
	})

	It("serves the recorded kind as a result profile, and a re-run with the same columns keeps it", func() {
		_, _, err := record(&spanProvider{typ: "sink-listed", rows: spans(3, 200)}, "sent", "run-1:sent")
		Expect(err).ToNot(HaveOccurred())
		_, _, err = record(&spanProvider{typ: "sink-listed-again", rows: spans(2, 200)}, "sent", "run-2:sent")
		Expect(err).ToNot(HaveOccurred())

		Expect(profileNames(results.Registry)).To(Equal([]string{"records/sent", "records/sent/streams"}))
		Expect(results.Registry.ResultTypes()).To(Equal([]recordresults.RegisteredResultType{
			{Kind: "sent", Title: "sent", Profile: "records/sent", Streams: "records/sent/streams"},
		}))
	})

	It("adds a column a later recording of the kind declares, keeping the rows recorded before", func() {
		_, _, err := record(&spanProvider{typ: "sink-narrow", rows: spans(1, 200)}, "narrow", "run-1:narrow")
		Expect(err).ToNot(HaveOccurred())

		provider := &spanProvider{typ: "sink-widened", rows: []query.Row{{"id": 7, "retries": 2, "firstTime": "2026-01-02"}}}
		query.RegisterProvider(provider)
		widened := spanProfile(provider.typ)
		widened.Columns = append(widened.Columns,
			query.ColumnDef{Name: "retries", Type: query.ColumnTypeNumber, Label: "Retries"}, query.ColumnDef{Name: "firstTime", Label: "First attempt"})
		sink, err := results.RecordSink("narrow", "run-2:narrow")
		Expect(err).ToNot(HaveOccurred())
		_, err = query.Execute(query.WithRowSink(ctx, sink, query.RowSinkOptions{}), widened)
		Expect(err).ToNot(HaveOccurred())

		Expect(selectAll(`SELECT stream_id, retries, firstTime FROM records_narrow ORDER BY stream_id`)).To(Equal([]map[string]any{
			{"stream_id": "run-1:narrow", "retries": nil, "firstTime": nil},
			{"stream_id": "run-2:narrow", "retries": int64(2), "firstTime": "2026-01-02"},
		}))
		served, err := results.Registry.Get(ctx, "records/narrow")
		Expect(err).ToNot(HaveOccurred())
		labels := map[string]string{}
		for _, column := range served.Columns {
			labels[column.Name] = column.Label
		}
		Expect(labels).To(And(HaveKeyWithValue("retries", "Retries"), HaveKeyWithValue("firstTime", "First attempt")))
	})

	It("refuses to record a kind again with a column of another type than its recording's", func() {
		_, _, err := record(&spanProvider{typ: "sink-retyped", rows: spans(1, 200)}, "retyped", "run-1:retyped")
		Expect(err).ToNot(HaveOccurred())

		Expect(results.Registry.RecordKind("retyped", []query.ColumnDef{{Name: "id", Type: query.ColumnTypeString}})).
			To(MatchError(And(ContainSubstring(`"retyped"`), ContainSubstring("id:string"))))
	})

	It("refuses a kind no table could be named after", func() {
		_, err := results.RecordSink("send-1", "run-1:send-1")

		Expect(err).To(MatchError(ContainSubstring("send-1")))
	})
})

// profileNames are the names of every profile registry serves.
func profileNames(registry *recordresults.Registry) []string {
	GinkgoHelper()
	profiles, err := registry.List(context.Background())
	Expect(err).ToNot(HaveOccurred())
	names := make([]string, len(profiles))
	for i, profile := range profiles {
		names[i] = profile.Name
	}
	return names
}

var _ = Describe("a store reopened with RecordedKinds", func() {
	ctx := dbcontext.New()
	recordOptions := func(settings recordstore.Settings) recordresults.OpenOptions {
		return recordresults.OpenOptions{
			Prefix: "records", ConnectionName: "fixture", Settings: settings, RecordedKinds: true,
			Register: func(*recordresults.Registry) error { return nil },
		}
	}

	It("serves every kind a sink recorded before it, with each column the rows brought", func() {
		settings := recordresultstest.LocalSettings(recordstore.BackendSQLite)
		first, err := recordresults.Open(recordOptions(settings))
		Expect(err).ToNot(HaveOccurred())
		query.RegisterProvider(&spanProvider{typ: "reopen-spans", rows: spans(4, 200)})
		sink, err := first.RecordSink("sent", "run-1:sent")
		Expect(err).ToNot(HaveOccurred())
		_, err = query.Execute(query.WithRowSink(ctx, sink, query.RowSinkOptions{}), spanProfile("reopen-spans"))
		Expect(err).ToNot(HaveOccurred())
		Expect(first.Close()).To(Succeed())

		reopened := recordresultstest.OpenResults(recordOptions(settings))

		Expect(profileNames(reopened.Registry)).To(Equal([]string{"records/sent", "records/sent/streams"}))
		profile, err := reopened.Registry.Get(ctx, "records/sent")
		Expect(err).ToNot(HaveOccurred())
		var columns []string
		for _, column := range profile.Columns {
			columns = append(columns, column.Name)
		}
		Expect(columns).To(ConsistOf("seq", "id", "input.xml", "system.unique.id", "response.status_code", "stream_id"))
	})

	It("lets a sink record a reopened kind again with the columns it was recorded with", func() {
		settings := recordresultstest.LocalSettings(recordstore.BackendSQLite)
		first, err := recordresults.Open(recordOptions(settings))
		Expect(err).ToNot(HaveOccurred())
		query.RegisterProvider(&spanProvider{typ: "rerecord-spans", rows: spans(2, 200)})
		sink, err := first.RecordSink("sent", "run-1:sent")
		Expect(err).ToNot(HaveOccurred())
		_, err = query.Execute(query.WithRowSink(ctx, sink, query.RowSinkOptions{}), spanProfile("rerecord-spans"))
		Expect(err).ToNot(HaveOccurred())
		Expect(first.Close()).To(Succeed())

		reopened := recordresultstest.OpenResults(recordOptions(settings))
		sink, err = reopened.RecordSink("sent", "run-2:sent")
		Expect(err).ToNot(HaveOccurred())
		_, err = query.Execute(query.WithRowSink(ctx, sink, query.RowSinkOptions{}), spanProfile("rerecord-spans"))

		Expect(err).ToNot(HaveOccurred())
		Expect(sink.Recorded().Rows).To(Equal(int64(2)))
	})

	It("refuses RecordedKinds over a store with no catalog of its own", func() {
		options := recordOptions(recordresultstest.LocalSettings(recordstore.BackendNDJSON))

		_, err := recordresults.Open(options)

		Expect(err).To(MatchError(ContainSubstring("RecordedKinds")))
	})
})

var _ query.RowSink = (*recordresults.RecordSink)(nil)
