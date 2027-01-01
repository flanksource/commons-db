package githubevents

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/flanksource/commons-db/git"
)

type repositoryPayload struct {
	ID            int64     `json:"id"`
	FullName      string    `json:"full_name"`
	DefaultBranch string    `json:"default_branch"`
	Visibility    string    `json:"visibility"`
	Private       bool      `json:"private"`
	Archived      bool      `json:"archived"`
	HTMLURL       string    `json:"html_url"`
	UpdatedAt     time.Time `json:"updated_at"`
	// PushedAt is a number in a push event and a time in others.
	PushedAt json.RawMessage `json:"pushed_at"`
}

type checkPayload struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	HeadSHA     string     `json:"head_sha"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	HTMLURL     string     `json:"html_url"`
	StartedAt   time.Time  `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	RunAttempt  int64      `json:"run_attempt"`
	// HeadBranch is of a suite and a workflow run. A check run has it in its suite.
	HeadBranch string `json:"head_branch"`
	CheckSuite struct {
		HeadBranch string `json:"head_branch"`
	} `json:"check_suite"`
	// CreatedAt and RunStartedAt are when a suite and a workflow run started.
	CreatedAt    time.Time `json:"created_at"`
	RunStartedAt time.Time `json:"run_started_at"`
	App          struct {
		Slug string `json:"slug"`
	} `json:"app"`
}

// ran is when the check started and ended, each zero until it did.
func (c checkPayload) ran() (started, completed time.Time) {
	if c.Status != "in_progress" && c.Status != "completed" {
		return started, completed
	}
	started = cmp.Or(c.StartedAt, c.RunStartedAt, c.CreatedAt)
	if c.Status == "completed" {
		completed = c.UpdatedAt
		if c.CompletedAt != nil {
			completed = *c.CompletedAt
		}
	}
	return started.UTC(), completed.UTC()
}

// payload is the parts of a webhook's body that say something about an entity.
type payload struct {
	Repository   *repositoryPayload `json:"repository"`
	Organization *account           `json:"organization"`
	Installation *struct {
		ID          int64      `json:"id"`
		Account     *account   `json:"account"`
		UpdatedAt   time.Time  `json:"updated_at"`
		SuspendedAt *time.Time `json:"suspended_at"`
	} `json:"installation"`
	PullRequest json.RawMessage     `json:"pull_request"`
	Ref         string              `json:"ref"`
	Before      string              `json:"before"`
	After       string              `json:"after"`
	CheckRun    *checkPayload       `json:"check_run"`
	CheckSuite  *checkPayload       `json:"check_suite"`
	WorkflowRun *checkPayload       `json:"workflow_run"`
	Repos       []repositoryPayload `json:"repositories"`
	Added       []repositoryPayload `json:"repositories_added"`
	Removed     []repositoryPayload `json:"repositories_removed"`

	// A status event is the status itself.
	ID        int64     `json:"id"`
	SHA       string    `json:"sha"`
	Context   string    `json:"context"`
	State     string    `json:"state"`
	TargetURL string    `json:"target_url"`
	UpdatedAt time.Time `json:"updated_at"`
	Branches  []struct {
		Name string `json:"name"`
	} `json:"branches"`
}

// entities is what event says, each with its version. An event of a type that is
// not known, or whose payload was dropped, says nothing but what every one does.
func entities(event Event) ([]Entity, error) {
	if len(event.Payload) == 0 {
		return nil, nil
	}
	if event.Name == ReconcileEvent {
		var read reconciled
		if err := json.Unmarshal(event.Payload, &read); err != nil {
			return nil, fmt.Errorf("decode reconcile event %s: %w", event.ID, err)
		}
		return read.Entities, nil
	}
	var p payload
	if err := json.Unmarshal(event.Payload, &p); err != nil {
		return nil, fmt.Errorf("decode %s event %s: %w", event.Name, event.ID, err)
	}
	out := p.account(event)
	out = append(out, p.repository(event)...)
	switch event.Name {
	case "push":
		branch, err := p.branch(event)
		return append(out, branch...), err
	case "pull_request", "pull_request_review", "pull_request_review_comment", "pull_request_review_thread":
		pull, err := p.pull(event)
		return append(out, pull...), err
	case "check_run", "check_suite", "workflow_run", "status":
		return append(out, p.check(event)...), nil
	}
	return out, nil
}

