package showplan

// Types for a parsed SQL Server execution plan. The ShowPlanXML schema is vast;
// what is modelled here is what diagnoses a slow query: per-operator IO and
// timing, the estimate-vs-actual gap, and the statement-level context (grant,
// waits, stale statistics, missing indexes) that explains why a plan was chosen.
//
// An ESTIMATED plan (SET SHOWPLAN_XML) carries no RunTimeInformation, so every
// PlanOperator.Actual is nil. Renderers must treat that as "no actuals", never
// as zero.

// QueryPlan is the plan captured for one query.
type QueryPlan struct {
	Query      string          `json:"query"`
	RawXML     string          `json:"rawXml"`
	Statements []PlanStatement `json:"statements"`
	// Unplanned is the StatementType of each statement SQL Server compiled
	// without an operator tree, such as StatementWithoutQuery.
	Unplanned []string `json:"unplanned,omitempty"`
	// Stats holds the SET STATISTICS IO / TIME lines, which SQL Server emits
	// as info messages rather than result sets. Populated only when
	// PlanOptions.Statistics is set.
	Stats []string `json:"stats,omitempty"`
}

// StatementWithoutQuery is the StatementType SQL Server gives a SELECT that
// reads no table (SELECT DB_NAME(), SELECT @p1 + 'x'): it is compiled with no
// plan, and STATISTICS XML returns none for it.
const StatementWithoutQuery = "SELECT WITHOUT QUERY"

// PlanStatement is one statement's plan: its operator tree plus the
// statement-scoped diagnostics that sit alongside it in the XML.
type PlanStatement struct {
	Text string        `json:"text,omitempty"`
	Type string        `json:"type,omitempty"`
	Root *PlanOperator `json:"root,omitempty"`
	// QueryHash identifies the statement's shape (literals aside) and
	// QueryPlanHash the plan chosen for it — the keys sys.dm_exec_query_stats
	// and the plan cache group by.
	QueryHash     string `json:"queryHash,omitempty"`
	QueryPlanHash string `json:"queryPlanHash,omitempty"`

	TimeStats   *PlanTimeStats `json:"timeStats,omitempty"`
	MemoryGrant *PlanMemory    `json:"memoryGrant,omitempty"`
	Waits       []PlanWait     `json:"waits,omitempty"`
	// StatsUsed lists the statistics the optimizer consulted. A high
	// ModificationCount or a low SamplingPercent against a large table is the
	// evidence for refreshing statistics before blaming the index.
	StatsUsed      []PlanStatsUsed `json:"statsUsed,omitempty"`
	MissingIndexes []MissingIndex  `json:"missingIndexes,omitempty"`
	Warnings       []PlanWarning   `json:"warnings,omitempty"`
	Parameters     []PlanParameter `json:"parameters,omitempty"`

	DegreeOfParallelism int    `json:"degreeOfParallelism,omitempty"`
	CachedPlanSizeKB    int64  `json:"cachedPlanSizeKb,omitempty"`
	CompileTimeMs       int64  `json:"compileTimeMs,omitempty"`
	CompileCPUMs        int64  `json:"compileCpuMs,omitempty"`
	OptimizationLevel   string `json:"optimizationLevel,omitempty"`
	// EarlyAbortReason is why the optimizer stopped searching (TimeOut,
	// GoodEnoughPlanFound). Set means the plan is not the best one found.
	EarlyAbortReason string `json:"earlyAbortReason,omitempty"`
}

// PlanOperator is one node of the relational operator tree.
type PlanOperator struct {
	NodeID   int    `json:"nodeId"`
	Physical string `json:"physicalOp"`
	Logical  string `json:"logicalOp,omitempty"`
	Object   string `json:"object,omitempty"`
	// Table is the table Object names, without its index.
	Table     string `json:"table,omitempty"`
	Predicate string `json:"predicate,omitempty"`

	Estimate PlanEstimates `json:"estimate"`
	Actual   *PlanActuals  `json:"actual,omitempty"`

	Warnings []PlanWarning  `json:"warnings,omitempty"`
	Children []PlanOperator `json:"children,omitempty"`
}

// PlanEstimates is what the optimizer predicted for an operator.
type PlanEstimates struct {
	Rows             float64 `json:"rows"`
	RowsRead         float64 `json:"rowsRead,omitempty"`
	IO               float64 `json:"io,omitempty"`
	CPU              float64 `json:"cpu,omitempty"`
	SubtreeCost      float64 `json:"subtreeCost"`
	AvgRowSize       int64   `json:"avgRowSize,omitempty"`
	TableCardinality float64 `json:"tableCardinality,omitempty"`
	Parallel         bool    `json:"parallel,omitempty"`
}

