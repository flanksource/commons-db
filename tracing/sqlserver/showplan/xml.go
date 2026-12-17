package showplan

import (
	"encoding/xml"
	"fmt"
	"strings"
)

// ShowPlanXML decoding. The structs below mirror only the subset of the schema
// that showplan_types.go exposes.
//
// Child RelOps are reached through a catch-all `,any` wrapper rather than by
// enumerating every container element (NestedLoops, Sort, Hash, Top, …). The
// same wrapper also picks up the Object and Predicate that those containers
// carry, so a new container type needs no new code here.

type showPlanXML struct {
	XMLName xml.Name        `xml:"ShowPlanXML"`
	Batches []statementList `xml:"BatchSequence>Batch>Statements"`
}

type statementList struct {
	Items []struct {
		XMLName xml.Name
		stmtSimpleXML
		Then *statementList `xml:"Then>Statements"`
		Else *statementList `xml:"Else>Statements"`
	} `xml:",any"`
}

type stmtSimpleXML struct {
	Text             string        `xml:"StatementText,attr"`
	Type             string        `xml:"StatementType,attr"`
	OptmLevel        string        `xml:"StatementOptmLevel,attr"`
	EarlyAbortReason string        `xml:"StatementOptmEarlyAbortReason,attr"`
	QueryHash        string        `xml:"QueryHash,attr"`
	QueryPlanHash    string        `xml:"QueryPlanHash,attr"`
	QueryPlan        *queryPlanXML `xml:"QueryPlan"`
}

type queryPlanXML struct {
	DegreeOfParallelism int   `xml:"DegreeOfParallelism,attr"`
	CachedPlanSize      int64 `xml:"CachedPlanSize,attr"`
	CompileTime         int64 `xml:"CompileTime,attr"`
	CompileCPU          int64 `xml:"CompileCPU,attr"`

	MissingIndexes []missingIndexGroupXML `xml:"MissingIndexes>MissingIndexGroup"`
	MemoryGrant    *memoryGrantXML        `xml:"MemoryGrantInfo"`
	TimeStats      *queryTimeStatsXML     `xml:"QueryTimeStats"`
	Waits          []waitXML              `xml:"WaitStats>Wait"`
	StatsUsed      []statisticsInfoXML    `xml:"OptimizerStatsUsage>StatisticsInfo"`
	Parameters     []parameterXML         `xml:"ParameterList>ColumnReference"`
	Warnings       *warningsXML           `xml:"Warnings"`
	RelOp          *relOpXML              `xml:"RelOp"`
}

type queryTimeStatsXML struct {
	ElapsedTime int64 `xml:"ElapsedTime,attr"`
	CPUTime     int64 `xml:"CpuTime,attr"`
}

type memoryGrantXML struct {
	GrantedMemory   int64 `xml:"GrantedMemory,attr"`
	RequestedMemory int64 `xml:"RequestedMemory,attr"`
	MaxUsedMemory   int64 `xml:"MaxUsedMemory,attr"`
	GrantWaitTime   int64 `xml:"GrantWaitTime,attr"`
}

type waitXML struct {
	WaitType   string `xml:"WaitType,attr"`
	WaitTimeMs int64  `xml:"WaitTimeMs,attr"`
	WaitCount  int64  `xml:"WaitCount,attr"`
}

type statisticsInfoXML struct {
	Statistics        string  `xml:"Statistics,attr"`
	Table             string  `xml:"Table,attr"`
	LastUpdate        string  `xml:"LastUpdate,attr"`
	ModificationCount int64   `xml:"ModificationCount,attr"`
	SamplingPercent   float64 `xml:"SamplingPercent,attr"`
}

type parameterXML struct {
	Column        string `xml:"Column,attr"`
	CompiledValue string `xml:"ParameterCompiledValue,attr"`
	RuntimeValue  string `xml:"ParameterRuntimeValue,attr"`
}

type missingIndexGroupXML struct {
	Impact         float64           `xml:"Impact,attr"`
	MissingIndexes []missingIndexXML `xml:"MissingIndex"`
}

type missingIndexXML struct {
	Database     string           `xml:"Database,attr"`
	Schema       string           `xml:"Schema,attr"`
	Table        string           `xml:"Table,attr"`
	ColumnGroups []columnGroupXML `xml:"ColumnGroup"`
}

type columnGroupXML struct {
	Usage   string             `xml:"Usage,attr"`
	Columns []columnRefNameXML `xml:"Column"`
}

