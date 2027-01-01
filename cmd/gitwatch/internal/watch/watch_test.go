package watch_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/cmd/gitwatch/internal/watch"
)

func TestWatch(t *testing.T) {
	RegisterFailHandler(Fail)
	// The first event of an account is noticed within a second.
	SetDefaultEventuallyTimeout(10 * time.Second)
	RunSpecs(t, "Gitwatch Suite")
}

const port = 8080

type object = map[string]any

var start = time.Now().Add(-time.Minute).Truncate(time.Second)

func sha(letter string) string { return strings.Repeat(letter, 40) }

func at(second int) string {
	return start.Add(time.Duration(second) * time.Second).UTC().Format(time.RFC3339)
}

func with(base object, edits ...object) object {
	out := object{}
	for _, fields := range append([]object{base}, edits...) {
		for name, value := range fields {
			out[name] = value
		}
	}
	return out
}

func payload(second int, fields object) object {
	return with(object{"sender": object{"login": "sam"}, "organization": object{"id": 7, "login": "acme"},
		"repository": object{"id": 1, "full_name": "acme/rules", "html_url": "https://github.com/acme/rules", "owner": object{"id": 7, "login": "acme"},
			"updated_at": at(second), "pushed_at": start.Unix() + int64(second)}}, fields)
}

func push(second int, commits int, edits ...object) object {
	return payload(second, with(object{"ref": "refs/heads/feature", "before": sha("0"), "after": sha("a"), "commits": make([]object, commits)}, edits[0:]...))
}

func pull(second int, action string, edits ...object) object {
	return payload(second, object{"action": action, "pull_request": with(object{"number": 5, "state": "open", "title": "Check owners", "updated_at": at(second),
		"html_url": "https://github.com/acme/rules/pull/5", "user": object{"login": "sam"}, "base": object{"ref": "main", "sha": sha("b")},
		"head": object{"ref": "feature", "sha": sha("a"), "repo": object{"full_name": "acme/rules"}}}, edits...)})
}

func check(second int, name, status, conclusion string) object {
	return payload(second, object{"action": status, "check_run": object{"id": 100 + len(name), "name": name, "head_sha": sha("a"), "status": status, "conclusion": conclusion,
		"started_at": at(second), "app": object{"slug": "github-actions"}, "check_suite": object{"head_branch": "feature"}}})
}

// process is gitwatch running over a directory.
type process struct {
	handler http.Handler
	stop    func()
	sent    int
}

func run(dir string) *process {
	GinkgoHelper()
	w, err := watch.Open(context.Background(), watch.Options{Dir: dir})
	Expect(err).NotTo(HaveOccurred())
	handler, err := w.Handler(port, http.NotFoundHandler())
	Expect(err).NotTo(HaveOccurred())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	stopped := false
	p := &process{handler: handler}
	p.stop = func() {
		GinkgoHelper()
		if !stopped {
			stopped = true
			cancel()
			<-done
			Expect(w.Close()).To(Succeed())
		}
	}
	DeferCleanup(p.stop)
	return p
}

func (p *process) get(path string, edit func(*http.Request)) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Host = fmt.Sprintf("localhost:%d", port)
	if edit != nil {
		edit(request)
	}
	recorder := httptest.NewRecorder()
	p.handler.ServeHTTP(recorder, request)
	return recorder
}

func (p *process) setup() watch.Setup {
	GinkgoHelper()
	var setup watch.Setup
	Expect(json.Unmarshal(p.get("/api/setup", nil).Body.Bytes(), &setup)).To(Succeed())
	return setup
}

func (p *process) deliver(secret, id, event string, body object) int {
	GinkgoHelper()
	data, err := json.Marshal(body)
	Expect(err).NotTo(HaveOccurred())
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(data)
	request := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(data))
	request.Host = fmt.Sprintf("localhost:%d", port)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-GitHub-Delivery", id)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	recorder := httptest.NewRecorder()
	p.handler.ServeHTTP(recorder, request)
	return recorder.Code
}

func (p *process) send(event string, body object) {
	GinkgoHelper()
	p.sent++
	Expect(p.deliver(p.setup().Secret, fmt.Sprintf("%p-%d", p, p.sent), event, body)).To(Equal(http.StatusAccepted))
}

// page is a browser with the view open.
type page struct {
	rows     map[string]watch.Row
	order    []string
	overview watch.Overview
	messages chan func(*page)
}

func (p *process) open() *page {
	GinkgoHelper()
	server := httptest.NewServer(p.handler)
	ctx, cancel := context.WithCancel(context.Background())
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/stream", nil)
	Expect(err).NotTo(HaveOccurred())
	request.Host = fmt.Sprintf("localhost:%d", port)
	response, err := server.Client().Do(request)
	Expect(err).NotTo(HaveOccurred())
	Expect(response.StatusCode).To(Equal(http.StatusOK))
	out := &page{rows: map[string]watch.Row{}, messages: make(chan func(*page), 1000)}
	done := make(chan struct{})
	go func() { defer close(done); out.read(bufio.NewScanner(response.Body)) }()
	DeferCleanup(func() { cancel(); <-done; _ = response.Body.Close(); server.Close() })
	return out
}

