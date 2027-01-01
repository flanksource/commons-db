package githubevents

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/flanksource/clicky/cache/collection"
	"github.com/flanksource/commons/logger"

	"github.com/flanksource/commons-db/git"
)

// retryRefresh is how long to leave a repository alone that could not be read.
const retryRefresh = 5 * time.Minute

// Lister reads what there is, whether or not an event told of it.
type Lister interface {
	Source
	// Repositories is every repository to keep in the caches.
	Repositories(ctx context.Context) ([]git.RepositoryInfo, error)
	OpenPullRequests(ctx context.Context, repository string) ([]git.PullRequest, error)
	// Branches is the commit each branch is at.
	Branches(ctx context.Context, repository string) (map[string]string, error)
}

// RefresherOptions configure NewRefresher.
type RefresherOptions struct {
	Lister Lister
	Caches *Caches
	Log    Log
	// Elected says whether this node is the one to read.
	Elected func() bool
	// Live says whether the caches of a stream are current, as Projector.Live
	// does: until then there is nothing to compare with.
	Live func(stream string) bool
	// Host is the GitHub host of the repositories; empty is DefaultHost.
	Host string
	// Active is how often to read a repository that is recent, and Quiet any
	// other; zero is 15 minutes and a day.
	Active, Quiet time.Duration
	// Recent is how long after its last change a repository or an open pull
	// request is recent; zero is ten days.
	Recent time.Duration
	// Discover is how often to list the repositories; zero is an hour.
	Discover time.Duration
	Now      func() time.Time
}

// Refresher reads from the API what the caches may have missed, such as
// everything from before the webhook was set up, and appends it to the log for
// every node. It reads what is active again: branches and open pull requests, the
// recent ones more often. What is final it leaves as it is: merged and closed pull
// requests, finished checks, and archived repositories once it has read them.
type Refresher struct {
	options    RefresherOptions
	discovered time.Time
	// refreshed is when each repository was read, and retry when one that failed
	// may be again. refreshed is nil until it is loaded.
	refreshed, retry map[repositoryRef]time.Time
}

type repositoryRef struct {
	account string
	id      int64
}

