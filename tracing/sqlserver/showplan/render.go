package showplan

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/api"
)

// Terminal rendering for a parsed plan: a statement summary line, then the
// operator tree with per-node IO and timing aligned into columns. Anything that
// would otherwise be lost — a seek expanding into many scans, LOB reads, a
// large estimate/actual gap — gets a continuation line under its operator.

const (
	// maxLabelWidth caps the operator column so a deep tree with long index
	// names cannot push the metrics off screen. Labels longer than this are
	// truncated rather than allowed to break the alignment of every other row.
	maxLabelWidth = 64
	// skewThreshold is the estimate/actual ratio worth flagging. Below ~10x the
	// optimizer's guess is close enough not to be the story.
	skewThreshold = 10
	// maxStatsLines bounds the statistics-used block; a parallel plan can
	// consult dozens.
	maxStatsLines = 8
	// maxWaitLines keeps the wait block to the ones that dominate.
	maxWaitLines = 5
)

// Pretty renders the plan: summary header, operator tree with IO/timings, then
// warnings, missing indexes, statistics and waits.
func (p *QueryPlan) Pretty() api.Text {
	if p == nil {
		return clicky.Text("")
	}
	t := clicky.Text("")
	for i := range p.Statements {
		if i > 0 {
			t = t.NewLine()
		}
		t = p.Statements[i].appendTo(t)
	}
	for _, s := range p.Stats {
		t = t.Append(s, "text-gray-500").NewLine()
	}
	return t
}

func (s *PlanStatement) appendTo(t api.Text) api.Text {
	t = t.Append("Query Plan", "text-cyan-600 font-bold")
	if summary := s.summary(); summary != "" {
		t = t.Append("   "+summary, "text-gray-500")
	}
	t = t.NewLine().NewLine()

	ops := s.Operators()
	labels := make([]string, len(ops))
	width := 0
	for i, f := range ops {
		labels[i] = strings.Repeat("  ", f.Depth+1) + operatorLabel(f.Op)
		if n := utf8.RuneCountInString(labels[i]); n > width {
			width = n
		}
	}
	if width > maxLabelWidth {
		width = maxLabelWidth
	}

	for i, f := range ops {
		t = t.Append(padRight(truncate(labels[i], width), width)).
			Append(strings.TrimRight(operatorMetrics(f.Op), " "), "text-gray-500").
			NewLine()
		for _, detail := range operatorDetails(f.Op) {
			t = t.Append(strings.Repeat(" ", width)+"  "+detail, "text-yellow-600").NewLine()
		}
	}

	return s.appendDiagnostics(t)
}

// summary is the statement-level header: what the whole statement cost.
func (s *PlanStatement) summary() string {
	var parts []string
	if ts := s.TimeStats; ts != nil {
		parts = append(parts, fmt.Sprintf("elapsed %dms", ts.ElapsedMs), fmt.Sprintf("cpu %dms", ts.CPUMs))
	}
	if reads := s.TotalLogicalReads(); reads > 0 {
		parts = append(parts, groupDigits(reads)+" reads")
	}
	if s.Root != nil && s.Root.Estimate.SubtreeCost > 0 {
		parts = append(parts, fmt.Sprintf("cost %.4f", s.Root.Estimate.SubtreeCost))
	}
	if mg := s.MemoryGrant; mg != nil && mg.GrantedKB > 0 {
		parts = append(parts, "grant "+formatKB(mg.GrantedKB))
	}
	if s.DegreeOfParallelism > 1 {
		parts = append(parts, fmt.Sprintf("dop %d", s.DegreeOfParallelism))
	}
	if s.CompileTimeMs > 0 {
		parts = append(parts, fmt.Sprintf("compile %dms", s.CompileTimeMs))
	}
	// A plan the optimizer stopped searching for early is not the best one it
	// could have found — that changes how much the shape below is worth trusting.
	if s.EarlyAbortReason != "" {
		parts = append(parts, "early abort: "+s.EarlyAbortReason)
	}
	return strings.Join(parts, "  ")
}

func operatorLabel(op *PlanOperator) string {
	label := op.Physical
	if op.Object != "" {
		label += " " + op.Object
	}
	return label
}

// operatorMetrics is the aligned rows/reads/time trio. An estimated plan has no
// actuals, so it falls back to the estimate rather than printing zeros.
func operatorMetrics(op *PlanOperator) string {
	if op.Actual == nil {
		return fmt.Sprintf("  %14s  %14s  %8s", formatRows(op.Estimate.Rows)+" est", "", "")
	}
	a := op.Actual
	readCol := "—"
	if reads := a.LogicalReads + a.LobLogicalReads; reads > 0 {
		readCol = groupDigits(reads) + " reads"
	}
	return fmt.Sprintf("  %14s  %14s  %8s",
		groupDigits(a.Rows)+" rows",
		readCol,
		fmt.Sprintf("%dms", a.ElapsedMs))
}