func (p *page) read(lines *bufio.Scanner) {
	defer GinkgoRecover()
	lines.Buffer(nil, 10<<20)
	name := ""
	for lines.Scan() {
		if event, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
			name = event
		}
		data, ok := strings.CutPrefix(lines.Text(), "data: ")
		if !ok {
			continue
		}
		var rows []watch.Row
		var whole struct {
			Rows     []watch.Row
			Overview watch.Overview
		}
		switch name {
		case "snapshot":
			Expect(json.Unmarshal([]byte(data), &whole)).To(Succeed())
			rows = whole.Rows
		case "rows":
			Expect(json.Unmarshal([]byte(data), &rows)).To(Succeed())
		case "overview":
			Expect(json.Unmarshal([]byte(data), &whole.Overview)).To(Succeed())
		}
		kind := name
		p.messages <- func(p *page) {
			if kind == "snapshot" {
				p.rows, p.order = map[string]watch.Row{}, nil
			}
			for _, row := range rows {
				if _, known := p.rows[row.Key]; !known {
					p.order = append(p.order, row.Key)
				}
				p.rows[row.Key] = row
			}
			if kind != "rows" {
				p.overview = whole.Overview
			}
		}
	}
}

func (p *page) settle() *page {
	for {
		select {
		case apply := <-p.messages:
			apply(p)
		default:
			return p
		}
	}
}

// lines is the view, oldest first.
func (p *page) lines() []string {
	p.settle()
	out := make([]string, len(p.order))
	for i, key := range p.order {
		row := p.rows[key]
		out[i] = strings.Join([]string{row.Title, row.Verb, row.State}, " | ")
	}
	return out
}

func (p *page) list(pick func(watch.Overview) watch.List) func() []string {
	return func() []string {
		out := []string{}
		for _, row := range pick(p.settle().overview).Rows {
			out = append(out, row.Title+" | "+row.State)
		}
		return out
	}
}

func failing(o watch.Overview) watch.List { return o.Failing }
func running(o watch.Overview) watch.List { return o.Running }
func ready(o watch.Overview) watch.List   { return o.Ready }

