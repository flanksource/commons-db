package showplan

import (
	"fmt"
	"iter"
	"strings"
)

// Plan diagnostic kinds: each is a finding worth acting on, so the plan view
// and the transaction lint report the same set.
const (
	DiagnosticPlanWarning       = "plan-warning"
	DiagnosticMissingIndex      = "missing-index"
	DiagnosticParameterSniffing = "parameter-sniffing"
	DiagnosticOptimizerTimeout  = "optimizer-timeout"
	DiagnosticEstimateSkew      = "estimate-skew"
)

// PlanDiagnostic is one actionable finding a plan carries. Operator names the
// operator it sits on; a statement-level finding has none. Message is the
// one-line rendering; the field matching Kind carries its parts. Table is the
// one table the finding is about: the operator's, or the missing index's; a
// statement-wide finding has none.
type PlanDiagnostic struct {
	Kind      string         `json:"kind"`
	Operator  string         `json:"operator,omitempty"`
	Table     string         `json:"table,omitempty"`
	Message   string         `json:"message"`
	Estimate  *RowEstimate   `json:"estimate,omitempty"`
	Warning   *PlanWarning   `json:"warning,omitempty"`
	Index     *MissingIndex  `json:"index,omitempty"`
	Parameter *PlanParameter `json:"parameter,omitempty"`
	// Convert is a PlanAffectingConvert warning's conversion, in parts.
	Convert *ImplicitConvert `json:"convert,omitempty"`
}

// ImplicitConvert is one CONVERT_IMPLICIT a plan warns about: Type the type
// the column is converted to, Table and Column the column (empty when the
// conversion is of an expression), and Operand the side of the comparison
// it sits in, as the plan writes it (`[@p1]`); an estimate issue has none.
type ImplicitConvert struct {
	Expression string `json:"expression"`
	Type       string `json:"type"`
	Table      string `json:"table,omitempty"`
	Column     string `json:"column,omitempty"`
	Operand    string `json:"operand,omitempty"`
}

// Parameter is the bind parameter the conversion is compared with (`@p1`);
// empty when its operand is anything else.
func (c ImplicitConvert) Parameter() string {
	if operand := trimBrackets(c.Operand); strings.HasPrefix(operand, "@") {
		return operand
	}
	return ""
}

// parseImplicitConvert splits a PlanAffectingConvert detail:
// `Seek Plan: CONVERT_IMPLICIT(nvarchar(100),[db].[dbo].[T].[C],0)=[@p1]`.
func parseImplicitConvert(detail string) *ImplicitConvert {
	expression := convertExpression(detail)
	_, rest, _ := strings.Cut(detail, expression)
	c := &ImplicitConvert{Expression: expression, Operand: strings.TrimLeft(rest, "=<>! ")}
	inner, ok := strings.CutPrefix(expression, "CONVERT_IMPLICIT(")
	if !ok {
		return c
	}
	args := splitTopLevel(strings.TrimSuffix(inner, ")"))
	c.Type = args[0]
	if len(args) > 1 {
		if names := strings.Split(args[1], "].["); len(names) > 1 {
			c.Table, c.Column = trimBrackets(names[len(names)-2]), trimBrackets(names[len(names)-1])
		}
	}
	return c
}

func punctuation(s string) iter.Seq2[int, byte] {
	return func(yield func(int, byte) bool) {
		bracketed := false
		for i := 0; i < len(s); i++ {
			if bracketed {
				if s[i] == ']' {
					if i+1 < len(s) && s[i+1] == ']' {
						i++
					} else {
						bracketed = false
					}
				}
				continue
			}
			switch s[i] {
			case '[':
				bracketed = true
			case '(', ')', ',':
				if !yield(i, s[i]) {
					return
				}
			}
		}
	}
}

// splitTopLevel splits s at the commas outside any parentheses.
func splitTopLevel(s string) []string {
	var out []string
	depth, start := 0, 0
	for i, r := range punctuation(s) {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out, start = append(out, s[start:i]), i+1
			}
		}
	}
	return append(out, s[start:])
}

// warningDiagnostic is one plan warning's finding, a conversion in parts.
func warningDiagnostic(operator, table string, w PlanWarning) PlanDiagnostic {
	d := PlanDiagnostic{Kind: DiagnosticPlanWarning, Operator: operator, Table: table, Message: warningText(w), Warning: &w}
	if w.Kind == "PlanAffectingConvert" {
		d.Convert = parseImplicitConvert(w.Detail)
	}
	return d
}

// DiagnosticFix is the change a diagnostic asks for. Key is equal for every
// diagnostic one change resolves; Message names the change without any one
// statement's numbers. Statement marks a change to its statement alone.
type DiagnosticFix struct {
	Key       string `json:"key"`
	Message   string `json:"message"`
	Statement bool   `json:"statement,omitempty"`
}

