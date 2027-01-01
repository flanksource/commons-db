package watch

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/flanksource/clicky/cache/collection"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/githubevents"
)

const (
	activityWindow  = time.Hour
	activityBuckets = 12
	// unfinished is how long a check counts as running. The event that ends one can
	// be lost, and nothing else tells.
	unfinished = 6 * time.Hour
	// maxItems is how many rows each list of the overview holds.
	maxItems = 100
)

// Overview is what is going on now, from the caches.
type Overview struct {
	// CatchingUp says that the log is still being read, so the rest is as of when
	// gitwatch last ran.
	CatchingUp   bool         `json:"catchingUp"`
	Accounts     []string     `json:"accounts"`
	LastEventAt  *time.Time   `json:"lastEventAt,omitempty"`
	Failing      List         `json:"failing"`
	Running      List         `json:"running"`
	Ready        List         `json:"ready"`
	Repositories []Repository `json:"repositories"`
}

// List is the newest rows of a kind, and how many there are.
type List struct {
	Total int   `json:"total"`
	Rows  []Row `json:"rows"`
}

func newList(rows []Row) List {
	slices.SortFunc(rows, func(a, b Row) int { return cmp.Or(b.At.Compare(a.At), cmp.Compare(a.Key, b.Key)) })
	return List{Total: len(rows), Rows: append([]Row{}, rows[:min(maxItems, len(rows))]...)}
}

// Repository is how busy a repository was in the last hour.
type Repository struct {
	Name    string   `json:"name"`
	Events  int      `json:"events"`
	Buckets []Bucket `json:"buckets"`
}

type Bucket struct {
	Events int  `json:"events"`
	Failed bool `json:"failed,omitempty"`
}

type activity struct {
	at         time.Time
	repository string
	failed     bool
}

