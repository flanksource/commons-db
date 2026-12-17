package showplan

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ExplainRequest is a statement to plan without running it. Format is "xml"
// (the default, ShowPlanXML that ParsePlan reads) or "text" (SHOWPLAN_TEXT).
// Database, when set, is switched to first. Args are bound to the statement's
// placeholders as real parameters, so the plan is the one a parameterised run
// compiles.
type ExplainRequest struct {
	SQL      string
	Database string
	Format   string
	Args     []any
}

// ExplainPlan toggles SHOWPLAN on, runs the statement (which returns the plan
// instead of rows), and toggles it back off. Each SHOWPLAN command must live
// in its own batch, so they are issued as separate calls.
//
// All of it runs on one dedicated connection. SHOWPLAN is a session setting, so
// taking the SET and the statement from the pool independently can land the
// statement on a connection where SHOWPLAN is off — which silently EXECUTES the
// query instead of planning it. Callers rely on explain being side-effect free.
func ExplainPlan(ctx context.Context, sqlDB *sql.DB, req ExplainRequest) (plan string, err error) {
	if strings.TrimSpace(req.SQL) == "" {
		return "", errors.New("sql is required")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	format := strings.ToLower(req.Format)
	if format == "" {
		format = "xml"
	}
	if format != "xml" && format != "text" {
		return "", fmt.Errorf("format must be xml or text, got %q", req.Format)
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return "", fmt.Errorf("acquire dedicated connection: %w", err)
	}
	// Discard any connection with an uncertain session setting or changed database.
	discard := true
	defer func() {
		if discard {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		} else if closeErr := conn.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()

	if req.Database != "" {
		if _, err := conn.ExecContext(ctx, "USE "+QuoteDatabase(req.Database)); err != nil {
			return "", fmt.Errorf("use %s: %w", req.Database, err)
		}
	}
	setting := "SHOWPLAN_" + strings.ToUpper(format)
	if _, err := conn.ExecContext(ctx, "SET "+setting+" ON"); err != nil {
		return "", fmt.Errorf("enable showplan: %w", err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, resetErr := conn.ExecContext(cleanup, "SET "+setting+" OFF"); resetErr != nil {
			plan = ""
			err = errors.Join(err, fmt.Errorf("disable showplan: %w", resetErr))
			return
		}
		discard = req.Database != ""
	}()

	// req.SQL is the caller's whole statement, planned by design: values reach it
	// only as bound Args, never interpolated. CodeQL's go/sql-injection alert here
	// (alert 153) is that intended boundary and must be dismissed in the Security
	// tab — an inline codeql comment does not suppress go alerts. SHOWPLAN keeps
	// it from executing, and scanShowplanRows fails loudly if it ever does.
	rows, err := conn.QueryContext(ctx, req.SQL, req.Args...)
	if err != nil {
		return "", fmt.Errorf("run plan: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanShowplanRows(rows)
}

// scanShowplanRows reads a SHOWPLAN result set. SHOWPLAN_XML returns a single
// row; SHOWPLAN_TEXT returns one row per plan line. Both are single-column, so
// any other shape means SHOWPLAN was not in effect and the statement really ran
// — worth failing loudly on rather than reporting the driver's column-count
// mismatch.
func scanShowplanRows(rows *sql.Rows) (string, error) {
	cols, err := rows.Columns()
	if err != nil {
		return "", fmt.Errorf("read plan columns: %w", err)
	}
	if len(cols) != 1 {
		return "", fmt.Errorf(
			"SHOWPLAN was not in effect: the statement returned %d columns, meaning it was executed rather than planned",
			len(cols))
	}
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return "", fmt.Errorf("scan plan row: %w", err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("read plan rows: %w", err)
	}
	if len(lines) == 0 {
		return "", fmt.Errorf("no plan returned for the statement")
	}
	return strings.Join(lines, "\n"), nil
}

// QuoteDatabase wraps a database name in brackets, escaping embedded brackets.
func QuoteDatabase(name string) string {
	return "[" + strings.ReplaceAll(name, "]", "]]") + "]"
}