type columnRefNameXML struct {
	Name string `xml:"Name,attr"`
}

type warningsXML struct {
	SpillToTempDb []struct {
		SpillLevel int `xml:"SpillLevel,attr"`
	} `xml:"SpillToTempDb"`
	NoJoinPredicate         bool `xml:"NoJoinPredicate,attr"`
	UnmatchedIndexes        bool `xml:"UnmatchedIndexes,attr"`
	ColumnsWithNoStatistics []struct {
		Columns []struct {
			Table  string `xml:"Table,attr"`
			Column string `xml:"Column,attr"`
		} `xml:"ColumnReference"`
	} `xml:"ColumnsWithNoStatistics"`
	PlanAffectingConvert []struct {
		ConvertIssue string `xml:"ConvertIssue,attr"`
		Expression   string `xml:"Expression,attr"`
	} `xml:"PlanAffectingConvert"`
	MemoryGrantWarning []struct {
		Kind string `xml:"GrantWarningKind,attr"`
	} `xml:"MemoryGrantWarning"`
}

type relOpXML struct {
	NodeID            int     `xml:"NodeId,attr"`
	PhysicalOp        string  `xml:"PhysicalOp,attr"`
	LogicalOp         string  `xml:"LogicalOp,attr"`
	EstimateRows      float64 `xml:"EstimateRows,attr"`
	EstimatedRowsRead float64 `xml:"EstimatedRowsRead,attr"`
	EstimateIO        float64 `xml:"EstimateIO,attr"`
	EstimateCPU       float64 `xml:"EstimateCPU,attr"`
	AvgRowSize        int64   `xml:"AvgRowSize,attr"`
	EstSubtreeCost    float64 `xml:"EstimatedTotalSubtreeCost,attr"`
	TableCardinality  float64 `xml:"TableCardinality,attr"`
	Parallel          bool    `xml:"Parallel,attr"`

	RunTime  *runtimeInfoXML `xml:"RunTimeInformation"`
	Warnings *warningsXML    `xml:"Warnings"`
	Children []relOpWrapper  `xml:",any"`
}

// relOpWrapper captures whatever element contains an operator's children and
// details — the container name varies by operator type, so it is matched by
// `,any` on the parent and mined for the three things that matter.
type relOpWrapper struct {
	RelOps     []relOpXML    `xml:"RelOp"`
	Objects    []planObject  `xml:"Object"`
	Predicates []scalarOpXML `xml:"Predicate>ScalarOperator"`
}

type scalarOpXML struct {
	ScalarString string `xml:"ScalarString,attr"`
}

type planObject struct {
	Index string `xml:"Index,attr"`
	Table string `xml:"Table,attr"`
}

type runtimeInfoXML struct {
	Counters []runtimeCounterXML `xml:"RunTimeCountersPerThread"`
}

type runtimeCounterXML struct {
	Thread                 int    `xml:"Thread,attr"`
	ActualRows             int64  `xml:"ActualRows,attr"`
	ActualRowsRead         int64  `xml:"ActualRowsRead,attr"`
	ActualExecutions       int64  `xml:"ActualExecutions,attr"`
	ActualScans            int64  `xml:"ActualScans,attr"`
	ActualEndOfScans       int64  `xml:"ActualEndOfScans,attr"`
	ActualLogicalReads     int64  `xml:"ActualLogicalReads,attr"`
	ActualPhysicalReads    int64  `xml:"ActualPhysicalReads,attr"`
	ActualReadAheads       int64  `xml:"ActualReadAheads,attr"`
	ActualLobLogicalReads  int64  `xml:"ActualLobLogicalReads,attr"`
	ActualLobPhysicalReads int64  `xml:"ActualLobPhysicalReads,attr"`
	ActualLobReadAheads    int64  `xml:"ActualLobReadAheads,attr"`
	ActualElapsedms        int64  `xml:"ActualElapsedms,attr"`
	ActualCPUms            int64  `xml:"ActualCPUms,attr"`
	ActualExecutionMode    string `xml:"ActualExecutionMode,attr"`
}

// ParsePlan parses a ShowPlanXML payload into a QueryPlan. Callers that already
// hold plan XML — the estimated-plan endpoint, tooling — use this rather than
// re-implementing the decode.
func ParsePlan(planXML string) (*QueryPlan, error) {
	plan := &QueryPlan{RawXML: planXML}
	if err := parseShowPlan(planXML, plan); err != nil {
		return nil, err
	}
	return plan, nil
}

