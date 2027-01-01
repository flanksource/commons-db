package watch_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func (p *process) table(name string, query url.Values) ([]object, *httptest.ResponseRecorder) {
	GinkgoHelper()
	answer := p.get("/api/caches/"+name+"?"+query.Encode(), func(r *http.Request) { r.Header.Set("Prefer", "count=exact") })
	Expect(answer.Code).To(BeNumerically("<", 300), answer.Body.String())
	var rows []object
	Expect(json.Unmarshal(answer.Body.Bytes(), &rows)).To(Succeed())
	return rows, answer
}

func names(rows []object, field string) []any {
	out := []any{}
	for _, row := range rows {
		out = append(out, row[field])
	}
	return out
}

var _ = Describe("the L0 caches", func() {
	var p *process

	BeforeEach(func() {
		p = run(GinkgoT().TempDir())
		view := p.open()
		p.send("push", push(1, 2))
		p.send("pull_request", pull(2, "opened"))
		p.send("check_run", check(3, "build", "completed", "success"))
		p.send("check_run", check(4, "test", "completed", "failure"))
		Eventually(view.list(failing)).Should(HaveLen(1))
	})

	It("are tables with the repository's name", func() {
		for table, want := range map[string]object{
			"accounts":     {"login": "acme"},
			"repositories": {"name": "acme/rules", "url": "https://github.com/acme/rules"},
			"branches":     {"repository": "acme/rules", "name": "feature", "sha": sha("a"), "thread": "acme/rules@feature"},
			"pull-requests": {"repository": "acme/rules", "number": 5.0, "title": "Check owners", "state": "open", "author": "sam", "head": "feature", "base": "main", "sha": sha("a"),
				"label": "Open", "tone": "ok", "thread": "acme/rules@feature"},
		} {
			rows, _ := p.table(table, nil)
			Expect(rows).To(HaveLen(1), table)
			for field, value := range want {
				Expect(rows[0]).To(HaveKeyWithValue(field, value), table)
			}
			Expect(rows[0]["key"]).NotTo(BeEmpty(), table)
			Expect(rows[0]["at"]).NotTo(BeEmpty(), table)
		}
	})

	It("are sorted, filtered, searched and paged by the server", func() {
		rows, _ := p.table("checks", url.Values{"order": {"name.desc"}})
		Expect(names(rows, "name")).To(Equal([]any{"github-actions/test", "github-actions/build"}))
		rows, _ = p.table("checks", url.Values{"order": {"at.desc"}, "limit": {"1"}, "offset": {"1"}})
		Expect(names(rows, "name")).To(Equal([]any{"github-actions/build"}))
		rows, answer := p.table("checks", url.Values{"order": {"at.desc"}, "limit": {"1"}})
		Expect(names(rows, "name")).To(Equal([]any{"github-actions/test"}))
		Expect(answer.Header().Get("Content-Range")).To(Equal("0-0/2"))
		rows, _ = p.table("checks", url.Values{"conclusion": {"eq.failure"}})
		Expect(names(rows, "name")).To(Equal([]any{"github-actions/test"}))
		rows, _ = p.table("checks", url.Values{"or": {`(name.ilike."*UIL*",sha.ilike."*UIL*")`}})
		Expect(names(rows, "name")).To(Equal([]any{"github-actions/build"}))
		rows, _ = p.table("checks", url.Values{"or": {`(name.ilike."*a, (b*",sha.ilike."*a, (b*")`}})
		Expect(rows).To(BeEmpty())
	})

	It("group checks into folders of a repository's branch", func() {
		p.send("status", payload(5, object{"id": 1, "sha": sha("c"), "context": "cla", "state": "success", "updated_at": at(5)}))
		folders := func(query string) []object {
			answer := p.get("/api/check-folders?"+query, nil)
			ExpectWithOffset(1, answer.Code).To(Equal(http.StatusOK), answer.Body.String())
			var out []object
			ExpectWithOffset(1, json.Unmarshal(answer.Body.Bytes(), &out)).To(Succeed())
			return out
		}
		Eventually(func() []object { return folders("") }).Should(HaveLen(2))
		Expect(folders("")[0]).To(And(HaveKeyWithValue("branch", ""), HaveKeyWithValue("checks", 1.0)), "the newest comes first")
		Expect(folders("")[1]).To(And(HaveKeyWithValue("repository", "acme/rules"), HaveKeyWithValue("branch", "feature"), HaveKeyWithValue("checks", 2.0),
			HaveKeyWithValue("tones", HaveKeyWithValue("bad", 1.0))))
		Expect(folders("tone=bad")).To(HaveLen(1))
		Expect(folders("search=UIL")).To(ConsistOf(HaveKeyWithValue("checks", 1.0)))
		Expect(folders("search=nothing")).To(BeEmpty())
		rows, _ := p.table("checks", url.Values{"branch": {"eq."}})
		Expect(names(rows, "name")).To(Equal([]any{"cla"}), "a folder without a branch can be opened")
	})

	It("say how long a check took", func() {
		slow := check(9, "slow", "completed", "success")
		slow["check_run"].(object)["completed_at"] = at(14)
		p.send("check_run", slow)
		Eventually(func() []any {
			rows, _ := p.table("checks", url.Values{"name": {"eq.github-actions/slow"}})
			return names(rows, "durationMs")
		}).Should(Equal([]any{5000.0}))
	})

	It("say states as the live view does", func() {
		rows, _ := p.table("checks", url.Values{"tone": {"eq.bad"}})
		Expect(names(rows, "name")).To(Equal([]any{"github-actions/test"}))
		Expect(names(rows, "label")).To(Equal([]any{"Failed"}))
	})

	It("have metrics, and say where their changes start", func() {
		answer := p.get("/api/v1/devtools/cache", nil)
		Expect(answer.Code).To(Equal(http.StatusOK))
		var resources []struct {
			Resource string
			Scopes   []struct {
				Tiers []struct{ Entries int }
			}
		}
		Expect(json.Unmarshal(answer.Body.Bytes(), &resources)).To(Succeed())
		entries := map[string]int{}
		for _, resource := range resources {
			for _, scope := range resource.Scopes {
				entries[resource.Resource] += scope.Tiers[0].Entries
			}
		}
		Expect(entries).To(Equal(map[string]int{"accounts": 1, "repositories": 1, "branches": 1, "pull-requests": 1, "checks": 2}))
		_, table := p.table("checks", nil)
		Expect(table.Header().Get("X-Change-Cursor")).NotTo(BeEmpty())
	})

	It("are only read, by this computer", func() {
		request := httptest.NewRequest(http.MethodDelete, "/api/v1/devtools/records", nil)
		request.Host = "localhost:8080"
		recorder := httptest.NewRecorder()
		p.handler.ServeHTTP(recorder, request)
		Expect(recorder.Code).To(BeNumerically(">=", 400))
		for _, path := range []string{"/api/caches/checks", "/api/v1/devtools/cache"} {
			Expect(p.get(path, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }).Code).To(Equal(http.StatusForbidden))
		}
	})
})