func NewRefresher(options RefresherOptions) (*Refresher, error) {
	if options.Lister == nil || options.Caches == nil || options.Log == nil || options.Elected == nil || options.Live == nil {
		return nil, errors.New("github events: a refresher needs a lister, caches, a log, an election and Live")
	}
	if options.Host == "" {
		options.Host = DefaultHost
	}
	for value, fallback := range map[*time.Duration]time.Duration{&options.Active: 15 * time.Minute, &options.Quiet: 24 * time.Hour,
		&options.Recent: 10 * 24 * time.Hour, &options.Discover: time.Hour} {
		if *value == 0 {
			*value = fallback
		}
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	return &Refresher{options: options, retry: map[repositoryRef]time.Time{}}, nil
}

// Run refreshes what is due until ctx ends.
func (r *Refresher) Run(ctx context.Context) {
	ticker := time.NewTicker(min(time.Minute, r.options.Active))
	defer ticker.Stop()
	for {
		if r.options.Elected() {
			if err := r.Pass(ctx); err != nil && ctx.Err() == nil {
				logger.Errorf("github events: refresh: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Pass lists the repositories if that is due, and reads each one that is.
func (r *Refresher) Pass(ctx context.Context) error {
	if r.refreshed == nil {
		refreshed, err := r.options.Caches.tables.refreshed(ctx)
		if err != nil {
			return err
		}
		r.refreshed = refreshed
	}
	var errs []error
	if now := r.options.Now(); now.Sub(r.discovered) >= r.options.Discover {
		if err := r.discover(ctx, now.UTC()); err != nil {
			errs = append(errs, fmt.Errorf("list the repositories: %w", err))
		} else {
			r.discovered = now
		}
	}
	repositories, err := r.options.Caches.Repositories.Query(ctx, collection.Query[Row[Repository]]{})
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, repository := range repositories.Items {
		if ctx.Err() != nil || !r.options.Elected() {
			break
		}
		if !r.options.Live(repository.Account) {
			continue
		}
		if err := r.refreshDue(ctx, repository); err != nil {
			errs = append(errs, fmt.Errorf("read %s: %w", repository.Value.FullName, err))
		}
	}
	return errors.Join(errs...)
}

// discover logs the repositories that are new or changed.
func (r *Refresher) discover(ctx context.Context, at time.Time) error {
	infos, err := r.options.Lister.Repositories(ctx)
	if err != nil {
		return err
	}
	found := map[string][]Entity{}
	for _, info := range infos {
		id, idErr := strconv.ParseInt(info.ID, 10, 64)
		owner, ownerErr := strconv.ParseInt(info.NamespaceID, 10, 64)
		if err := errors.Join(idErr, ownerErr); err != nil {
			return fmt.Errorf("repository %q has no id or owner id: %w", info.FullName, err)
		}
		stream := Stream(r.options.Host, owner)
		held, known, err := r.options.Caches.Repositories.Lookup(ctx, collection.Key{Scope: stream, ID: info.ID})
		if err != nil {
			return err
		}
		// What the list does not say stays.
		value := held.Value
		value.ID, value.FullName, value.DefaultBranch, value.Private, value.Archived, value.WebURL = id, info.FullName, info.DefaultBranch, info.Private, info.Archived, info.WebURL
		if known && value == held.Value && !info.UpdatedAt.After(held.At) {
			continue
		}
		if len(found[stream]) == 0 {
			if _, known, err = r.options.Caches.Accounts.Lookup(ctx, collection.Key{Scope: stream, ID: info.NamespaceID}); err != nil {
				return err
			} else if !known {
				found[stream] = append(found[stream], Entity{Kind: KindOrganization, ID: info.NamespaceID, Version: Version{at.UnixNano()}, At: at,
					Organization: &Organization{ID: owner, Login: info.Namespace}})
			}
		}
		found[stream] = append(found[stream], Entity{Kind: KindRepository, ID: info.ID, RepositoryID: id, Version: Version{at.Unix()}, At: info.UpdatedAt.UTC(), Repository: &value})
	}
	var errs []error
	for stream, entities := range found {
		errs = append(errs, logRead(ctx, r.options.Log, stream, at, entities))
	}
	return errors.Join(errs...)
}

func (r *Refresher) refreshDue(ctx context.Context, repository Row[Repository]) error {
	ref, now := repositoryRef{repository.Account, repository.RepositoryID}, r.options.Now().UTC()
	pulls, err := ofRepository(ctx, r.options.Caches.PullRequests, repository, map[string][]string{"state": {string(git.PullRequestOpen)}})
	if err != nil {
		return err
	}
	last, read := r.refreshed[ref]
	every := r.every(now, repository, pulls)
	if now.Before(r.retry[ref]) || read && (every == 0 || now.Sub(last) < every) {
		return nil
	}
	if err := r.refresh(ctx, now, repository, pulls); err != nil {
		r.retry[ref] = now.Add(retryRefresh)
		return err
	}
	delete(r.retry, ref)
	r.refreshed[ref] = now
	return r.options.Caches.tables.setRefreshed(ctx, ref, now)
}

// every is how often to read a repository; zero is never again.
func (r *Refresher) every(now time.Time, repository Row[Repository], open []Row[git.PullRequest]) time.Duration {
	if repository.Value.Archived {
		return 0
	}
	recent := now.Sub(repository.At) < r.options.Recent
	for _, pull := range open {
		recent = recent || now.Sub(pull.At) < r.options.Recent
	}
	if recent {
		return r.options.Active
	}
	return r.options.Quiet
}

func (r *Refresher) refresh(ctx context.Context, at time.Time, repository Row[Repository], open []Row[git.PullRequest]) error {
	pulls, err := r.pullRequests(ctx, at, repository, open)
	if err != nil {
		return err
	}
	branches, err := r.branches(ctx, at, repository)
	if err != nil {
		return err
	}
	return logRead(ctx, r.options.Log, repository.Account, at, append(pulls, branches...))
}

// pullRequests are the open ones that changed, and the ones held open that no
// longer are.
func (r *Refresher) pullRequests(ctx context.Context, at time.Time, repository Row[Repository], open []Row[git.PullRequest]) ([]Entity, error) {
	listed, err := r.options.Lister.OpenPullRequests(ctx, repository.Value.FullName)
	if err != nil {
		return nil, err
	}
	held := map[int]Row[git.PullRequest]{}
	for _, row := range open {
		held[row.Value.Number] = row
	}
	var out []Entity
	for _, pull := range listed {
		row, known := held[pull.Number]
		delete(held, pull.Number)
		if known && !pull.UpdatedAt.After(row.At) {
			continue
		}
		from := int64(fromList)
		if at.Sub(pull.UpdatedAt) < r.options.Recent {
			// As of a webhook, so that the Reconciler reads the rest of it.
			from = fromWebhook
		}
		out = append(out, pullEntity(repository.RepositoryID, pull, from, at))
	}
	for number, row := range held {
		pull, err := r.options.Lister.PullRequest(ctx, repository.Value.FullName, number)
		if isNotFound(err) {
			gone := pullEntity(repository.RepositoryID, row.Value, fromAPI, at)
			gone.Deleted, gone.At = true, at
			out = append(out, gone)
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, pullEntity(repository.RepositoryID, pull, fromAPI, at))
	}
	return out, nil
}

// branches are the ones that moved, appeared or are gone.
func (r *Refresher) branches(ctx context.Context, at time.Time, repository Row[Repository]) ([]Entity, error) {
	tips, err := r.options.Lister.Branches(ctx, repository.Value.FullName)
	if err != nil {
		return nil, err
	}
	rows, err := ofRepository(ctx, r.options.Caches.Branches, repository, nil)
	if err != nil {
		return nil, err
	}
	var out []Entity
	for _, row := range rows {
		sha, exists := tips[row.Value.Name]
		delete(tips, row.Value.Name)
		if !exists {
			sha = zeroSHA
		}
		if sha != row.Value.SHA {
			out = append(out, readBranch(repository.RepositoryID, row.Value.Name, sha, at))
		}
	}
	for name, sha := range tips {
		out = append(out, readBranch(repository.RepositoryID, name, sha, at))
	}
	return out, nil
}

func ofRepository[T any](ctx context.Context, rows *collection.Collection[Row[T]], repository Row[Repository], filters map[string][]string) ([]Row[T], error) {
	all := map[string][]string{"repository": {repository.ID}}
	for name, values := range filters {
		all[name] = values
	}
	page, err := rows.Query(ctx, collection.Query[Row[T]]{Scopes: []string{repository.Account}, Filters: all})
	return page.Items, err
}