func parseShowPlan(planXML string, out *QueryPlan) error {
	var doc showPlanXML
	if err := xml.Unmarshal([]byte(planXML), &doc); err != nil {
		return fmt.Errorf("failed to parse ShowPlanXML: %w", err)
	}
	for _, batch := range doc.Batches {
		batch.appendTo(out)
	}
	return nil
}

func (list *statementList) appendTo(out *QueryPlan) {
	if list == nil {
		return
	}
	for _, stmt := range list.Items {
		if stmt.XMLName.Local == "StmtCond" {
			stmt.Then.appendTo(out)
			stmt.Else.appendTo(out)
			continue
		}
		if stmt.XMLName.Local != "StmtSimple" {
			continue
		}
		if stmt.QueryPlan == nil {
			out.Unplanned = append(out.Unplanned, stmt.Type)
			continue
		}
		out.Statements = append(out.Statements, buildStatement(stmt.stmtSimpleXML))
	}
}

func buildStatement(stmt stmtSimpleXML) PlanStatement {
	qp := stmt.QueryPlan
	out := PlanStatement{
		Text:                strings.TrimSpace(stmt.Text),
		Type:                stmt.Type,
		OptimizationLevel:   stmt.OptmLevel,
		EarlyAbortReason:    stmt.EarlyAbortReason,
		QueryHash:           stmt.QueryHash,
		QueryPlanHash:       stmt.QueryPlanHash,
		DegreeOfParallelism: qp.DegreeOfParallelism,
		CachedPlanSizeKB:    qp.CachedPlanSize,
		CompileTimeMs:       qp.CompileTime,
		CompileCPUMs:        qp.CompileCPU,
		Warnings:            collectWarnings(qp.Warnings),
	}
	if ts := qp.TimeStats; ts != nil {
		out.TimeStats = &PlanTimeStats{ElapsedMs: ts.ElapsedTime, CPUMs: ts.CPUTime}
	}
	if mg := qp.MemoryGrant; mg != nil && mg.GrantedMemory > 0 {
		out.MemoryGrant = &PlanMemory{
			GrantedKB:   mg.GrantedMemory,
			RequestedKB: mg.RequestedMemory,
			MaxUsedKB:   mg.MaxUsedMemory,
			GrantWaitMs: mg.GrantWaitTime,
		}
	}
	for _, w := range qp.Waits {
		out.Waits = append(out.Waits, PlanWait{Type: w.WaitType, TimeMs: w.WaitTimeMs, Count: w.WaitCount})
	}
	for _, s := range qp.StatsUsed {
		out.StatsUsed = append(out.StatsUsed, PlanStatsUsed{
			Statistics:        trimBrackets(s.Statistics),
			Table:             trimBrackets(s.Table),
			LastUpdate:        s.LastUpdate,
			ModificationCount: s.ModificationCount,
			SamplingPercent:   s.SamplingPercent,
		})
	}
	for _, p := range qp.Parameters {
		out.Parameters = append(out.Parameters, PlanParameter{
			Name:          trimBrackets(p.Column),
			CompiledValue: p.CompiledValue,
			RuntimeValue:  p.RuntimeValue,
		})
	}
	out.MissingIndexes = collectMissingIndexes(qp.MissingIndexes)
	if qp.RelOp != nil {
		root := buildOperator(*qp.RelOp)
		out.Root = &root
	}
	return out
}

func collectMissingIndexes(groups []missingIndexGroupXML) []MissingIndex {
	var out []MissingIndex
	for _, g := range groups {
		for _, mi := range g.MissingIndexes {
			idx := MissingIndex{
				Database: trimBrackets(mi.Database),
				Schema:   trimBrackets(mi.Schema),
				Table:    trimBrackets(mi.Table),
				Impact:   g.Impact,
			}
			for _, cg := range mi.ColumnGroups {
				names := make([]string, 0, len(cg.Columns))
				for _, c := range cg.Columns {
					names = append(names, trimBrackets(c.Name))
				}
				switch strings.ToUpper(cg.Usage) {
				case "EQUALITY":
					idx.EqualityColumns = append(idx.EqualityColumns, names...)
				case "INEQUALITY":
					idx.InequalityColumns = append(idx.InequalityColumns, names...)
				case "INCLUDE":
					idx.IncludedColumns = append(idx.IncludedColumns, names...)
				}
			}
			out = append(out, idx)
		}
	}
	return out
}

