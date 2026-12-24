// Rewriting a pull request comment in place, named by the ID ListPullRequestActivity gave it.
package git

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// PullRequestCommentEdit replaces the body of the comment whose PullRequestActivity.ID is ID.
type PullRequestCommentEdit struct {
	ID   string
	Body string
}

// PullRequestCommentEditor rewrites a comment. The provider's permissions decide whether another
// author's may be edited (GitHub and GitLab let privileged users); a refusal is an APIError.
type PullRequestCommentEditor interface {
	EditPullRequestComment(ctx context.Context, repo RepoURL, number int, edit PullRequestCommentEdit) error
}

// commentID is the number after prefix in activity ID id.
func commentID(provider, id, prefix string) (int64, error) {
	raw, ok := strings.CutPrefix(id, prefix)
	number, err := strconv.ParseInt(raw, 10, 64)
	if !ok || err != nil || number <= 0 {
		return 0, fmt.Errorf("%s comment ID %q is not %s<number>", provider, id, prefix)
	}
	return number, nil
}

func (p *azureProvider) EditPullRequestComment(ctx context.Context, repo RepoURL, number int, edit PullRequestCommentEdit) error {
	if err := validateComment(number, edit.Body); err != nil {
		return err
	}
	threadPart, commentPart, ok := strings.Cut(edit.ID, ":comment:")
	if !ok {
		return fmt.Errorf("%s comment ID %q is not thread:<number>:comment:<number>", p.Type(), edit.ID)
	}
	thread, err := commentID(p.Type(), threadPart, "thread:")
	if err != nil {
		return err
	}
	comment, err := commentID(p.Type(), commentPart, "")
	if err != nil {
		return err
	}
	_, err = p.api.do(ctx, restRequest{Method: http.MethodPatch, Endpoint: p.threadsEndpoint(repo, number, fmt.Sprintf("/%d/comments/%d", thread, comment)),
		Body: map[string]any{"content": edit.Body}})
	return err
}

func (p *githubProvider) EditPullRequestComment(ctx context.Context, repo RepoURL, number int, edit PullRequestCommentEdit) error {
	if err := validateComment(number, edit.Body); err != nil {
		return err
	}
	kind := "issues"
	if strings.HasPrefix(edit.ID, "/pulls/") {
		kind = "pulls"
	}
	id, err := commentID(p.Type(), edit.ID, fmt.Sprintf("/%s/%d/comments:", kind, number))
	if err != nil {
		return err
	}
	_, err = p.api.do(ctx, restRequest{Method: http.MethodPatch, Endpoint: p.repoEndpoint(repo, fmt.Sprintf("/%s/comments/%d", kind, id)),
		Body: map[string]any{"body": edit.Body}})
	return err
}

func (p *gitlabProvider) EditPullRequestComment(ctx context.Context, repo RepoURL, number int, edit PullRequestCommentEdit) error {
	if err := validateComment(number, edit.Body); err != nil {
		return err
	}
	id, err := commentID(p.Type(), edit.ID, "note:")
	if err != nil {
		return err
	}
	_, err = p.api.do(ctx, restRequest{Method: http.MethodPut, Endpoint: p.mrEndpoint(repo, fmt.Sprintf("/%d/notes/%d", number, id)),
		Body: map[string]any{"body": edit.Body}})
	return err
}