var _ = Describe("gitwatch", func() {
	It("shows events as they come, and one row for the checks of a commit", func() {
		p := run(GinkgoT().TempDir())
		view := p.open()
		p.send("push", push(1, 2))
		p.send("check_run", check(2, "build", "in_progress", ""))
		p.send("pull_request", pull(3, "opened"))
		p.send("check_run", check(4, "test", "completed", "failure"))
		p.send("check_suite", payload(4, object{"action": "completed", "check_suite": object{"id": 1, "head_sha": sha("a"), "status": "completed"}}))
		p.send("check_run", check(5, "build", "completed", "success"))
		p.send("issues", payload(6, object{"action": "opened", "issue": object{"number": 9, "title": "Slow start", "state": "open"}}))
		Eventually(view.lines).Should(Equal([]string{"2 commits pushed to feature | pushed | ", "Checks on feature | commit aaaaaaa | 1 failed",
			"#5 Check owners | opened | Open", "#9 Slow start | opened | Open"}))
		checks := view.rows[view.order[1]]
		Expect(checks.Checks).To(Equal([]watch.Check{{Name: "build", State: "Passed", Tone: watch.ToneOK, StartedAt: start.Add(5 * time.Second).UTC()},
			{Name: "test", State: "Failed", Tone: watch.ToneBad, StartedAt: start.Add(4 * time.Second).UTC()}}))
		Expect(checks.Thread).To(Equal(view.rows[view.order[2]].Thread), "the pull request and its checks belong together")
		Expect(checks.Thread).To(Equal(view.rows[view.order[0]].Thread))
	})

	It("sums up what is going on", func() {
		p := run(GinkgoT().TempDir())
		view := p.open()
		p.send("pull_request", pull(1, "opened"))
		Eventually(view.list(ready)).Should(Equal([]string{"#5 Check owners | Open"}))
		p.send("check_run", check(2, "build", "in_progress", ""))
		Eventually(view.list(running)).Should(Equal([]string{"#5 Check owners | 0 of 1 done"}))
		Expect(view.list(ready)()).To(BeEmpty())
		p.send("check_run", check(3, "build", "completed", "failure"))
		Eventually(view.list(failing)).Should(Equal([]string{"#5 Check owners | 1 failed"}))
		Expect(view.overview.Accounts).To(Equal([]string{"acme"}))
		Expect(view.overview.Repositories).To(HaveExactElements(And(HaveField("Name", "acme/rules"), HaveField("Events", 3))))
		p.send("pull_request", pull(4, "closed", object{"state": "closed", "merged": true, "merged_at": at(4), "closed_at": at(4)}))
		Eventually(view.list(failing)).Should(BeEmpty())
		Expect(view.lines()).To(ContainElement("#5 Check owners | merged | Merged"))
	})

	It("says what happened in the words of each event", func() {
		p := run(GinkgoT().TempDir())
		view := p.open()
		p.send("push", push(1, 1))
		p.send("push", push(2, 0, object{"created": true}))
		p.send("push", push(3, 0, object{"before": sha("a"), "after": sha("0"), "deleted": true}))
		p.send("push", push(4, 3, object{"forced": true}))
		p.send("push", push(5, 0, object{"ref": "refs/tags/v1", "created": true}))
		p.send("pull_request", pull(6, "synchronize"))
		p.send("pull_request", pull(7, "synchronize", object{"head": object{"ref": "patch", "sha": sha("c"), "repo": object{"full_name": "kim/rules"}}}))
		p.send("pull_request_review", with(pull(8, "submitted"), object{"review": object{"state": "changes_requested"}}))
		p.send("release", payload(9, object{"action": "published", "release": object{"tag_name": "v1"}}))
		p.send("repository", payload(10, object{"action": "archived"}))
		p.send("deployment_status", payload(11, object{"action": "created"}))
		p.send("status", payload(12, object{"id": 3, "sha": sha("d"), "context": "ci/lint", "state": "pending", "updated_at": at(12), "branches": []object{{"name": "main"}}}))
		Eventually(view.lines).Should(Equal([]string{
			"1 commit pushed to feature | pushed | ",
			"Branch feature created | created | Created",
			"Branch feature deleted | deleted | Deleted",
			"feature rewritten | force-pushed | Force-pushed",
			"Tag v1 created | created | Created",
			"#5 Check owners | pushed to it | Open",
			"#5 Check owners | asked for changes | Changes asked",
			"Release v1 | published | ",
			"acme/rules | archived | Archived",
			"Deployment status | created | ",
			"Checks on main | commit ddddddd | 0 of 1 done",
		}))
		Expect(view.rows[view.order[6]].URL).To(Equal("https://github.com/acme/rules/pull/5"), "a review without an address of its own")
	})

	It("has everything again after a restart", func() {
		dir := GinkgoT().TempDir()
		p := run(dir)
		view := p.open()
		p.send("push", push(1, 2))
		p.send("pull_request", pull(2, "opened"))
		p.send("check_run", check(3, "build", "completed", "failure"))
		Eventually(view.list(failing)).Should(HaveLen(1))
		before, secret := view.lines(), p.setup().Secret
		p.stop()

		p = run(dir)
		view = p.open()
		Eventually(view.lines).Should(Equal(before))
		Eventually(view.list(failing)).Should(HaveLen(1))
		Eventually(func() bool { return view.settle().overview.CatchingUp }).Should(BeFalse())
		Expect(p.setup()).To(And(HaveField("Secret", secret), HaveField("ReceivedAt", BeNil())))
		p.send("push", push(4, 1))
		Eventually(view.lines).Should(HaveLen(4))
	})

	It("stores a delivery sent twice once", func() {
		p := run(GinkgoT().TempDir())
		view := p.open()
		secret := p.setup().Secret
		for range 2 {
			Expect(p.deliver(secret, "same", "push", push(1, 1))).To(Equal(http.StatusAccepted))
		}
		p.send("push", push(2, 2))
		Eventually(view.lines).Should(HaveLen(2))
		Consistently(view.lines, "200ms").Should(HaveLen(2))
	})

	It("gives the last event of a row as it was logged", func() {
		p := run(GinkgoT().TempDir())
		view := p.open()
		p.send("push", push(1, 2))
		Eventually(view.lines).Should(HaveLen(1))
		answer := p.get("/api/event?row="+view.order[0], nil)
		Expect(answer.Code).To(Equal(http.StatusOK))
		Expect(answer.Body.String()).To(And(ContainSubstring(`"event":"push"`), ContainSubstring(`"ref":"refs/heads/feature"`)))
		Expect(p.get("/api/event?row=none", nil).Code).To(Equal(http.StatusNotFound))
	})

	It("tells setup whether the secret matches", func() {
		p := run(GinkgoT().TempDir())
		Expect(p.setup()).To(And(HaveField("WebhookURL", "http://localhost:8080/webhook"), HaveField("Secret", Not(BeEmpty())), HaveField("ReceivedAt", BeNil()), HaveField("RejectedAt", BeNil())))
		Expect(p.deliver("wrong", "1", "push", push(1, 1))).To(Equal(http.StatusUnauthorized))
		Expect(p.setup().RejectedAt).NotTo(BeNil())
		p.send("push", push(1, 1))
		Expect(p.setup()).To(And(HaveField("ReceivedAt", Not(BeNil())), HaveField("RejectedAt", BeNil())))
	})

	It("answers this computer only", func() {
		p := run(GinkgoT().TempDir())
		Expect(p.get("/api/setup", func(r *http.Request) { r.Host = "evil.example:8080" }).Code).To(Equal(http.StatusForbidden))
		Expect(p.get("/api/setup", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }).Code).To(Equal(http.StatusForbidden))
		Expect(p.get("/api/setup", func(r *http.Request) { r.Host = "127.0.0.1:8080" }).Code).To(Equal(http.StatusOK))
	})

	It("refuses a directory another gitwatch uses", func() {
		dir := GinkgoT().TempDir()
		run(dir)
		_, err := watch.Open(context.Background(), watch.Options{Dir: dir})
		Expect(err).To(HaveOccurred())
	})
})