func collectWarnings(w *warningsXML) []PlanWarning {
	if w == nil {
		return nil
	}
	var out []PlanWarning
	for _, s := range w.SpillToTempDb {
		out = append(out, PlanWarning{Kind: "SpillToTempDb", Detail: fmt.Sprintf("level %d", s.SpillLevel)})
	}
	if w.NoJoinPredicate {
		out = append(out, PlanWarning{Kind: "NoJoinPredicate"})
	}
	for _, c := range w.ColumnsWithNoStatistics {
		for _, col := range c.Columns {
			out = append(out, PlanWarning{
				Kind:   "ColumnsWithNoStatistics",
				Detail: strings.TrimPrefix(trimBrackets(col.Table)+"."+trimBrackets(col.Column), "."),
			})
		}
	}
	for _, c := range w.PlanAffectingConvert {
		out = append(out, PlanWarning{
			Kind:   "PlanAffectingConvert",
			Detail: strings.TrimSpace(c.ConvertIssue + ": " + c.Expression),
		})
	}
	for _, m := range w.MemoryGrantWarning {
		out = append(out, PlanWarning{Kind: "MemoryGrantWarning", Detail: m.Kind})
	}
	if w.UnmatchedIndexes {
		out = append(out, PlanWarning{Kind: "UnmatchedIndexes"})
	}
	return out
}

func buildOperator(op relOpXML) PlanOperator {
	object, table := relOpObject(op)
	node := PlanOperator{
		NodeID:    op.NodeID,
		Physical:  op.PhysicalOp,
		Logical:   op.LogicalOp,
		Object:    object,
		Table:     table,
		Predicate: relOpPredicate(op),
		Estimate: PlanEstimates{
			Rows:             op.EstimateRows,
			RowsRead:         op.EstimatedRowsRead,
			IO:               op.EstimateIO,
			CPU:              op.EstimateCPU,
			SubtreeCost:      op.EstSubtreeCost,
			AvgRowSize:       op.AvgRowSize,
			TableCardinality: op.TableCardinality,
			Parallel:         op.Parallel,
		},
		Actual:   aggregateCounters(op.RunTime),
		Warnings: collectWarnings(op.Warnings),
	}
	for _, w := range op.Children {
		for _, child := range w.RelOps {
			node.Children = append(node.Children, buildOperator(child))
		}
	}
	return node
}

// aggregateCounters folds the per-thread runtime counters into one set.
//
// Counts sum across threads; ElapsedMs takes the MAX. A parallel operator runs
// its threads concurrently, so summing elapsed would report roughly DOP times
// the real wall-clock. CPU genuinely does sum — that is the whole point of
// separating the two.
func aggregateCounters(rt *runtimeInfoXML) *PlanActuals {
	if rt == nil || len(rt.Counters) == 0 {
		return nil
	}
	out := &PlanActuals{Threads: len(rt.Counters)}
	for _, c := range rt.Counters {
		out.Rows += c.ActualRows
		out.RowsRead += c.ActualRowsRead
		out.Executions += c.ActualExecutions
		out.Scans += c.ActualScans
		out.EndOfScans += c.ActualEndOfScans
		out.LogicalReads += c.ActualLogicalReads
		out.PhysicalReads += c.ActualPhysicalReads
		out.ReadAheads += c.ActualReadAheads
		out.LobLogicalReads += c.ActualLobLogicalReads
		out.LobPhysicalReads += c.ActualLobPhysicalReads
		out.LobReadAheads += c.ActualLobReadAheads
		out.CPUMs += c.ActualCPUms
		if c.ActualElapsedms > out.ElapsedMs {
			out.ElapsedMs = c.ActualElapsedms
		}
		if out.ExecutionMode == "" {
			out.ExecutionMode = c.ActualExecutionMode
		}
	}
	return out
}

// relOpObject returns "Table.Index", and the table alone, for the first object
// any of the operator's containers names — IndexScan, TableScan and friends
// all nest <Object> the same way.
func relOpObject(op relOpXML) (object, table string) {
	for _, w := range op.Children {
		for _, o := range w.Objects {
			table := trimBrackets(o.Table)
			index := trimBrackets(o.Index)
			switch {
			case table != "" && index != "":
				return table + "." + index, table
			case table != "":
				return table, table
			}
		}
	}
	return "", ""
}

func relOpPredicate(op relOpXML) string {
	for _, w := range op.Children {
		for _, p := range w.Predicates {
			if s := strings.TrimSpace(p.ScalarString); s != "" {
				return s
			}
		}
	}
	return ""
}

func trimBrackets(s string) string { return strings.Trim(s, "[]") }