// PlanActuals is what an operator actually did, aggregated across threads.
//
// Counts are SUMMED across threads; ElapsedMs is the MAX. Summing wall-clock
// across parallel threads would overstate it by roughly the degree of
// parallelism, which is why the two are aggregated differently.
type PlanActuals struct {
	Rows       int64 `json:"rows"`
	RowsRead   int64 `json:"rowsRead,omitempty"`
	Executions int64 `json:"executions,omitempty"`
	// Scans exceeding Executions means the seek predicate expanded into
	// multiple ranges per execution — an IN list pushed into the seek keys is
	// the usual cause, and it multiplies IO invisibly.
	Scans      int64 `json:"scans,omitempty"`
	EndOfScans int64 `json:"endOfScans,omitempty"`

	LogicalReads  int64 `json:"logicalReads"`
	PhysicalReads int64 `json:"physicalReads,omitempty"`
	ReadAheads    int64 `json:"readAheads,omitempty"`

	LobLogicalReads  int64 `json:"lobLogicalReads,omitempty"`
	LobPhysicalReads int64 `json:"lobPhysicalReads,omitempty"`
	LobReadAheads    int64 `json:"lobReadAheads,omitempty"`

	ElapsedMs int64 `json:"elapsedMs"`
	CPUMs     int64 `json:"cpuMs"`

	Threads       int    `json:"threads,omitempty"`
	ExecutionMode string `json:"executionMode,omitempty"`
}

// PlanTimeStats is the statement's QueryTimeStats, in milliseconds.
type PlanTimeStats struct {
	ElapsedMs int64 `json:"elapsedMs"`
	CPUMs     int64 `json:"cpuMs"`
}

// PlanMemory is the workspace memory grant, in kilobytes.
type PlanMemory struct {
	GrantedKB   int64 `json:"grantedKb,omitempty"`
	RequestedKB int64 `json:"requestedKb,omitempty"`
	MaxUsedKB   int64 `json:"maxUsedKb,omitempty"`
	GrantWaitMs int64 `json:"grantWaitMs,omitempty"`
}

// PlanWait is one entry of the statement's WaitStats.
type PlanWait struct {
	Type   string `json:"type"`
	TimeMs int64  `json:"timeMs"`
	Count  int64  `json:"count"`
}

// PlanStatsUsed is one statistics object the optimizer read while compiling.
type PlanStatsUsed struct {
	Statistics        string  `json:"statistics"`
	Table             string  `json:"table"`
	LastUpdate        string  `json:"lastUpdate,omitempty"`
	ModificationCount int64   `json:"modificationCount"`
	SamplingPercent   float64 `json:"samplingPercent"`
}

// MissingIndex is an index SQL Server believes would help, including the
// columns — without them the recommendation is not actionable.
type MissingIndex struct {
	Database          string   `json:"database,omitempty"`
	Schema            string   `json:"schema,omitempty"`
	Table             string   `json:"table"`
	Impact            float64  `json:"impact,omitempty"`
	EqualityColumns   []string `json:"equalityColumns,omitempty"`
	InequalityColumns []string `json:"inequalityColumns,omitempty"`
	IncludedColumns   []string `json:"includedColumns,omitempty"`
}

// PlanWarning is one plan warning. Kind is the ShowPlanXML element name
// (SpillToTempDb, PlanAffectingConvert, ColumnsWithNoStatistics, …).
type PlanWarning struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail,omitempty"`
}

// PlanParameter carries the compiled and runtime values of a parameter. A gap
// between them is the signature of a sniffed plan reused for the wrong value.
type PlanParameter struct {
	Name          string `json:"name"`
	CompiledValue string `json:"compiledValue,omitempty"`
	RuntimeValue  string `json:"runtimeValue,omitempty"`
}

// FlatOperator pairs an operator with its depth, for rendering and tabular
// output. The tree stays the source of truth; this is a view over it.
type FlatOperator struct {
	Depth int
	Op    *PlanOperator
}

// Operators walks the statement's tree depth-first, parents before children —
// the order the plan reads in.
func (s *PlanStatement) Operators() []FlatOperator {
	if s == nil || s.Root == nil {
		return nil
	}
	var out []FlatOperator
	var walk func(op *PlanOperator, depth int)
	walk = func(op *PlanOperator, depth int) {
		out = append(out, FlatOperator{Depth: depth, Op: op})
		for i := range op.Children {
			walk(&op.Children[i], depth+1)
		}
	}
	walk(s.Root, 0)
	return out
}

// TotalLogicalReads sums logical reads (including LOB) across every operator —
// the statement's whole IO cost, which no single operator carries.
func (s *PlanStatement) TotalLogicalReads() int64 {
	var total int64
	for _, f := range s.Operators() {
		if f.Op.Actual != nil {
			total += f.Op.Actual.LogicalReads + f.Op.Actual.LobLogicalReads
		}
	}
	return total
}

// HasActuals reports whether this is an actual plan rather than an estimated
// one. Checked on the root, which always carries runtime counters when present.
func (s *PlanStatement) HasActuals() bool {
	return s != nil && s.Root != nil && s.Root.Actual != nil
}

func (op *PlanOperator) estimatedTotalRows() float64 {
	if op.Actual != nil && !op.Estimate.Parallel && op.Actual.Executions > 1 {
		return op.Estimate.Rows * float64(op.Actual.Executions)
	}
	return op.Estimate.Rows
}

// rowEstimateSkew is how far actual rows diverged from the estimate, as a
// factor >= 1, or 0 when there is nothing to compare. A large skew is why the
// optimizer picked the plan it did.
func (op *PlanOperator) rowEstimateSkew() float64 {
	if op.Actual == nil || op.Estimate.Rows <= 0 {
		return 0
	}
	actual := float64(op.Actual.Rows)
	if actual <= 0 {
		return 0
	}
	estimated := op.estimatedTotalRows()
	if actual > estimated {
		return actual / estimated
	}
	return estimated / actual
}
