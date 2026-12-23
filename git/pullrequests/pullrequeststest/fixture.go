// Package pullrequeststest is a pull request collection over a local bare
// remote and an in-memory provider, for specs of code that reads pull requests
// through a pullrequests.Client.
package pullrequeststest

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/clicky/cache"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/pullrequests"
	"github.com/flanksource/commons-db/models"
)

// T is what the fixture needs of a test: *testing.T and GinkgoT() both serve.
type T interface {
	Helper()
	TempDir() string
	Cleanup(func())
	Fatalf(format string, args ...any)
	Errorf(format string, args ...any)
}

// DefaultRepository is the provider's name for the fixture repository.
const DefaultRepository = "acme/rules"

// Options configures New.
type Options struct {
	// Repository is the provider's name for the repository, owner/name; empty
	// is DefaultRepository. A pull request is a fork when its HeadRepository
	// names another one.
	Repository string
	// ProviderType is the models.ConnectionType* the repository presents as;
	// empty is GitHub.
	ProviderType string
	// Collection tunes the collection. Store defaults to an in-memory store,
	// Interval and OpenRefresh to an hour, so only an explicit Track tracks.
	Collection pullrequests.Options
}

// Fixture is a collection over one repository whose remote and provider a
// spec scripts.
type Fixture struct {
	t        T
	work     string
	Remote   string
	Scope    string
	Provider *Provider
	options  pullrequests.Options

	providerType string

	mu     sync.Mutex
	errors []error

	Collection *pullrequests.Collection
}

// New creates the fixture's remote with one commit, "initial", and opens its
// collection; Cleanup closes it.
func New(t T, options Options) *Fixture {
	t.Helper()
	repository := options.Repository
	if repository == "" {
		repository = DefaultRepository
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve the fixture directory: %v", err)
	}
	f := &Fixture{t: t, work: filepath.Join(root, "work"), Remote: filepath.Join(root, filepath.FromSlash(repository)+".git"),
		Scope: repository, Provider: NewProvider(), providerType: cmp.Or(options.ProviderType, models.ConnectionTypeGithub)}
	f.Provider.TypeName, f.Provider.Name = f.providerType, repository
	if err := os.MkdirAll(f.work, 0o755); err != nil {
		t.Fatalf("create the fixture work tree: %v", err)
	}
	f.git(f.work, "init", "-q", "-b", "main")
	f.Commit("initial")
	if err := os.MkdirAll(filepath.Dir(f.Remote), 0o755); err != nil {
		t.Fatalf("create the fixture remote directory: %v", err)
	}
	f.git(root, "clone", "-q", "--bare", f.work, f.Remote)
	f.options = options.Collection
	if f.options.Store == nil {
		f.options.Store = cache.NewMemory().(cache.ChangeStore)
	}
	if f.options.Interval == 0 {
		f.options.Interval = time.Hour
	}
	if f.options.OpenRefresh == 0 {
		f.options.OpenRefresh = time.Hour
	}
	f.Collection = f.Open()
	return f
}

// Open opens another collection over the fixture's store, as a restarted
// process would; Cleanup closes it.
func (f *Fixture) Open() *pullrequests.Collection {
	f.t.Helper()
	options := f.options
	if options.Open == nil {
		options.Open = func(context.Context, string) (*git.Repository, error) { return f.Repository() }
	}
	if options.OnError == nil {
		options.OnError = func(err error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.errors = append(f.errors, err)
		}
	}
	c, err := pullrequests.New(context.Background(), options)
	if err != nil {
		f.t.Fatalf("open the pull request collection: %v", err)
	}
	f.t.Cleanup(func() {
		if err := c.Close(context.Background()); err != nil {
			f.t.Errorf("close the pull request collection: %v", err)
		}
	})
	return c
}

// Repository is the fixture remote with the fake provider. It is read through
// its local path, and presents itself as Scope on ProviderType's host (GitHub
// unless set), so web links and fork judgement read as a hosted one's would.
func (f *Fixture) Repository() (*git.Repository, error) {
	repo, err := git.NewRepository(git.RepositoryOptions{URL: "file://" + f.Remote, Provider: f.Provider, ProviderType: "git"})
	if err != nil {
		return nil, err
	}
	owner, name, _ := strings.Cut(f.Scope, "/")
	repo.URL.Provider, repo.URL.Owner, repo.URL.Name = f.providerType, owner, name
	switch f.providerType {
	case models.ConnectionTypeAzureDevops:
		repo.URL.Host, repo.URL.Owner, repo.URL.Project = "dev.azure.com", "acme", owner
	case models.ConnectionTypeGitlab:
		repo.URL.Host = "gitlab.example.com"
	default:
		repo.URL.Host = "github.com"
	}
	return repo, nil
}

// Client opens the fixture scope's client.
func (f *Fixture) Client(ctx context.Context) *pullrequests.Client {
	f.t.Helper()
	client, err := f.Collection.Client(ctx, f.Scope)
	if err != nil {
		f.t.Fatalf("open the pull request client: %v", err)
	}
	return client
}

// Errors are what background tracking reported.
func (f *Fixture) Errors() []error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]error(nil), f.errors...)
}

// Commit adds a commit named name to the work tree and returns its SHA.
func (f *Fixture) Commit(name string) string {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.work, "file.txt"), []byte(name+"\n"), 0o644); err != nil {
		f.t.Fatalf("write fixture file: %v", err)
	}
	f.git(f.work, "add", "-A")
	f.git(f.work, "commit", "-q", "--allow-empty", "-m", name)
	sha := f.git(f.work, "rev-parse", "HEAD")
	if _, err := os.Stat(f.Remote); err == nil {
		f.git(f.work, "push", "-q", f.Remote, "HEAD:refs/heads/main", "--force")
	}
	return sha
}

// SetRef points the remote's ref (e.g. refs/pull/7/head) at sha, a commit Commit made.
func (f *Fixture) SetRef(ref, sha string) { f.t.Helper(); f.git(f.Remote, "update-ref", ref, sha) }

// DropRef deletes the remote's ref.
func (f *Fixture) DropRef(ref string) { f.t.Helper(); f.git(f.Remote, "update-ref", "-d", ref) }

func (f *Fixture) git(dir string, args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.org",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.org", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
