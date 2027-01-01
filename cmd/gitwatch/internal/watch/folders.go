package watch

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/clicky/cache/collection"

	"github.com/flanksource/commons-db/git/githubevents"
)

// checkFolder is the checks of one branch of a repository. Branch is empty for the
// ones that GitHub did not name a branch of.
type checkFolder struct {
	Repository string       `json:"repository"`
	Branch     string       `json:"branch"`
	Checks     int          `json:"checks"`
	Tones      map[Tone]int `json:"tones"`
	At         time.Time    `json:"at"`
}

// readCheckFolders counts the checks that have tone and text, when those are not
// empty, by branch. The newest folder comes first.
func readCheckFolders(ctx context.Context, caches *githubevents.Caches, tone Tone, text string) ([]checkFolder, error) {
	repositories, err := repositoryNames(ctx, caches)
	if err != nil {
		return nil, err
	}
	rows, err := caches.Checks.Query(ctx, collection.Query[githubevents.Row[githubevents.Check]]{})
	if err != nil {
		return nil, err
	}
	text = strings.ToLower(strings.TrimSpace(text))
	folders := map[[2]string]*checkFolder{}
	for _, row := range rows.Items {
		check, repository := row.Value, repositories[row.RepositoryID].FullName
		of := checkOf(check).Tone
		if tone != "" && of != tone || !strings.Contains(strings.ToLower(strings.Join([]string{check.Name, repository, check.Branch, check.Type, check.SHA}, "\n")), text) {
			continue
		}
		key := [2]string{repository, check.Branch}
		folder := folders[key]
		if folder == nil {
			folder = &checkFolder{Repository: repository, Branch: check.Branch, Tones: map[Tone]int{}}
			folders[key] = folder
		}
		folder.Checks++
		folder.Tones[of]++
		if row.At.After(folder.At) {
			folder.At = row.At
		}
	}
	out := make([]checkFolder, 0, len(folders))
	for _, folder := range folders {
		out = append(out, *folder)
	}
	slices.SortFunc(out, func(a, b checkFolder) int {
		if order := b.At.Compare(a.At); order != 0 {
			return order
		}
		return strings.Compare(a.Repository+"\n"+a.Branch, b.Repository+"\n"+b.Branch)
	})
	return out, nil
}

func (w *Watch) checkFolders(out http.ResponseWriter, request *http.Request) {
	query := request.URL.Query()
	folders, err := readCheckFolders(request.Context(), w.caches, Tone(query.Get("tone")), query.Get("search"))
	if err != nil {
		http.Error(out, err.Error(), http.StatusInternalServerError)
		return
	}
	out.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(out).Encode(folders)
}
