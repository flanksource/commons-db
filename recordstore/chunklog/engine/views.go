package engine

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/commons-db/db/sqlitetable"
	"github.com/flanksource/commons-db/recordstore/chunklog/live"
	"github.com/flanksource/commons-db/recordstore/chunklog/sqlitetier"
)

// liveAlias is the schema the live db is attached as.
const liveAlias = "live"

// partitionSource is an attached partition db and the kinds it holds.
type partitionSource struct {
	alias string
	kinds []string
}

// kindView is the TEMP VIEW of one kind: every partition holding it, then the
// live rows no partition holds, each limited to the range.
type kindView struct {
	kind       string
	columns    []string
	partitions []string
	live       bool
	from, to   time.Time
}

func (v kindView) statement() string {
	quoted := make([]string, len(v.columns))
	for index, column := range v.columns {
		quoted[index] = sqlitetable.QuoteIdentifier(column)
	}
	var selects []string
	for _, alias := range v.partitions {
		selects = append(selects, fmt.Sprintf(`SELECT %s FROM %s.%s WHERE %s`, strings.Join(quoted, ", "),
			sqlitetable.QuoteIdentifier(alias), sqlitetable.QuoteIdentifier(v.kind), v.within(sqlitetier.TSColumn)))
	}
	if v.live {
		selects = append(selects, v.liveSelect())
	}
	return fmt.Sprintf(`CREATE TEMP VIEW %s AS %s`, sqlitetable.QuoteIdentifier(v.kind), strings.Join(selects, " UNION ALL "))
}

// liveSelect reads the live rows of the kind under the partition columns,
// leaving out a row any partition holds: the partition's copy is the one the
// tier transformed.
func (v kindView) liveSelect() string {
	reserved := map[string]string{
		sqlitetier.StreamColumn: "l.stream", sqlitetier.GseqColumn: "l.gseq", sqlitetier.TSColumn: "l.ts",
		sqlitetier.NodeColumn: "l.node", sqlitetier.SeqColumn: "l.seq",
	}
	selects := make([]string, len(v.columns))
	for index, column := range v.columns {
		value, ok := reserved[column]
		if !ok {
			value = fmt.Sprintf("json_extract(l.data, %s)", literal(`$."`+strings.ReplaceAll(column, `"`, `\"`)+`"`))
		}
		selects[index] = value + " AS " + sqlitetable.QuoteIdentifier(column)
	}
	where := []string{"l.kind = " + literal(v.kind), v.within("l.ts")}
	for _, alias := range v.partitions {
		where = append(where, fmt.Sprintf(`NOT EXISTS (SELECT 1 FROM %s.%s p WHERE p.%s = l.stream AND p.%s = l.node AND p.%s = l.seq)`,
			sqlitetable.QuoteIdentifier(alias), sqlitetable.QuoteIdentifier(sqlitetier.TableName(v.kind)),
			sqlitetier.StreamColumn, sqlitetier.NodeColumn, sqlitetier.SeqColumn))
	}
	return fmt.Sprintf(`SELECT %s FROM %s.%s l WHERE %s`, strings.Join(selects, ", "),
		liveAlias, live.Table, strings.Join(where, " AND "))
}

// within limits column, a writer time in sqlitetable.TimeLayout, to the range.
func (v kindView) within(column string) string {
	clauses := []string{"1"}
	if !v.from.IsZero() {
		clauses = append(clauses, fmt.Sprintf("%s >= %s", column, literal(sqlitetable.FormatTime(v.from))))
	}
	if !v.to.IsZero() {
		clauses = append(clauses, fmt.Sprintf("%s < %s", column, literal(sqlitetable.FormatTime(v.to))))
	}
	return strings.Join(clauses, " AND ")
}

func literal(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }

// views are the views of every kind a partition or the live db holds.
func views(partitions []partitionSource, liveKinds []string, columns func(kind string) ([]string, error), r Range) ([]kindView, error) {
	byKind := map[string]*kindView{}
	var order []string
	view := func(kind string) (*kindView, error) {
		if v, ok := byKind[kind]; ok {
			return v, nil
		}
		names, err := columns(kind)
		if err != nil {
			return nil, err
		}
		byKind[kind] = &kindView{kind: kind, columns: append(sqlitetier.ReservedNames(), names...), from: r.From, to: r.To}
		order = append(order, kind)
		return byKind[kind], nil
	}
	for _, partition := range partitions {
		for _, kind := range partition.kinds {
			v, err := view(kind)
			if err != nil {
				return nil, err
			}
			v.partitions = append(v.partitions, partition.alias)
		}
	}
	for _, kind := range liveKinds {
		v, err := view(kind)
		if err != nil {
			return nil, err
		}
		v.live = true
	}
	slices.Sort(order)
	out := make([]kindView, len(order))
	for index, kind := range order {
		out[index] = *byKind[kind]
	}
	return out, nil
}