// operatorDetails returns the continuation lines for anything the three metric
// columns cannot carry.
func operatorDetails(op *PlanOperator) []string {
	var out []string
	if a := op.Actual; a != nil {
		// Scans above executions means the seek predicate expanded into several
		// ranges per execution — the multiplier behind an otherwise innocent
		// "Index Seek" doing enormous IO.
		if a.Scans > a.Executions && a.Executions > 0 {
			out = append(out, fmt.Sprintf("%s scans over %s executions",
				groupDigits(a.Scans), groupDigits(a.Executions)))
		}
		if a.LobLogicalReads > 0 {
			out = append(out, groupDigits(a.LobLogicalReads)+" LOB reads")
		}
		// Only worth saying when the threads did more CPU work than the operator
		// took in wall-clock — that is the parallel speedup. Reporting "9
		// threads, cpu 0ms" on every exchange operator is noise.
		if a.Threads > 1 && a.CPUMs > a.ElapsedMs {
			out = append(out, fmt.Sprintf("cpu %dms across %d threads", a.CPUMs, a.Threads))
		}
	}
	for _, d := range operatorDiagnostics(op) {
		if d.Kind == DiagnosticEstimateSkew {
			out = append(out, d.Message)
			continue
		}
		out = append(out, "⚠ "+d.Message)
	}
	return out
}

func (s *PlanStatement) appendDiagnostics(t api.Text) api.Text {
	diagnostics := s.statementDiagnostics()
	for _, d := range diagnostics {
		t = t.NewLine().Append("⚠ "+d.Message, "text-yellow-600")
	}
	if stale := staleStats(s.StatsUsed); len(stale) > 0 {
		t = t.NewLine().Append("statistics:", "text-gray-500")
		for i, st := range stale {
			if i >= maxStatsLines {
				t = t.NewLine().Append(fmt.Sprintf("  +%d more", len(stale)-maxStatsLines), "text-gray-500")
				break
			}
			t = t.NewLine().Append("  "+statsUsedText(st), "text-gray-500")
		}
	}
	for _, w := range topWaits(s.Waits) {
		t = t.NewLine().Append(fmt.Sprintf("wait %s %dms (%s)", w.Type, w.TimeMs, groupDigits(w.Count)), "text-gray-500")
	}
	if len(diagnostics) > 0 || len(s.Waits) > 0 || len(s.StatsUsed) > 0 {
		t = t.NewLine()
	}
	return t
}

func warningText(w PlanWarning) string {
	if w.Detail == "" {
		return w.Kind
	}
	return w.Kind + " — " + w.Detail
}

func MissingIndexText(mi MissingIndex) string {
	name := mi.Table
	if mi.Schema != "" {
		name = mi.Schema + "." + mi.Table
	}
	var parts []string
	if len(mi.EqualityColumns) > 0 {
		parts = append(parts, "equality: "+strings.Join(mi.EqualityColumns, ", "))
	}
	if len(mi.InequalityColumns) > 0 {
		parts = append(parts, "inequality: "+strings.Join(mi.InequalityColumns, ", "))
	}
	if len(mi.IncludedColumns) > 0 {
		parts = append(parts, "include: "+strings.Join(mi.IncludedColumns, ", "))
	}
	out := name
	if mi.Impact > 0 {
		out += fmt.Sprintf(" (impact %.1f%%)", mi.Impact)
	}
	if len(parts) > 0 {
		out += " — " + strings.Join(parts, "; ")
	}
	return out
}

func statsUsedText(s PlanStatsUsed) string {
	out := fmt.Sprintf("%s on %s", s.Statistics, s.Table)
	if s.ModificationCount > 0 {
		out += fmt.Sprintf(", %s modifications", groupDigits(s.ModificationCount))
	}
	if s.SamplingPercent > 0 && s.SamplingPercent < 100 {
		out += fmt.Sprintf(", %.1f%% sampled", s.SamplingPercent)
	}
	if s.LastUpdate != "" {
		out += ", updated " + s.LastUpdate
	}
	return out
}

// staleStats keeps the statistics worth reading about: ones with rows changed
// since the last update, or sampled at less than full. Untouched, fully-sampled
// statistics tell you nothing.
func staleStats(all []PlanStatsUsed) []PlanStatsUsed {
	var out []PlanStatsUsed
	for _, s := range all {
		if s.ModificationCount > 0 || (s.SamplingPercent > 0 && s.SamplingPercent < 100) {
			out = append(out, s)
		}
	}
	return out
}

// topWaits drops the zero-time waits that every plan carries and puts the
// longest first — the wait that dominates is the one worth reading.
func topWaits(all []PlanWait) []PlanWait {
	var out []PlanWait
	for _, w := range all {
		if w.TimeMs > 0 {
			out = append(out, w)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TimeMs > out[j].TimeMs })
	if len(out) > maxWaitLines {
		out = out[:maxWaitLines]
	}
	return out
}

// truncate keeps the label prefix and reserves a character for the ellipsis.
func truncate(s string, width int) string {
	if utf8.RuneCountInString(s) <= width || width < 4 {
		return s
	}
	return string([]rune(s)[:width-1]) + "…"
}

func padRight(s string, width int) string {
	n := utf8.RuneCountInString(s)
	if n >= width {
		return s
	}
	return s + strings.Repeat(" ", width-n)
}

func formatRows(n float64) string {
	if n >= 1 || n == 0 {
		return groupDigits(int64(n + 0.5))
	}
	return strconv.FormatFloat(n, 'g', 2, 64)
}

func formatKB(kb int64) string {
	if kb >= 1024 {
		return fmt.Sprintf("%.1fMB", float64(kb)/1024)
	}
	return fmt.Sprintf("%dKB", kb)
}

// groupDigits renders an integer with thousands separators, because the numbers
// that matter here (64,292 reads) are unreadable without them.
func groupDigits(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var b strings.Builder
	for i := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(s[i])
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}
