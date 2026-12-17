package comments

import (
	"fmt"
	"net/mail"
	"strings"
	"unicode"

	"github.com/flanksource/commons-db/git"
)

func (a Actor) signature() git.Signature {
	if a.ID == "" {
		return git.Signature{Name: "Git comments", Email: "comments@git.invalid"}
	}
	name := strings.TrimSpace(a.Label)
	if name == "" {
		name = a.ID
	}
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '<' || r == '>' {
			return ' '
		}
		return r
	}, name))
	kind := "user"
	if a.Kind == "agent" {
		kind = "agent"
	}
	email := kind + "-" + digest(a.Kind + "\x00" + a.ID)[:24] + "@git.invalid"
	if addr, err := mail.ParseAddress(a.ID); a.Kind == "user" && err == nil && addr.Address == a.ID {
		email = a.ID
	}
	return git.Signature{Name: name, Email: email}
}

func (t *transaction) commitMetadata() (git.Signature, string) {
	if len(t.events) == 0 {
		return Actor{}.signature(), t.subject()
	}
	author := t.events[0].author.signature()
	seen := map[git.Signature]bool{author: true}
	parts := []string{t.subject()}
	var trailers []string
	for _, item := range t.events {
		sig := item.author.signature()
		if !seen[sig] {
			trailers = append(trailers, fmt.Sprintf("Co-authored-by: %s <%s>", sig.Name, sig.Email))
			seen[sig] = true
		}
		if item.body != "" {
			parts = append(parts, item.body)
		}
	}
	if len(trailers) > 0 {
		parts = append(parts, strings.Join(trailers, "\n"))
	}
	// Cache.Log delimits records with RS and fields with NUL.
	return author, strings.NewReplacer("\x1e", `\x1e`, "\x00", `\x00`).Replace(strings.Join(parts, "\n\n"))
}
