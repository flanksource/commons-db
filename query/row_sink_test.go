package query_test

import (
	gocontext "context"
	"errors"
	"iter"

	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// collectingSink is a query.RowSink that keeps what it was given, page by page.
type collectingSink struct {
	columns   []query.ColumnDef
	writes    [][]query.Row
	opened    int
	closed    int
	truncated bool
}

func (s *collectingSink) Open(_ gocontext.Context, columns []query.ColumnDef) error {
	s.opened++
	s.columns = columns
	return nil
}

func (s *collectingSink) Write(_ gocontext.Context, rows []query.Row) error {
	s.writes = append(s.writes, rows)
	return nil
}

func (s *collectingSink) Close(_ gocontext.Context, truncated bool) error {
	s.closed++
	s.truncated = truncated
	return nil
}

func (s *collectingSink) rows() []query.Row {
	var all []query.Row
	for _, write := range s.writes {
		all = append(all, write...)
	}
	return all
}

// wholeProvider has no Pages: the engine slices its one result.
type wholeProvider struct {
	typ  string
	rows []query.Row
}

func (w *wholeProvider) Type() string { return w.typ }

func (w *wholeProvider) Execute(context.Context, query.ProviderRequest) ([]query.Row, error) {
	return w.rows, nil
}

// programProvider answers like a SQL program: one page whose rows are its
// last result set, beside the batches that returned them.
type programProvider struct {
	typ         string
	rows        []query.Row
	terminalErr error
}

func (p *programProvider) Type() string                  { return p.typ }
func (p *programProvider) PagingModes() query.PagingMode { return query.PagingOffset }
func (p *programProvider) Execute(context.Context, query.ProviderRequest) ([]query.Row, error) {
	return p.rows, nil
}

func (p *programProvider) Pages(context.Context, query.ProviderRequest, query.PageRequest) iter.Seq2[query.Page, error] {
	return func(yield func(query.Page, error) bool) {
		if yield(query.Page{Rows: p.rows, Batches: []query.BatchResult{{Index: 1, Run: 1, ResultSets: [][]query.Row{p.rows}}}}, nil) && p.terminalErr != nil {
			yield(query.Page{}, p.terminalErr)
		}
	}
}

// warnedProvider warns on its first page and fails on its second.
type warnedProvider struct {
	wholeProvider
	warnings []query.Warning
	err      error
}

func (*warnedProvider) PagingModes() query.PagingMode { return query.PagingOffset }

func (w *warnedProvider) Pages(context.Context, query.ProviderRequest, query.PageRequest) iter.Seq2[query.Page, error] {
	return func(yield func(query.Page, error) bool) {
		if yield(query.Page{Rows: w.rows, Warnings: w.warnings, HasMore: true}, nil) {
			yield(query.Page{}, w.err)
		}
	}
}

var _ = Describe("WithRowSink", func() {
	ctx := context.New()
	const pageSize = 25

	sinkProfile := func(providerType string) query.Profile {
		profile := pagedProfile("sink", providerType)
		profile.Query = "select id from spans"
		profile.Limits = &query.RowLimits{PageSize: pageSize, MaxPageSize: pageSize}
		profile.Columns = []query.ColumnDef{{Name: "id", Type: query.ColumnTypeNumber}, {Name: "double", Type: query.ColumnTypeNumber, CEL: "row.id * 2"}}
		return profile
	}
	execute := func(providerType string, threshold int) (*query.Result, *collectingSink, error) {
		sink := &collectingSink{}
		result, err := query.Execute(query.WithRowSink(ctx, sink, query.RowSinkOptions{Threshold: threshold}), sinkProfile(providerType))
		return result, sink, err
	}

	It("returns a result smaller than the threshold as rows and never opens the sink", func() {
		query.RegisterProvider(&cappedProvider{typ: "sink-below", rows: rows(99)})

		result, sink, err := execute("sink-below", 100)

		Expect(err).ToNot(HaveOccurred())
		Expect(result.Rows).To(HaveLen(99))
		Expect(result.Rows[98]).To(Equal(query.Row{"id": 98, "double": int64(196)}), "buffered rows still run the column transforms")
		Expect(result.Recorded).To(BeFalse())
		Expect([]int{sink.opened, sink.closed, len(sink.writes)}).To(Equal([]int{0, 0, 0}), "nothing is created for a small result")
	})

	It("records a result reaching the threshold, a page at a time, and returns no rows", func() {
		const total = 1000
		query.RegisterProvider(&cappedProvider{typ: "sink-at", rows: rows(total)})

		result, sink, err := execute("sink-at", 100)

		Expect(err).ToNot(HaveOccurred())
		Expect(result.Rows).To(BeEmpty())
		Expect([]any{result.Recorded, result.RowCount, result.Columns, result.Truncated}).To(Equal([]any{true, int64(total), []string{"id", "double"}, false}))
		recorded := sink.rows()
		Expect(recorded).To(HaveLen(total))
		Expect(recorded[total-1]).To(Equal(query.Row{"id": total - 1, "double": int64(2 * (total - 1))}))
		for _, write := range sink.writes[1:] {
			Expect(len(write)).To(BeNumerically("<=", pageSize), "every page after the flush is the profile's page size")
		}
		Expect([]int{sink.opened, sink.closed}).To(Equal([]int{1, 1}))
	})

	It("opens the sink before the first page under threshold 0, so even an empty result declares its columns", func() {
		query.RegisterProvider(&cappedProvider{typ: "sink-zero"})

		result, sink, err := execute("sink-zero", 0)

		Expect(err).ToNot(HaveOccurred())
		Expect([]any{result.Recorded, result.RowCount, len(result.Rows)}).To(Equal([]any{true, int64(0), 0}))
		Expect([]int{sink.opened, sink.closed}).To(Equal([]int{1, 1}))
		Expect(sink.columns).To(HaveLen(2))
	})

	It("never opens the sink under threshold -1", func() {
		query.RegisterProvider(&cappedProvider{typ: "sink-never", rows: rows(300)})

		result, sink, err := execute("sink-never", -1)

		Expect(err).ToNot(HaveOccurred())
		Expect([]any{len(result.Rows), result.Recorded}).To(Equal([]any{300, false}))
		Expect(sink.opened).To(BeZero())
	})

	It("stops a walk at maxExportRows below the threshold, returning the rows truncated and recording none", func() {
		query.RegisterProvider(&cappedProvider{typ: "sink-limit", rows: rows(300)})
		profile := sinkProfile("sink-limit")
		profile.Limits.MaxExportRows = 20
		sink := &collectingSink{}

		result, err := query.Execute(query.WithRowSink(ctx, sink, query.RowSinkOptions{Threshold: 100}), profile)

		Expect(err).ToNot(HaveOccurred())
		Expect([]any{len(result.Rows), result.Truncated, result.Recorded, sink.opened}).To(Equal([]any{20, true, false, 0}))
	})

	It("returns a terminal error at maxExportRows below the recording threshold", func() {
		const ceiling = 20
		terminalErr := errors.New("provider failed after yielding its final page")
		query.RegisterProvider(&programProvider{typ: "sink-terminal-error", rows: rows(ceiling), terminalErr: terminalErr})
		profile := sinkProfile("sink-terminal-error")
		profile.Limits.MaxExportRows = ceiling
		sink := &collectingSink{}

		_, err := query.Execute(query.WithRowSink(ctx, sink, query.RowSinkOptions{Threshold: 100}), profile)

		Expect(err).To(MatchError(terminalErr))
		Expect(sink.opened).To(BeZero())
	})

	It("keeps the warnings of what it recorded before the read failed", func() {
		terminalErr := errors.New("the second page failed")
		warnings := []query.Warning{{Source: "spans", Message: "one shard did not answer"}}
		query.RegisterProvider(&warnedProvider{wholeProvider: wholeProvider{typ: "sink-warned-error", rows: rows(20)}, warnings: warnings, err: terminalErr})

		result, _, err := execute("sink-warned-error", 0)

		Expect(err).To(MatchError(terminalErr))
		Expect(result.Recorded).To(BeTrue())
		Expect(result.Warnings).To(Equal(warnings))
	})

	It("bounds the read at Limit before the threshold decides, in both modes", func() {
		query.RegisterProvider(&cappedProvider{typ: "sink-bounded", rows: rows(10_000)})

		keptSink := &collectingSink{}
		kept, err := query.Execute(query.WithRowSink(ctx, keptSink, query.RowSinkOptions{Threshold: 100, Limit: 20}), sinkProfile("sink-bounded"))
		Expect(err).ToNot(HaveOccurred())
		Expect([]any{len(kept.Rows), kept.Truncated, kept.Recorded, keptSink.opened}).To(Equal([]any{20, true, false, 0}))

		sink := &collectingSink{}
		recorded, err := query.Execute(query.WithRowSink(ctx, sink, query.RowSinkOptions{Threshold: 100, Limit: 130}), sinkProfile("sink-bounded"))
		Expect(err).ToNot(HaveOccurred())
		Expect([]any{recorded.Recorded, recorded.RowCount, recorded.Truncated, len(sink.rows())}).To(Equal([]any{true, int64(130), true, 130}))
	})

	It("refuses a threshold below -1", func() {
		query.RegisterProvider(&cappedProvider{typ: "sink-bad", rows: rows(1)})

		_, _, err := execute("sink-bad", -2)

		Expect(err).To(MatchError(ContainSubstring("threshold -2")))
	})

	It("tells the sink the provider capped its own read", func() {
		query.RegisterProvider(&cappedProvider{typ: "sink-capped", rows: rows(30), cap: 20})

		result, sink, err := execute("sink-capped", 0)

		Expect(err).ToNot(HaveOccurred())
		Expect(sink.rows()).To(HaveLen(20))
		Expect([]bool{sink.truncated, result.Truncated}).To(Equal([]bool{true, true}))
	})

	It("writes a provider without Pages to the sink in page-sized chunks", func() {
		query.RegisterProvider(&wholeProvider{typ: "sink-whole", rows: rows(110)})

		result, sink, err := execute("sink-whole", 0)

		Expect(err).ToNot(HaveOccurred())
		Expect(result.RowCount).To(Equal(int64(110)))
		Expect(sink.writes).To(HaveLen(5))
		for _, write := range sink.writes {
			Expect(len(write)).To(BeNumerically("<=", pageSize))
		}
	})

	It("refuses a SQL program whose rows reach the threshold, naming its query", func() {
		query.RegisterProvider(&programProvider{typ: "sink-program", rows: rows(150)})

		_, sink, err := execute("sink-program", 100)

		Expect(err).To(MatchError(And(ContainSubstring("SQL program"), ContainSubstring("select id from spans"))))
		Expect(sink.opened).To(BeZero())
	})

	It("keeps a SQL program smaller than the threshold as rows and batches", func() {
		query.RegisterProvider(&programProvider{typ: "sink-small-program", rows: rows(3)})

		result, _, err := execute("sink-small-program", 100)

		Expect(err).ToNot(HaveOccurred())
		Expect([]int{len(result.Rows), len(result.Batches)}).To(Equal([]int{3, 1}))
	})

	It("refuses a top: profile, whose sort needs the whole result before the first row is final", func() {
		query.RegisterProvider(&cappedProvider{typ: "sink-top", rows: rows(3)})
		profile := sinkProfile("sink-top")
		profile.Top = &query.TopSpec{SortBy: "id", Limit: 2}

		_, err := query.Execute(query.WithRowSink(ctx, &collectingSink{}, query.RowSinkOptions{}), profile)

		Expect(err).To(MatchError(ContainSubstring("top")))
	})
})