// account is the account the event belongs to, and the App's installation in it.
// GitHub dates no account, so its name is the one of the event received last.
func (p payload) account(event Event) []Entity {
	id := strconv.FormatInt(event.OwnerID, 10)
	var out []Entity
	if event.Owner != "" {
		organization := Entity{Kind: KindOrganization, ID: id, Version: Version{event.ReceivedAt.UnixNano()}, At: event.ReceivedAt,
			Organization: &Organization{ID: event.OwnerID, Login: event.Owner}}
		if event.Name == "organization" && event.Action == "deleted" {
			organization.Version, organization.Deleted = final, true
		}
		out = append(out, organization)
	}
	if event.Name == "installation" && p.Installation != nil {
		installation := Entity{Kind: KindInstallation, ID: id, Version: Version{p.Installation.UpdatedAt.Unix(), event.ReceivedAt.UnixNano()}, At: event.ReceivedAt,
			Installation: &Installation{ID: p.Installation.ID, Suspended: p.Installation.SuspendedAt != nil}}
		if event.Action == "deleted" {
			// One installed again has a higher id, and a later time.
			installation.Deleted = true
		}
		out = append(out, installation)
	}
	return out
}

// repository is what the event says of its repository, and of the ones an
// installation gained or lost.
func (p payload) repository(event Event) []Entity {
	var out []Entity
	if r := p.Repository; r != nil && r.ID != 0 {
		entity := r.entity(event)
		if event.Name == "repository" && event.Action == "deleted" {
			entity.Deleted, entity.Version, entity.At = true, final, event.ReceivedAt
		}
		out = append(out, entity)
	}
	if p.Installation == nil || event.Name != "installation" && event.Name != "installation_repositories" {
		return out
	}
	rank := map[bool]int64{true: 1}
	grant := func(repos []repositoryPayload, lost bool) {
		for _, r := range repos {
			out = append(out, r.entity(event), Entity{Kind: KindGrant, ID: strconv.FormatInt(r.ID, 10), RepositoryID: r.ID,
				Version: Version{max(p.Installation.UpdatedAt.Unix(), event.ReceivedAt.Unix()), rank[lost]}, At: event.ReceivedAt, Deleted: lost, Grant: &Grant{InstallationID: p.Installation.ID}})
		}
	}
	grant(p.Repos, event.Action == "deleted")
	grant(p.Added, false)
	grant(p.Removed, true)
	return out
}

func (r repositoryPayload) entity(event Event) Entity {
	entity := Entity{Kind: KindRepository, ID: strconv.FormatInt(r.ID, 10), RepositoryID: r.ID, At: r.UpdatedAt.UTC(),
		Repository: &Repository{ID: r.ID, FullName: r.FullName, DefaultBranch: r.DefaultBranch, Visibility: r.Visibility, Private: r.Private, Archived: r.Archived, WebURL: r.HTMLURL}}
	// An installation lists repositories by name only, without a time.
	if !r.UpdatedAt.IsZero() {
		entity.Version = Version{r.UpdatedAt.Unix(), event.ReceivedAt.UnixNano()}
	}
	return entity
}

func (p payload) branch(event Event) ([]Entity, error) {
	name, ok := strings.CutPrefix(p.Ref, "refs/heads/")
	if !ok || p.Repository == nil {
		return nil, nil
	}
	pushed, err := p.Repository.pushedAt()
	if err != nil {
		return nil, fmt.Errorf("push event %s: %w", event.ID, err)
	}
	entity := branchEntity(p.Repository.ID, name, p.After)
	entity.Version, entity.At = Version{pushed}, time.Unix(pushed, 0).UTC()
	entity.Branch.Pushes = []Push{{Before: p.Before, After: p.After}}
	return []Entity{entity}, nil
}

func branchEntity(repository int64, name, sha string) Entity {
	return Entity{Kind: KindBranch, ID: strconv.FormatInt(repository, 10) + "/" + name, RepositoryID: repository,
		Deleted: sha == zeroSHA, Branch: &Branch{Name: name, SHA: sha}}
}

