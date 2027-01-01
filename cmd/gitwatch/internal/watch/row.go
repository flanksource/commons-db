package watch

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/commons-db/git/githubevents"
)

// Tone is how a state should look.
type Tone string

const (
	ToneOK      Tone = "ok"
	ToneBad     Tone = "bad"
	ToneWarn    Tone = "warn"
	ToneRunning Tone = "running"
	ToneDone    Tone = "done"
	ToneNone    Tone = "none"
)

// RowKind is what a row can be filtered by.
type RowKind string

const (
	RowPush        RowKind = "push"
	RowPullRequest RowKind = "pull_request"
	RowCheck       RowKind = "check"
	RowRepository  RowKind = "repository"
	RowOther       RowKind = "other"
)

// Row is one line of the live view: an event, or every check of one commit.
type Row struct {
	// Key stays the same when a later event changes the row.
	Key        string    `json:"key"`
	At         time.Time `json:"at"`
	ChangedAt  time.Time `json:"changedAt"`
	Kind       RowKind   `json:"kind"`
	Repository string    `json:"repository,omitempty"`
	Sender     string    `json:"sender,omitempty"`
	Title      string    `json:"title"`
	Verb       string    `json:"verb,omitempty"`
	State      string    `json:"state,omitempty"`
	Tone       Tone      `json:"tone"`
	// Thread is shared by everything about one branch, and its pull request.
	Thread string  `json:"thread"`
	Branch string  `json:"branch,omitempty"`
	SHA    string  `json:"sha,omitempty"`
	URL    string  `json:"url,omitempty"`
	Checks []Check `json:"checks,omitempty"`
}

// Check is the latest result of one check of a commit.
type Check struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Tone  Tone   `json:"tone"`
	URL   string `json:"url,omitempty"`

	StartedAt   time.Time `json:"startedAt,omitzero"`
	CompletedAt time.Time `json:"completedAt,omitzero"`
}

// covered are the events other ones already tell of: a branch is created and
// deleted by a push too, and a workflow's jobs are check runs.
var covered = []string{"check_suite", "workflow_run", "workflow_job", "create", "delete", githubevents.ReconcileEvent}

type named struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	Name    string `json:"name"`
	TagName string `json:"tag_name"`
	State   string `json:"state"`
	HTMLURL string `json:"html_url"`
}

// body is what a row shows of a webhook's payload.
type body struct {
	Ref        string `json:"ref"`
	After      string `json:"after"`
	Created    bool   `json:"created"`
	Deleted    bool   `json:"deleted"`
	Forced     bool   `json:"forced"`
	Compare    string `json:"compare"`
	Commits    []any  `json:"commits"`
	Repository named  `json:"repository"`

	PullRequest *struct {
		named
		Draft  bool `json:"draft"`
		Merged bool `json:"merged"`
		Head   struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo *struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
	} `json:"pull_request"`
	Review   *named `json:"review"`
	Comment  *named `json:"comment"`
	Issue    *named `json:"issue"`
	Release  *named `json:"release"`
	CheckRun *struct {
		CheckSuite struct {
			HeadBranch string `json:"head_branch"`
		} `json:"check_suite"`
	} `json:"check_run"`
	Branches []named `json:"branches"`
}

// describe is the row of an event, or false when other events already say it.
// What a check row adds up to is set by setChecks.
func describe(applied githubevents.Applied) (Row, bool, error) {
	event := applied.Event
	if slices.Contains(covered, event.Name) {
		return Row{}, false, nil
	}
	var b body
	if len(event.Payload) > 0 {
		if err := json.Unmarshal(event.Payload, &b); err != nil {
			return Row{}, false, fmt.Errorf("%s event %s: %w", event.Name, event.ID, err)
		}
	}
	row := Row{Key: event.ID, At: event.ReceivedAt, ChangedAt: event.ReceivedAt, Kind: RowOther, Repository: event.Repository, Sender: event.Sender,
		Title: sentence(event.Name), Verb: words(event.Action), Tone: ToneNone, Thread: event.ID, URL: b.Repository.HTMLURL}
	switch {
	case event.Name == "push":
		b.push(&row)
	case event.Name == "check_run" || event.Name == "status":
		return row, b.check(&row, applied), nil
	case b.PullRequest != nil:
		return row, b.pullRequest(&row, event), nil
	case event.Name == "repository":
		row.Kind, row.Title, row.Verb, row.State = RowRepository, event.Repository, words(event.Action), sentence(event.Action)
	case strings.HasPrefix(event.Name, "installation"):
		row.Kind, row.Title = RowRepository, "GitHub App access"
	case b.Issue != nil:
		row.Title, row.URL, row.State = fmt.Sprintf("#%d %s", b.Issue.Number, b.Issue.Title), b.Issue.HTMLURL, sentence(b.Issue.State)
		row.Thread = fmt.Sprintf("%s#%d", event.Repository, b.Issue.Number)
		if b.Comment != nil {
			row.URL, row.Verb = cmp.Or(b.Comment.HTMLURL, row.URL), "commented"
		}
	case b.Release != nil:
		row.Title, row.URL = "Release "+cmp.Or(b.Release.Name, b.Release.TagName), b.Release.HTMLURL
	}
	return row, true, nil
}

