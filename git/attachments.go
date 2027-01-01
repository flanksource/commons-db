package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/flanksource/commons-db/models"
	commonshttp "github.com/flanksource/commons/http"
	"golang.org/x/net/html"
)

// ErrAttachmentUnavailable means the forge does not give these credentials
// the attachment: it was deleted, or its kind cannot be read through the API.
var ErrAttachmentUnavailable = errors.New("the attachment cannot be read from its forge")

// Attachment is a file uploaded to a pull request or a comment. Link is as
// written in the Markdown and identifies it; it never carries a signature.
type Attachment struct {
	Link string `json:"link"`
	Name string `json:"name"`
}

// AttachmentRequest names an attachment linked from a pull request.
type AttachmentRequest struct {
	Repository  RepoURL
	PullRequest int
	Link        string
}

// AttachmentReader downloads attachments with the provider's credentials.
type AttachmentReader interface {
	DownloadAttachment(ctx context.Context, request AttachmentRequest, out io.Writer) error
}

const (
	attachmentUUID = `[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}`
	// attachmentName allows a balanced pair of parentheses, which also end a Markdown link.
	attachmentName = `((?:[^\s()<>"'\[\]\\?#/]|\([^\s()<>"'\[\]\\?#/]*\))+)`
)

var attachmentUUIDPattern = regexp.MustCompile(attachmentUUID)

// attachmentPattern matches the repository's attachment links; its last
// non-empty group is the file's name.
func (u RepoURL) attachmentPattern() (*regexp.Regexp, error) {
	host, repository := regexp.QuoteMeta("https://"+u.WebHost()), regexp.QuoteMeta("/"+u.Owner+"/"+u.Name)
	switch u.Provider {
	case models.ConnectionTypeGithub:
		return regexp.Compile(`(?i)` + host + `(?:/user-attachments|` + repository + `)/(?:assets/(?:[0-9]+/)?(` + attachmentUUID + `)|files/[0-9]+/` + attachmentName + `)`)
	case models.ConnectionTypeGitlab:
		return regexp.Compile(`(?:(?i:` + host + repository + `)(?:/-)?)?/uploads/([0-9a-f]{32})/` + attachmentName)
	case models.ConnectionTypeAzureDevops:
		// A link may name the project and repository by ID instead.
		base := strings.TrimSuffix(u.azureWebBase(), "/"+url.PathEscape(u.Project)+"/_git/"+url.PathEscape(u.Name))
		named := func(name string) string {
			return `(?:` + regexp.QuoteMeta(url.PathEscape(name)) + `|` + attachmentUUID + `)`
		}
		return regexp.Compile(`(?i)` + regexp.QuoteMeta(base) + `/` + named(u.Project) + `/_apis/git/repositories/` + named(u.Name) + `/pullRequests/([0-9]+)/attachments/` + attachmentName)
	}
	return nil, fmt.Errorf("%w: a %s repository has no attachments", ErrAttachmentUnavailable, u.Provider)
}

// Attachments lists the attachments of this repository's forge that markdown
// links to, each once, in order. Another repository's uploads are not listed.
func (u RepoURL) Attachments(markdown string) []Attachment {
	pattern, err := u.attachmentPattern()
	if err != nil {
		return nil
	}
	var found []Attachment
	for _, at := range pattern.FindAllStringSubmatchIndex(markdown, -1) {
		match := pattern.FindStringSubmatch(markdown[at[0]:at[1]])
		// A relative link inside a longer URL is another project's upload.
		if strings.HasPrefix(match[0], "/") && at[0] > 0 && !strings.ContainsRune(" \t\r\n(\"'<[=`", rune(markdown[at[0]-1])) {
			continue
		}
		if !slices.ContainsFunc(found, func(a Attachment) bool { return a.Link == match[0] }) {
			found = append(found, Attachment{Link: match[0], Name: attachmentFilename(match)})
		}
	}
	return found
}

func attachmentFilename(match []string) string {
	name := match[len(match)-1]
	if name == "" {
		return match[1]
	}
	if unescaped, err := url.PathUnescape(name); err == nil {
		return path.Base(unescaped)
	}
	return name
}

// attachmentMatch parses link, refusing anything that is not wholly an
// attachment link of the repository.
func (r AttachmentRequest) match() ([]string, error) {
	pattern, err := r.Repository.attachmentPattern()
	if err != nil {
		return nil, err
	}
	match := pattern.FindStringSubmatch(r.Link)
	if match == nil || match[0] != r.Link {
		return nil, fmt.Errorf("%w: it is not an attachment of %s", ErrAttachmentUnavailable, r.Repository.Redacted())
	}
	return match, nil
}

// unavailable reports a refused or missing attachment as ErrAttachmentUnavailable.
func unavailable(err error) error {
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden, http.StatusUnauthorized, http.StatusGone} {
		if isStatus(err, status) {
			return fmt.Errorf("%w: %w", ErrAttachmentUnavailable, err)
		}
	}
	return err
}

