package githubevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/flanksource/clicky/cache"
	"github.com/flanksource/clicky/cache/collection"

	"github.com/flanksource/commons-db/git"
	sqlitedb "github.com/flanksource/commons-db/sqlite"
)

// rowTTL is how long L2 keeps a row after its last write. An account can go
// without events for long, and rows are removed explicitly, so it only has to be
// longer than any process runs.
const rowTTL = 10 * 365 * 24 * time.Hour

var errKept = errors.New("the held row is newer")

// Row is one entity of an account in L0.
type Row[T any] struct {
	// Account is the log stream of the account, which is the collection's scope.
	Account      string    `json:"account"`
	ID           string    `json:"id"`
	RepositoryID int64     `json:"repositoryId,omitempty"`
	Version      Version   `json:"version"`
	At           time.Time `json:"at"`
	Value        T         `json:"value"`
}

// Account is an organization or user with the App's installation in it.
type Account struct {
	Organization
	// Installation is nil when the App is not installed, or not yet known to be.
	Installation *Installation `json:"installation,omitempty"`
}

// CacheOptions configure OpenCaches.
type CacheOptions struct {
	// Database keeps the rows in SQLite tables, which OpenCaches fills L0 from, so
	// they are served at once after a restart. One process writes it, and keeps it
	// open longer than the caches. Nil starts empty.
	Database *sqlitedb.DB
	// Store is the L2. Nil keeps it in this process.
	Store cache.ChangeStore
	// OnError hears what the collections fail at in the background.
	OnError func(error)
}

// Caches are L0 collections of what the events of every account say, scoped by
// Stream. They hold private repositories too and check no access: whoever serves
// them must.
type Caches struct {
	Accounts     *collection.Collection[Row[Account]]
	Repositories *collection.Collection[Row[Repository]]
	Branches     *collection.Collection[Row[Branch]]
	PullRequests *collection.Collection[Row[git.PullRequest]]
	Checks       *collection.Collection[Row[Check]]

	tables tables
}

// The tables of the collections.
const (
	accountsTable     = "github_accounts"
	repositoriesTable = "github_repositories"
	branchesTable     = "github_branches"
	pullRequestsTable = "github_pull_requests"
	checksTable       = "github_checks"
)

// OpenCaches opens the collections with the rows the database holds. A Projector
// keeps them current.
func OpenCaches(ctx context.Context, options CacheOptions) (*Caches, error) {
	if options.OnError == nil {
		return nil, errors.New("github events: caches need OnError")
	}
	c := &Caches{tables: tables{db: options.Database}}
	if err := c.tables.create(ctx, accountsTable, repositoriesTable, branchesTable, pullRequestsTable, checksTable); err != nil {
		return nil, err
	}
	var errs [5]error
	c.Accounts, errs[0] = open(ctx, options, accountsTable, index("login", func(a Account) string { return a.Login }))
	c.Repositories, errs[1] = open(ctx, options, repositoriesTable, index("fullName", func(r Repository) string { return r.FullName }))
	c.Branches, errs[2] = open(ctx, options, branchesTable, index("name", func(b Branch) string { return b.Name }))
	c.PullRequests, errs[3] = open(ctx, options, pullRequestsTable, index("state", func(p git.PullRequest) string { return string(p.State) }),
		index("author", func(p git.PullRequest) string { return p.Author }), index("base", func(p git.PullRequest) string { return p.Base }),
		index("head", func(p git.PullRequest) string { return p.Head }))
	c.Checks, errs[4] = open(ctx, options, checksTable, index("sha", func(c Check) string { return c.SHA }),
		index("status", func(c Check) string { return c.Status }), index("conclusion", func(c Check) string { return c.Conclusion }))
	if err := errors.Join(errs[:]...); err != nil {
		return nil, errors.Join(err, c.Close(ctx))
	}
	return c, nil
}

func open[T any](ctx context.Context, options CacheOptions, table string, indexes ...collection.Index[Row[T]]) (*collection.Collection[Row[T]], error) {
	rows, err := collection.New(ctx, collection.Options[Row[T]]{
		Namespace: "commons-db:git:githubevents:" + table + ":v1",
		ID:        func(row Row[T]) string { return row.ID },
		Scope:     func(row Row[T]) string { return row.Account },
		Store:     options.Store,
		TTL:       rowTTL,
		Prewarm:   collection.Prewarm{All: true},
		OnError:   options.OnError,
		Indexes: append(indexes,
			collection.Index[Row[T]]{Name: "repository", Version: "1", Values: func(row Row[T]) []string { return []string{strconv.FormatInt(row.RepositoryID, 10)} }},
			collection.Index[Row[T]]{Name: "at", Version: "1", Sort: func(row Row[T]) float64 { return float64(row.At.UnixMilli()) }}),
	})
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", table, err)
	}
	for row, err := range load[T](ctx, tables{db: options.Database}, table) {
		if err == nil {
			err = put(ctx, rows, row)
		}
		if err != nil {
			return nil, errors.Join(err, rows.Close(ctx))
		}
	}
	return rows, nil
}

func index[T any](name string, value func(T) string) collection.Index[Row[T]] {
	return collection.Index[Row[T]]{Name: name, Version: "1", Values: func(row Row[T]) []string { return []string{value(row.Value)} }}
}

// Close closes the collections that are open.
func (c *Caches) Close(ctx context.Context) error {
	return errors.Join(closeRows(ctx, c.Accounts), closeRows(ctx, c.Repositories), closeRows(ctx, c.Branches), closeRows(ctx, c.PullRequests), closeRows(ctx, c.Checks))
}

