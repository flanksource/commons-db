package watch

import (
	"cmp"
	"context"
	"errors"
	"iter"
	"net/http"
	"time"

	"github.com/flanksource/clicky/cache/collection"
	"github.com/flanksource/clicky/cache/registry"
	"github.com/flanksource/clicky/devtools"
	"github.com/flanksource/clicky/route"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/githubevents"
)

// The rows of the L0 tables. They are flat, as the registry sorts and filters by
// top-level fields only. Label, Tone and Thread are those of the live view's Row.
type (
	cacheRow struct {
		Key string    `json:"key"`
		At  time.Time `json:"at"`
	}
	accountRow struct {
		cacheRow
		Login        string `json:"login"`
		Installation int64  `json:"installation,omitempty"`
		Suspended    bool   `json:"suspended"`
	}
	repositoryRow struct {
		cacheRow
		Name          string `json:"name"`
		DefaultBranch string `json:"defaultBranch"`
		Visibility    string `json:"visibility"`
		Archived      bool   `json:"archived"`
		URL           string `json:"url"`
	}
	branchRow struct {
		cacheRow
		Repository string `json:"repository"`
		Name       string `json:"name"`
		SHA        string `json:"sha"`
		Thread     string `json:"thread"`
	}
	pullRequestRow struct {
		cacheRow
		Repository string `json:"repository"`
		Number     int    `json:"number"`
		Title      string `json:"title"`
		State      string `json:"state"`
		Label      string `json:"label"`
		Tone       Tone   `json:"tone"`
		Thread     string `json:"thread"`
		Draft      bool   `json:"draft"`
		Author     string `json:"author"`
		Head       string `json:"head"`
		Base       string `json:"base"`
		SHA        string `json:"sha"`
		URL        string `json:"url"`
	}
	checkRow struct {
		cacheRow
		Repository  string    `json:"repository"`
		Name        string    `json:"name"`
		Type        string    `json:"type"`
		Status      string    `json:"status"`
		Conclusion  string    `json:"conclusion"`
		Branch      string    `json:"branch"`
		StartedAt   time.Time `json:"startedAt,omitzero"`
		CompletedAt time.Time `json:"completedAt,omitzero"`
		// DurationMs is zero until the check is done, and when GitHub gave no times.
		DurationMs int64  `json:"durationMs"`
		Label      string `json:"label"`
		Tone       Tone   `json:"tone"`
		SHA        string `json:"sha"`
		URL        string `json:"url"`
	}
)

// cacheRoutes serves the rows of the caches under /api/caches, and their metrics
// where clicky-ui's CacheView looks for them.
func cacheRoutes(mux *http.ServeMux, caches *githubevents.Caches) error {
	tables := &registry.Registry{}
	err := errors.Join(
		addTable(tables, "accounts", caches, caches.Accounts, func(row cacheRow, _ string, a githubevents.Account) accountRow {
			out := accountRow{cacheRow: row, Login: a.Login}
			if a.Installation != nil {
				out.Installation, out.Suspended = a.Installation.ID, a.Installation.Suspended
			}
			return out
		}),
		addTable(tables, "repositories", caches, caches.Repositories, func(row cacheRow, _ string, r githubevents.Repository) repositoryRow {
			return repositoryRow{cacheRow: row, Name: r.FullName, DefaultBranch: r.DefaultBranch, Visibility: r.Visibility, Archived: r.Archived, URL: r.WebURL}
		}),
		addTable(tables, "branches", caches, caches.Branches, func(row cacheRow, repository string, b githubevents.Branch) branchRow {
			return branchRow{cacheRow: row, Repository: repository, Name: b.Name, SHA: b.SHA, Thread: thread(repository, b.Name)}
		}),
		addTable(tables, "pull-requests", caches, caches.PullRequests, func(row cacheRow, repository string, p git.PullRequest) pullRequestRow {
			out := pullRequestRow{cacheRow: row, Repository: repository, Number: p.Number, Title: p.Title, State: string(p.State), Draft: p.Metadata != nil && p.Metadata.Draft,
				Author: p.Author, Head: p.Head, Base: p.Base, SHA: p.HeadSHA, URL: p.URL, Thread: thread(cmp.Or(p.HeadRepository, repository), p.Head)}
			out.Label, out.Tone = pullState(p.State == git.PullRequestClosed, p.State == git.PullRequestMerged, out.Draft)
			return out
		}),
		addTable(tables, "checks", caches, caches.Checks, func(row cacheRow, repository string, c githubevents.Check) checkRow {
			state := checkOf(c)
			out := checkRow{cacheRow: row, Repository: repository, Name: c.Name, Type: c.Type, Status: c.Status, Conclusion: c.Conclusion, Label: state.State, Tone: state.Tone, SHA: c.SHA, URL: c.URL,
				Branch: c.Branch, StartedAt: c.StartedAt, CompletedAt: c.CompletedAt}
			if !c.StartedAt.IsZero() && !c.CompletedAt.IsZero() {
				out.DurationMs = c.CompletedAt.Sub(c.StartedAt).Milliseconds()
			}
			return out
		}))
	if err != nil {
		return err
	}
	router := route.NewRouter(nil)
	tables.RegisterRoutes(router, "/api/caches")
	mux.Handle("GET /api/caches/", router)
	// Only the metrics of the console: gitwatch captures no requests.
	console := http.NewServeMux()
	devtools.New(tables).RegisterRoutes(console)
	mux.Handle("GET /api/v1/devtools/cache", console)
	return nil
}

func addTable[V, R any](tables *registry.Registry, name string, caches *githubevents.Caches, rows *collection.Collection[githubevents.Row[V]], flat func(row cacheRow, repository string, value V) R) error {
	source := rows.Resource(collection.ResourceOptions[githubevents.Row[V]]{})
	return registry.NewResource[R](name).From(registry.Source[R]{Inspect: source.Inspect, Changes: source.Changes,
		Rows: func(ctx context.Context, _ registry.Request) (iter.Seq2[R, error], error) {
			names, err := repositoryNames(ctx, caches)
			if err != nil {
				return nil, err
			}
			page, err := rows.Query(ctx, collection.Query[githubevents.Row[V]]{Desc: true})
			if err != nil {
				return nil, err
			}
			return func(yield func(R, error) bool) {
				for _, row := range page.Items {
					if !yield(flat(cacheRow{Key: row.Account + "/" + row.ID, At: row.At}, names[row.RepositoryID].FullName, row.Value), nil) {
						return
					}
				}
			}, nil
		}}).RegisterIn(tables)
}

// repositoryNames is the repositories by ID.
func repositoryNames(ctx context.Context, caches *githubevents.Caches) (map[int64]githubevents.Repository, error) {
	repositories, err := caches.Repositories.Query(ctx, collection.Query[githubevents.Row[githubevents.Repository]]{})
	if err != nil {
		return nil, err
	}
	out := make(map[int64]githubevents.Repository, len(repositories.Items))
	for _, row := range repositories.Items {
		out[row.RepositoryID] = row.Value
	}
	return out, nil
}