// DownloadAttachment reads an upload through the project's uploads API.
func (p *gitlabProvider) DownloadAttachment(ctx context.Context, request AttachmentRequest, out io.Writer) error {
	match, err := request.match()
	if err != nil {
		return err
	}
	_, err = p.api.do(ctx, restRequest{Method: http.MethodGet, Out: out,
		Endpoint: p.projectEndpoint(request.Repository, "/uploads/"+match[1]+"/"+url.PathEscape(attachmentFilename(match)))})
	return unavailable(err)
}

// DownloadAttachment reads the attachment from the request's own repository
// and pull request. A repository the link names by ID is taken to be that one.
func (p *azureProvider) DownloadAttachment(ctx context.Context, request AttachmentRequest, out io.Writer) error {
	match, err := request.match()
	if err != nil {
		return err
	}
	if match[1] != fmt.Sprint(request.PullRequest) {
		return fmt.Errorf("%w: it belongs to pull request %s, not %d", ErrAttachmentUnavailable, match[1], request.PullRequest)
	}
	_, err = p.api.do(ctx, restRequest{Method: http.MethodGet, Out: out,
		Endpoint: p.repoEndpoint(request.Repository, "/pullRequests/"+match[1]+"/attachments/"+url.PathEscape(attachmentFilename(match)))})
	return unavailable(err)
}

const (
	githubHTMLMedia = "application/vnd.github.html+json"
	// githubPrivateImages serves a private repository's images to whoever holds a signed address.
	githubPrivateImages = "private-user-images.githubusercontent.com"
)

// DownloadAttachment reads an image or video through the short-lived signed
// address GitHub puts in the pull request's rendered body. GitHub offers an
// installation token no such address for other files, so those, and media the
// body does not show, are read without credentials: only a public
// repository's are served.
func (p *githubProvider) DownloadAttachment(ctx context.Context, request AttachmentRequest, out io.Writer) error {
	match, err := request.match()
	if err != nil {
		return err
	}
	address := request.Link
	if media := attachmentUUIDPattern.FindString(match[1]); media != "" && request.PullRequest > 0 {
		signed, err := p.signedMedia(ctx, request, media)
		if err != nil {
			return err
		}
		if signed != "" {
			address = signed
		}
	}
	client, err := p.api.anonymous()
	if err != nil {
		return err
	}
	response, err := client.R(ctx).Do(http.MethodGet, address)
	if err != nil {
		return fmt.Errorf("download attachment %s: %w", request.Link, withoutSignature(err))
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return unavailable(&APIError{Provider: p.api.provider, Method: http.MethodGet, URL: request.Link, StatusCode: response.StatusCode})
	}
	if _, err := io.Copy(out, response.Body); err != nil {
		return fmt.Errorf("download attachment %s: %w", request.Link, err)
	}
	return nil
}

// withoutSignature drops the signed address a transport error quotes.
func withoutSignature(err error) error {
	if failed, ok := errors.AsType[*url.Error](err); ok {
		return failed.Err
	}
	return err
}

// signedMedia finds the address of the media with this UUID in the pull
// request's rendered body, or "" when the body does not show it.
func (p *githubProvider) signedMedia(ctx context.Context, request AttachmentRequest, uuid string) (string, error) {
	var pull struct {
		BodyHTML string `json:"body_html"`
	}
	endpoint := p.api.endpoint(fmt.Sprintf("%s/pulls/%d", githubRepositoryPath(request.Repository.Owner, request.Repository.Name), request.PullRequest), nil)
	if _, err := p.api.do(ctx, restRequest{Method: http.MethodGet, Endpoint: endpoint, Accept: githubHTMLMedia, Out: &pull}); err != nil {
		return "", unavailable(err)
	}
	document, err := html.Parse(strings.NewReader(pull.BodyHTML))
	if err != nil {
		return "", fmt.Errorf("parse the rendered body of pull request %d: %w", request.PullRequest, err)
	}
	for node := range document.Descendants() {
		for _, attribute := range node.Attr {
			if attribute.Key != "src" {
				continue
			}
			source, err := url.Parse(attribute.Val)
			if err == nil && source.Scheme == "https" && strings.Contains(strings.ToLower(source.Path), strings.ToLower(uuid)) &&
				(strings.EqualFold(source.Host, githubPrivateImages) || strings.EqualFold(source.Host, request.Repository.WebHost())) {
				return source.String(), nil
			}
		}
	}
	return "", nil
}

// anonymous is a client with the connection's TLS and address limits but none
// of its credentials, for addresses outside the API. It stays on HTTPS.
func (c *restClient) anonymous() (*commonshttp.Client, error) {
	client, err := commonshttp.NewClient().TLSConfig(c.tls)
	if err != nil {
		return nil, fmt.Errorf("%s download TLS: %w", c.provider, err)
	}
	client.Timeout(restTimeout).DisableKeepAlive(true).Use(requireAPIOrigin(c.provider, ""))
	if c.defensive {
		client.Use(commonshttp.Defensive(commonshttp.DefensiveOptions{Public: true, Redirect: true}))
	}
	return client, nil
}