func summarize(events []activity, now time.Time) []Repository {
	byName := map[string]*Repository{}
	start := now.Add(-activityWindow)
	for _, event := range events {
		if event.repository == "" || event.at.Before(start) {
			continue
		}
		repository := byName[event.repository]
		if repository == nil {
			repository = &Repository{Name: event.repository, Buckets: make([]Bucket, activityBuckets)}
			byName[event.repository] = repository
		}
		bucket := &repository.Buckets[min(activityBuckets-1, int(event.at.Sub(start)*activityBuckets/activityWindow))]
		repository.Events++
		bucket.Events++
		bucket.Failed = bucket.Failed || event.failed
	}
	out := make([]Repository, 0, len(byName))
	for _, repository := range byName {
		out = append(out, *repository)
	}
	slices.SortFunc(out, func(a, b Repository) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// commit is a commit of a repository.
type commit struct {
	repository int64
	sha        string
}

// readOverview adds up the caches.
func readOverview(ctx context.Context, caches *githubevents.Caches, now time.Time) (Overview, error) {
	overview := Overview{Accounts: []string{}}
	names, err := repositoryNames(ctx, caches)
	if err != nil {
		return overview, err
	}
	accounts, err := caches.Accounts.Query(ctx, collection.Query[githubevents.Row[githubevents.Account]]{})
	if err != nil {
		return overview, err
	}
	for _, row := range accounts.Items {
		overview.Accounts = append(overview.Accounts, row.Value.Login)
	}
	slices.Sort(overview.Accounts)
	pulls, err := caches.PullRequests.Query(ctx, collection.Query[githubevents.Row[git.PullRequest]]{Filters: map[string][]string{"state": {string(git.PullRequestOpen)}}})
	if err != nil {
		return overview, err
	}
	checks, err := readChecks(ctx, caches, pulls.Items, now)
	if err != nil {
		return overview, err
	}
	branches, err := caches.Branches.Query(ctx, collection.Query[githubevents.Row[githubevents.Branch]]{})
	if err != nil {
		return overview, err
	}
	var failing, running, ready []Row
	for _, pull := range pulls.Items {
		row := pullRow(pull, names[pull.RepositoryID])
		of := commit{pull.RepositoryID, pull.Value.HeadSHA}
		if found := checks[of]; len(found.checks) > 0 {
			row.setChecks(found.checks)
			delete(checks, of)
		}
		draft := pull.Value.Metadata != nil && pull.Value.Metadata.Draft
		switch {
		case row.Tone == ToneBad:
			failing = append(failing, row)
		case row.Tone == ToneRunning:
			running = append(running, row)
		case !draft:
			ready = append(ready, row)
		}
	}
	for of, found := range checks {
		if count(found.checks, ToneRunning) > 0 {
			running = append(running, checksRow(of, found, names[of.repository], branches.Items))
		}
	}
	overview.Failing, overview.Running, overview.Ready = newList(failing), newList(running), newList(ready)
	return overview, nil
}

type commitChecks struct {
	checks []Check
	at     time.Time
}

// readChecks is the checks of the heads of pulls, and of every other commit that
// has one running.
func readChecks(ctx context.Context, caches *githubevents.Caches, pulls []githubevents.Row[git.PullRequest], now time.Time) (map[commit]commitChecks, error) {
	running, err := caches.Checks.Query(ctx, collection.Query[githubevents.Row[githubevents.Check]]{
		Filters: map[string][]string{"status": {"requested", "queued", "waiting", "pending", "in_progress"}}})
	if err != nil {
		return nil, err
	}
	wanted := map[string]bool{}
	for _, pull := range pulls {
		wanted[pull.Value.HeadSHA] = true
	}
	stale := func(row githubevents.Row[githubevents.Check]) bool {
		return row.Value.Status != "completed" && now.Sub(row.At) > unfinished
	}
	for _, row := range running.Items {
		if shown(row.Value) && !stale(row) {
			wanted[row.Value.SHA] = true
		}
	}
	delete(wanted, "")
	out := map[commit]commitChecks{}
	if len(wanted) == 0 {
		return out, nil
	}
	shas := make([]string, 0, len(wanted))
	for sha := range wanted {
		shas = append(shas, sha)
	}
	rows, err := caches.Checks.Query(ctx, collection.Query[githubevents.Row[githubevents.Check]]{Filters: map[string][]string{"sha": shas}})
	if err != nil {
		return nil, err
	}
	for _, row := range rows.Items {
		if !shown(row.Value) || stale(row) {
			continue
		}
		of := commit{row.RepositoryID, row.Value.SHA}
		found := out[of]
		found.checks = append(found.checks, checkOf(row.Value))
		if row.At.After(found.at) {
			found.at = row.At
		}
		out[of] = found
	}
	return out, nil
}

func pullRow(pull githubevents.Row[git.PullRequest], repository githubevents.Repository) Row {
	value := pull.Value
	row := Row{Key: "pull/" + pull.ID, At: pull.At, ChangedAt: pull.At, Kind: RowPullRequest, Repository: repository.FullName, Sender: value.Author,
		Title: "#" + strconv.Itoa(value.Number) + " " + value.Title, Branch: value.Head, SHA: value.HeadSHA, URL: value.URL,
		Thread: thread(cmp.Or(value.HeadRepository, repository.FullName), value.Head)}
	row.State, row.Tone = pullState(false, false, value.Metadata != nil && value.Metadata.Draft)
	return row
}

func checksRow(of commit, found commitChecks, repository githubevents.Repository, branches []githubevents.Row[githubevents.Branch]) Row {
	row := Row{Key: fmt.Sprintf("checks/%s/%s", repository.FullName, of.sha), At: found.at, ChangedAt: found.at, Kind: RowCheck, Repository: repository.FullName, SHA: of.sha}
	for _, branch := range branches {
		if branch.RepositoryID == of.repository && branch.Value.SHA == of.sha {
			row.Branch = branch.Value.Name
		}
	}
	if repository.WebURL != "" {
		row.URL = repository.WebURL + "/commit/" + of.sha
	}
	row.Title, row.Thread = "Checks on "+cmp.Or(row.Branch, short(of.sha)), thread(repository.FullName, cmp.Or(row.Branch, of.sha))
	row.setChecks(found.checks)
	return row
}
