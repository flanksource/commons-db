package githubevents

import (
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/flanksource/commons-db/git"
)

// Kind is what an Entity is.
type Kind string

const (
	KindOrganization Kind = "organization"
	// KindInstallation is the GitHub App's installation in the account.
	KindInstallation Kind = "installation"
	KindRepository   Kind = "repository"
	// KindGrant says whether the GitHub App may access a repository.
	KindGrant       Kind = "grant"
	KindBranch      Kind = "branch"
	KindPullRequest Kind = "pull_request"
	KindCheck       Kind = "check"
)

// Entity is one row of an account: one of the pointer fields, by Kind. A deleted
// one stays for a while as a tombstone, so a late event does not bring it back.
type Entity struct {
	Kind Kind   `json:"kind"`
	ID   string `json:"id"`
	// RepositoryID is the repository it belongs to, or is.
	RepositoryID int64     `json:"repositoryId,omitempty"`
	Version      Version   `json:"version"`
	At           time.Time `json:"at"`
	Deleted      bool      `json:"deleted,omitempty"`
	// Unsure says that events of the same version differ, so only the API can tell
	// which is right.
	Unsure bool `json:"unsure,omitempty"`

	Organization *Organization    `json:"organization,omitempty"`
	Installation *Installation    `json:"installation,omitempty"`
	Repository   *Repository      `json:"repository,omitempty"`
	Grant        *Grant           `json:"grant,omitempty"`
	Branch       *Branch          `json:"branch,omitempty"`
	PullRequest  *git.PullRequest `json:"pullRequest,omitempty"`
	Check        *Check           `json:"check,omitempty"`
}

// Version orders what was said about an entity, by its fields in turn. What they
// count differs by kind; the first is mostly GitHub's updated_at.
type Version [4]int64

// final is the version nothing supersedes.
var final = Version{math.MaxInt64}

func (v Version) compare(other Version) int { return slices.Compare(v[:], other[:]) }

type Organization struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

type Installation struct {
	ID        int64 `json:"id"`
	Suspended bool  `json:"suspended,omitempty"`
}

type Repository struct {
	ID            int64  `json:"id"`
	FullName      string `json:"fullName"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
	Visibility    string `json:"visibility,omitempty"`
	Private       bool   `json:"private,omitempty"`
	Archived      bool   `json:"archived,omitempty"`
	WebURL        string `json:"webUrl,omitempty"`
}

type Grant struct {
	InstallationID int64 `json:"installationId"`
}

type Branch struct {
	Name string `json:"name"`
	SHA  string `json:"sha"`
	// Pushes are the pushes of the version's second, which GitHub's times do not
	// order: the tip is the commit none of them started from.
	Pushes []Push `json:"pushes,omitempty"`
}

// Push moved a branch from one commit to another; zeroSHA is no commit.
type Push struct {
	Before string `json:"before"`
	After  string `json:"after"`
}

// Check is the latest result of one check of a commit: a check run, a check
// suite, a workflow run or a commit status.
type Check struct {
	SHA        string `json:"sha"`
	Type       string `json:"type"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion,omitempty"`
	URL        string `json:"url,omitempty"`
	// Branch is what the check ran for, when GitHub says so.
	Branch string `json:"branch,omitempty"`
	// StartedAt is zero for a check in the queue, and for a status.
	StartedAt   time.Time `json:"startedAt,omitzero"`
	CompletedAt time.Time `json:"completedAt,omitzero"`
}

const zeroSHA = "0000000000000000000000000000000000000000"

func (e Entity) key() string { return string(e.Kind) + "/" + e.ID }

func repositoryKey(id int64) string { return string(KindRepository) + "/" + strconv.FormatInt(id, 10) }

// merge is what held becomes with incoming, which may be older. It gives the same
// result in whatever order entities are merged.
func merge(held, incoming Entity) Entity {
	if order := incoming.Version.compare(held.Version); order != 0 {
		if order > 0 {
			return incoming
		}
		return held
	}
	if held.Branch != nil && incoming.Branch != nil && len(held.Branch.Pushes) > 0 && len(incoming.Branch.Pushes) > 0 {
		return mergePushes(held, incoming)
	}
	unsure := held.Unsure || incoming.Unsure
	held.Unsure, incoming.Unsure = false, false
	left, right := encode(held), encode(incoming)
	merged := held
	if right > left {
		merged = incoming
	}
	merged.Unsure = unsure || left != right
	return merged
}

func encode(e Entity) string {
	// A struct of plain fields always encodes.
	data, _ := json.Marshal(e)
	return string(data)
}

// mergePushes joins the pushes of one second and finds the tip they led to.
func mergePushes(held, incoming Entity) Entity {
	pushes := append(slices.Clone(held.Branch.Pushes), incoming.Branch.Pushes...)
	slices.SortFunc(pushes, func(a, b Push) int { return cmp.Or(cmp.Compare(a.Before, b.Before), cmp.Compare(a.After, b.After)) })
	pushes = slices.Compact(pushes)
	tip, sure := tipOf(pushes)
	merged := held
	merged.Branch = &Branch{Name: held.Branch.Name, SHA: tip, Pushes: pushes}
	merged.Deleted, merged.Unsure = tip == zeroSHA, !sure
	return merged
}

// tipOf is the commit pushes end at, or a fixed guess when they do not say.
func tipOf(pushes []Push) (tip string, sure bool) {
	var ends, all []string
	for _, push := range pushes {
		all = append(all, push.After)
		if !slices.ContainsFunc(pushes, func(other Push) bool { return other.Before == push.After }) {
			ends = append(ends, push.After)
		}
	}
	slices.Sort(ends)
	if ends = slices.Compact(ends); len(ends) == 1 {
		return ends[0], true
	}
	return slices.Max(all), false
}

// open says that the API can tell something about e that events did not: which of
// two is right, or whether an open pull request can be merged, which GitHub works
// out only when asked. What the API already answered is not open.
func (e Entity) open() bool {
	pull := e.PullRequest
	return e.Unsure || pull != nil && pull.State == git.PullRequestOpen && e.Version[1] == fromWebhook && unchecked(*pull)
}

func unchecked(pull git.PullRequest) bool {
	return pull.Metadata == nil || pull.Metadata.Mergeability == "checking"
}
