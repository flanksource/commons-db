package browse

import (
	"context"
	"errors"
	"time"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/models"
)

var (
	ErrInvalid           = errors.New("invalid git source")
	ErrUnknownConnection = errors.New("unknown git connection")
)

// Options configures New. PinTTL is how long a commit pin survives without a
// read when CachePrune prunes a mirror (prune is refused without one).
type Options struct {
	Catalog     func(context.Context) ([]models.Connection, error)
	Resolve     func(context.Context, string) (models.Connection, error)
	Cache       *git.Cache
	PinTTL      time.Duration
	Client      func(context.Context, string) (*git.Client, models.Connection, error)
	ClientScope func(context.Context) (string, error)
	// Catalogs serves the repository lists; share one across Services built per request so a list outlives the
	// request. Nil gives the Service its own, fresh for 30 seconds.
	Catalogs *CatalogCache
}

type Service struct {
	options  Options
	cache    *git.Cache
	clients  readMemo[openedClient]
	catalogs *CatalogCache
	refs     readMemo[git.RemoteRefs]
}

type openedClient struct {
	Client     *git.Client
	Connection models.Connection
}

type Opened struct {
	Client     *git.Client
	Repository *git.Repository
	Name       string
	Info       git.RepositoryInfo
}

type Request struct {
	Connection string   `json:"connection"`
	Repo       string   `json:"repo,omitempty"`
	Ref        string   `json:"ref,omitempty"`
	Path       string   `json:"path,omitempty"`
	Pipeline   string   `json:"pipeline,omitempty"`
	Branch     string   `json:"branch,omitempty"`
	Cursor     string   `json:"cursor,omitempty"`
	Limit      int      `json:"limit,omitempty"`
	Extensions []string `json:"extensions,omitempty"`
}

type Connection struct {
	Name string `json:"name"`
	Type string `json:"type"`
	URL  string `json:"url,omitempty"`
}

type Repository struct {
	Name          string `json:"name"`
	FullName      string `json:"fullName"`
	Namespace     string `json:"namespace,omitempty"`
	CloneURL      string `json:"cloneUrl,omitempty"`
	WebURL        string `json:"webUrl,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
	Private       bool   `json:"private,omitempty"`
	Archived      bool   `json:"archived,omitempty"`
}

// Ref is a branch or tag. Date, Author and Subject describe a branch's tip
// when its provider reports them (git.BranchTipReader).
type Ref struct {
	Name    string    `json:"name"`
	SHA     string    `json:"sha"`
	Date    time.Time `json:"date,omitzero"`
	Author  string    `json:"author,omitempty"`
	Subject string    `json:"subject,omitempty"`
}

type Refs struct {
	Branches []Ref `json:"branches"`
	Tags     []Ref `json:"tags"`
	Head     *Ref  `json:"head"`
}

// PullRequest is an open pull request. Name is its head branch and SHA its head
// commit; Repository is set when that branch is in another repository, a fork.
// It is empty too when the provider no longer knows a deleted fork.
type PullRequest struct {
	Number     int       `json:"number"`
	Title      string    `json:"title"`
	Name       string    `json:"name"`
	SHA        string    `json:"sha"`
	Base       string    `json:"base"`
	Author     string    `json:"author,omitempty"`
	Date       time.Time `json:"date,omitzero"`
	URL        string    `json:"url,omitempty"`
	Repository string    `json:"repository,omitempty"`
}

type Files struct {
	SHA   string   `json:"sha"`
	Paths []string `json:"paths"`
}

type Commit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
	Author  string `json:"author"`
	Date    string `json:"date"`
}