func closeRows[T any](ctx context.Context, rows *collection.Collection[Row[T]]) error {
	if rows == nil {
		return nil
	}
	return rows.Close(ctx)
}

// show makes the rows of changed in account what state says they are, in the
// tables and then in L0.
func (c *Caches) show(ctx context.Context, account string, state *State, changed []Entity) error {
	var changes []change
	for _, e := range changed {
		next, differs, err := c.change(ctx, account, state, e)
		if err != nil {
			return fmt.Errorf("cache %s %s: %w", e.Kind, e.ID, err)
		}
		if differs {
			changes = append(changes, next)
		}
	}
	return c.apply(ctx, changes)
}

func (c *Caches) apply(ctx context.Context, changes []change) error {
	if err := c.tables.save(ctx, changes); err != nil {
		return err
	}
	for _, change := range changes {
		if err := change.l0(ctx); err != nil {
			return fmt.Errorf("cache %s of %s: %w", change.id, change.table, err)
		}
	}
	return nil
}

// change is what e's row lacks, or false when it is as state says already.
func (c *Caches) change(ctx context.Context, account string, state *State, e Entity) (change, bool, error) {
	visible := state.Visible(e)
	row := Row[struct{}]{Account: account, ID: e.ID, RepositoryID: e.RepositoryID, Version: e.Version, At: e.At}
	switch e.Kind {
	case KindOrganization, KindInstallation:
		organization, known := state.Entities[string(KindOrganization)+"/"+e.ID]
		if !known || organization.Deleted {
			return changeOf(ctx, c.Accounts, accountsTable, row, false, &Account{})
		}
		value := Account{Organization: *organization.Organization}
		installation := state.Entities[string(KindInstallation)+"/"+e.ID]
		if installation.Installation != nil && !installation.Deleted {
			value.Installation = installation.Installation
		}
		row.Version = Version{installation.Version[0], installation.Version[1], organization.Version[0]}
		row.At = organization.At
		return changeOf(ctx, c.Accounts, accountsTable, row, true, &value)
	case KindRepository:
		return changeOf(ctx, c.Repositories, repositoriesTable, row, visible, e.Repository)
	case KindBranch:
		return changeOf(ctx, c.Branches, branchesTable, row, visible, e.Branch)
	case KindPullRequest:
		return changeOf(ctx, c.PullRequests, pullRequestsTable, row, visible, e.PullRequest)
	case KindCheck:
		return changeOf(ctx, c.Checks, checksTable, row, visible, e.Check)
	}
	return change{}, false, nil
}

func changeOf[T any](ctx context.Context, rows *collection.Collection[Row[T]], table string, at Row[struct{}], visible bool, value *T) (change, bool, error) {
	key := collection.Key{Scope: at.Account, ID: at.ID}
	held, found, err := rows.Lookup(ctx, key)
	if err != nil {
		return change{}, false, err
	}
	out := change{table: table, account: at.Account, id: at.ID, repositoryID: at.RepositoryID, at: at.At}
	if !visible || value == nil {
		out.l0 = func(ctx context.Context) error { return rows.Delete(ctx, key) }
		return out, found, nil
	}
	row := Row[T]{Account: at.Account, ID: at.ID, RepositoryID: at.RepositoryID, Version: at.Version, At: at.At, Value: *value}
	if out.row, err = json.Marshal(row); err != nil {
		return change{}, false, err
	}
	if found {
		before, err := json.Marshal(held)
		if err != nil || string(before) == string(out.row) {
			return change{}, false, err
		}
	}
	out.l0 = func(ctx context.Context) error { return put(ctx, rows, row) }
	return out, true, nil
}

// put stores row in L0 unless it holds a newer one, which a node further along can
// have written to a shared L2.
func put[T any](ctx context.Context, rows *collection.Collection[Row[T]], row Row[T]) error {
	_, err := rows.Update(ctx, collection.Key{Scope: row.Account, ID: row.ID}, func(held *Row[T]) error {
		if held.ID != "" && held.Version.compare(row.Version) > 0 {
			return errKept
		}
		*held = row
		return nil
	}, collection.CreateMissing())
	if errors.Is(err, errKept) {
		return nil
	}
	return err
}

// sweep removes the rows of account that state does not show, which the tables or
// an L2 that outlived the last process can hold.
func (c *Caches) sweep(ctx context.Context, account string, state *State) error {
	return errors.Join(
		sweep(ctx, c, c.Accounts, accountsTable, account, state, KindOrganization),
		sweep(ctx, c, c.Repositories, repositoriesTable, account, state, KindRepository),
		sweep(ctx, c, c.Branches, branchesTable, account, state, KindBranch),
		sweep(ctx, c, c.PullRequests, pullRequestsTable, account, state, KindPullRequest),
		sweep(ctx, c, c.Checks, checksTable, account, state, KindCheck))
}

func sweep[T any](ctx context.Context, c *Caches, rows *collection.Collection[Row[T]], table, account string, state *State, kind Kind) error {
	page, err := rows.Query(ctx, collection.Query[Row[T]]{Scopes: []string{account}})
	if err != nil {
		return err
	}
	var gone []change
	for _, row := range page.Items {
		if state.Visible(Entity{Kind: kind, ID: row.ID, RepositoryID: row.RepositoryID}) {
			continue
		}
		next, _, err := changeOf[T](ctx, rows, table, Row[struct{}]{Account: account, ID: row.ID}, false, nil)
		if err != nil {
			return err
		}
		gone = append(gone, next)
	}
	return c.apply(ctx, gone)
}