// Fix is the change d, met on statement, asks for. A missing index, an
// implicit conversion (its Cardinality Estimate and Seek Plan issues alike)
// and a column with no statistics are one change on every statement meeting
// them; anything else is about its own statement.
func (d PlanDiagnostic) Fix(statement string) DiagnosticFix {
	switch {
	case d.Index != nil:
		index := *d.Index
		index.Impact = 0
		definition := MissingIndexText(index)
		return DiagnosticFix{Key: "index|" + strings.ToLower(index.Database+"|"+definition), Message: "missing index: " + definition}
	case d.Warning != nil && d.Warning.Kind == "PlanAffectingConvert":
		expression := convertExpression(d.Warning.Detail)
		return DiagnosticFix{Key: "convert|" + strings.ToLower(expression), Message: warningText(PlanWarning{Kind: d.Warning.Kind, Detail: expression})}
	case d.Warning != nil && d.Warning.Kind == "ColumnsWithNoStatistics":
		return DiagnosticFix{Key: "statistics|" + strings.ToLower(d.Warning.Detail), Message: d.Message}
	}
	warning, message := "", d.Message
	if d.Warning != nil {
		warning = warningText(*d.Warning)
	}
	if d.Operator != "" {
		message = d.Operator + ": " + message
	}
	return DiagnosticFix{Key: strings.Join([]string{d.Kind, d.Operator, warning, statement}, "|"), Message: message, Statement: true}
}

// convertExpression is the conversion a PlanAffectingConvert detail names,
// without its issue ("Seek Plan: ") or the comparison it sits in ("=[@p1]").
func convertExpression(detail string) string {
	_, expression, ok := strings.Cut(detail, ": ")
	if !ok {
		expression = detail
	}
	depth := 0
	for i, r := range punctuation(expression) {
		switch r {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return expression[:i+1]
			}
		}
	}
	return expression
}

// RowEstimate is an operator's estimated against actual rows; Factor is how
// far apart they are, >= 1.
type RowEstimate struct {
	Estimated float64 `json:"estimated"`
	Actual    int64   `json:"actual"`
	Factor    float64 `json:"factor"`
}

// Diagnostics lists the statement's findings: each operator's, in plan order,
// then the statement's own.
func (s *PlanStatement) Diagnostics() []PlanDiagnostic {
	var out []PlanDiagnostic
	for _, f := range s.Operators() {
		out = append(out, operatorDiagnostics(f.Op)...)
	}
	return append(out, s.statementDiagnostics()...)
}

// operatorDiagnostics flags a misestimate only where data is touched: it
// propagates up the tree, so flagging every ancestor repeats one fact.
func operatorDiagnostics(op *PlanOperator) []PlanDiagnostic {
	var out []PlanDiagnostic
	label := operatorLabel(op)
	if op.Object != "" {
		if skew := op.rowEstimateSkew(); skew >= skewThreshold {
			out = append(out, PlanDiagnostic{Kind: DiagnosticEstimateSkew, Operator: label, Table: op.Table, Message: fmt.Sprintf("estimate off %.0fx (est %s, actual %s)",
				skew, formatRows(op.estimatedTotalRows()), groupDigits(op.Actual.Rows)),
				Estimate: &RowEstimate{Estimated: op.estimatedTotalRows(), Actual: op.Actual.Rows, Factor: skew}})
		}
	}
	for _, w := range op.Warnings {
		out = append(out, warningDiagnostic(label, op.Table, w))
	}
	return out
}

// statementDiagnostics surfaces a parameter only when its compiled value
// differs from the runtime one: that gap is the sniffing signal. An estimated
// plan never ran, so it has no runtime value to compare.
func (s *PlanStatement) statementDiagnostics() []PlanDiagnostic {
	var out []PlanDiagnostic
	for _, w := range s.Warnings {
		out = append(out, warningDiagnostic("", "", w))
	}
	for _, mi := range s.MissingIndexes {
		out = append(out, PlanDiagnostic{Kind: DiagnosticMissingIndex, Table: mi.Table, Message: "missing index: " + MissingIndexText(mi), Index: &mi})
	}
	for _, param := range s.Parameters {
		if param.CompiledValue != "" && param.RuntimeValue != "" && param.CompiledValue != param.RuntimeValue {
			out = append(out, PlanDiagnostic{Kind: DiagnosticParameterSniffing,
				Message: fmt.Sprintf("%s compiled for %s, ran with %s", param.Name, param.CompiledValue, param.RuntimeValue), Parameter: &param})
		}
	}
	if s.EarlyAbortReason == "TimeOut" {
		out = append(out, PlanDiagnostic{Kind: DiagnosticOptimizerTimeout,
			Message: "optimizer timed out: the plan is the best found before the timeout, not the best"})
	}
	return out
}