func (r repositoryPayload) pushedAt() (int64, error) {
	var seconds int64
	if json.Unmarshal(r.PushedAt, &seconds) == nil && seconds > 0 {
		return seconds, nil
	}
	var at time.Time
	if err := json.Unmarshal(r.PushedAt, &at); err != nil || at.IsZero() {
		return 0, fmt.Errorf("pushed_at %q is not a time", string(r.PushedAt))
	}
	return at.Unix(), nil
}

func (p payload) pull(event Event) ([]Entity, error) {
	if len(p.PullRequest) == 0 {
		return nil, nil
	}
	pull, err := git.DecodeGitHubPullRequest(p.PullRequest)
	if err != nil {
		return nil, fmt.Errorf("%s event %s: %w", event.Name, event.ID, err)
	}
	return []Entity{pullEntity(event.RepositoryID, pull, fromWebhook, time.Time{})}, nil
}

// Where a pull request was seen, by how much that says: of two that GitHub dates
// the same, the higher is right. A list does not say whether it can be merged.
const (
	fromList    = -1
	fromWebhook = 0
	fromAPI     = 1
)

// pullEntity is pull as it was seen, by the API at read. Of two seen alike the
// merged one is right.
func pullEntity(repository int64, pull git.PullRequest, from int64, read time.Time) Entity {
	version := Version{pull.UpdatedAt.Unix(), from}
	if from == fromAPI {
		version[2] = read.UnixNano()
	}
	if pull.State == git.PullRequestMerged {
		version[3] = 1
	}
	return Entity{Kind: KindPullRequest, ID: strconv.FormatInt(repository, 10) + "/" + strconv.Itoa(pull.Number), RepositoryID: repository,
		Version: version, At: pull.UpdatedAt.UTC(), PullRequest: &pull}
}

// statusRank orders the states of one check run, which no time does.
var statusRank = map[string]int64{"requested": 0, "queued": 1, "waiting": 1, "pending": 1, "in_progress": 2, "completed": 3}

// check is the check event is about. A later run of it has a higher id, or a
// higher attempt of the same one.
func (p payload) check(event Event) []Entity {
	check := Check{Type: event.Name}
	var version Version
	var at time.Time
	source := p.CheckRun
	switch event.Name {
	case "check_suite":
		source = p.CheckSuite
	case "workflow_run":
		source = p.WorkflowRun
	case "status":
		if p.SHA == "" {
			return nil
		}
		check.SHA, check.Name, check.Status, check.Conclusion, check.URL = p.SHA, p.Context, "completed", p.State, p.TargetURL
		if p.State == "pending" {
			check.Status, check.Conclusion = "pending", ""
		}
		if len(p.Branches) > 0 {
			check.Branch = p.Branches[0].Name
		}
		version, at = Version{p.ID}, p.UpdatedAt
	}
	if event.Name != "status" {
		if source == nil || source.HeadSHA == "" {
			return nil
		}
		check.SHA, check.Status, check.Conclusion, check.URL = source.HeadSHA, source.Status, source.Conclusion, source.HTMLURL
		check.Name = strings.Trim(source.App.Slug+"/"+source.Name, "/")
		check.Branch = cmp.Or(source.HeadBranch, source.CheckSuite.HeadBranch)
		check.StartedAt, check.CompletedAt = source.ran()
		at = source.UpdatedAt
		if at.IsZero() {
			at = source.StartedAt
		}
		if source.CompletedAt != nil && source.CompletedAt.After(at) {
			at = *source.CompletedAt
		}
		version = Version{source.ID, source.RunAttempt, statusRank[source.Status], at.Unix()}
		// A suite is run again under its id.
		if event.Name == "check_suite" {
			version = Version{source.ID, at.Unix(), statusRank[source.Status]}
		}
	}
	return []Entity{{Kind: KindCheck, ID: strconv.FormatInt(event.RepositoryID, 10) + "/" + check.SHA + "/" + check.Type + "/" + check.Name,
		RepositoryID: event.RepositoryID, Version: version, At: at.UTC(), Check: &check}}
}