func (b body) push(row *Row) {
	row.Kind, row.Verb, row.SHA, row.URL = RowPush, "pushed", b.After, b.Compare
	name, isBranch := strings.CutPrefix(b.Ref, "refs/heads/")
	what := "Branch "
	if !isBranch {
		name, what = strings.TrimPrefix(b.Ref, "refs/tags/"), "Tag "
	} else {
		row.Branch, row.Thread = name, thread(row.Repository, name)
	}
	switch {
	case b.Deleted:
		row.Title, row.Verb, row.State, row.SHA = what+name+" deleted", "deleted", "Deleted", ""
	case len(b.Commits) == 0 && b.Created || !isBranch:
		row.Title, row.Verb, row.State = what+name+" created", "created", "Created"
	case b.Forced:
		row.Title, row.Verb, row.State, row.Tone = name+" rewritten", "force-pushed", "Force-pushed", ToneWarn
	case len(b.Commits) == 1:
		row.Title = "1 commit pushed to " + name
	default:
		row.Title = fmt.Sprintf("%d commits pushed to %s", len(b.Commits), name)
	}
}

// pullRequest says whether the event is news: a push to a branch of the
// repository itself has an event of its own.
func (b body) pullRequest(row *Row, event githubevents.Event) bool {
	pull := b.PullRequest
	head := event.Repository
	if pull.Head.Repo != nil {
		head = pull.Head.Repo.FullName
	}
	if event.Action == "synchronize" && head == event.Repository {
		return false
	}
	row.Kind, row.Title, row.URL = RowPullRequest, fmt.Sprintf("#%d %s", pull.Number, pull.Title), pull.HTMLURL
	row.Branch, row.SHA, row.Thread = pull.Head.Ref, pull.Head.SHA, thread(head, pull.Head.Ref)
	row.State, row.Tone = pullState(pull.State == "closed", pull.Merged, pull.Draft)
	switch event.Action {
	case "closed":
		row.Verb = strings.ToLower(row.State)
	case "synchronize":
		row.Verb = "pushed to it"
	case "ready_for_review":
		row.Verb = "marked it ready for review"
	case "review_requested":
		row.Verb = "asked for a review"
	}
	switch {
	case b.Review != nil && event.Action == "submitted":
		row.URL = cmp.Or(b.Review.HTMLURL, row.URL)
		switch b.Review.State {
		case "approved":
			row.Verb, row.State, row.Tone = "approved", "Approved", ToneOK
		case "changes_requested":
			row.Verb, row.State, row.Tone = "asked for changes", "Changes asked", ToneWarn
		default:
			row.Verb = "reviewed"
		}
	case b.Comment != nil:
		row.URL, row.Verb = cmp.Or(b.Comment.HTMLURL, row.URL), "commented on the code"
	}
	return true
}

func pullState(closed, merged, draft bool) (string, Tone) {
	switch {
	case merged:
		return "Merged", ToneDone
	case closed:
		return "Closed", ToneNone
	case draft:
		return "Draft", ToneNone
	}
	return "Open", ToneOK
}

// check says whether the event changed what is known of its check.
func (b body) check(row *Row, applied githubevents.Applied) bool {
	check := changedCheck(applied)
	if check == nil {
		return false
	}
	row.Kind, row.SHA, row.Key = RowCheck, check.SHA, "checks/"+row.Repository+"/"+check.SHA
	row.Verb, row.URL = "commit "+short(check.SHA), b.Repository.HTMLURL+"/commit/"+check.SHA
	if b.CheckRun != nil {
		row.Branch = b.CheckRun.CheckSuite.HeadBranch
	} else if len(b.Branches) > 0 {
		row.Branch = b.Branches[0].Name
	}
	row.Title, row.Thread = "Checks on "+cmp.Or(row.Branch, short(check.SHA)), thread(row.Repository, cmp.Or(row.Branch, check.SHA))
	return true
}

func changedCheck(applied githubevents.Applied) *githubevents.Check {
	for _, entity := range applied.Changed {
		if entity.Check != nil && shown(*entity.Check) {
			return entity.Check
		}
	}
	return nil
}

// shown says whether a check is one of its own, not a sum of others.
func shown(check githubevents.Check) bool { return check.Type == "check_run" || check.Type == "status" }

func checkOf(check githubevents.Check) Check {
	out := Check{Name: strings.TrimPrefix(check.Name, "github-actions/"), State: sentence(check.Conclusion), Tone: ToneNone, URL: check.URL, StartedAt: check.StartedAt, CompletedAt: check.CompletedAt}
	switch check.Conclusion {
	case "":
		out.State, out.Tone = sentence(check.Status), ToneRunning
	case "success":
		out.State, out.Tone = "Passed", ToneOK
	case "failure", "error", "timed_out", "startup_failure", "action_required":
		out.Tone = ToneBad
		if check.Conclusion == "failure" {
			out.State = "Failed"
		}
	case "cancelled", "stale":
		out.Tone = ToneWarn
	}
	return out
}

// setChecks sets a row's checks, and its state to what they add up to.
func (r *Row) setChecks(checks []Check) {
	slices.SortFunc(checks, func(a, b Check) int { return cmp.Compare(a.Name, b.Name) })
	r.Checks = checks
	failed, running, stopped := count(checks, ToneBad), count(checks, ToneRunning), count(checks, ToneWarn)
	switch {
	case failed > 0:
		r.State, r.Tone = fmt.Sprintf("%d failed", failed), ToneBad
	case running > 0:
		r.State, r.Tone = fmt.Sprintf("%d of %d done", len(checks)-running, len(checks)), ToneRunning
	case stopped > 0:
		r.State, r.Tone = fmt.Sprintf("%d stopped", stopped), ToneWarn
	default:
		r.State, r.Tone = "All passed", ToneOK
	}
}

func count(checks []Check, tone Tone) int {
	n := 0
	for _, check := range checks {
		if check.Tone == tone {
			n++
		}
	}
	return n
}

func thread(repository, branch string) string { return repository + "@" + branch }

func short(sha string) string { return sha[:min(7, len(sha))] }

func words(name string) string { return strings.ReplaceAll(name, "_", " ") }

func sentence(name string) string {
	if name == "" {
		return ""
	}
	name = words(name)
	return strings.ToUpper(name[:1]) + name[1:]
}
