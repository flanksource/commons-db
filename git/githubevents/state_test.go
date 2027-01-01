package githubevents_test

import (
	"math/rand"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/githubevents"
)

var _ = Describe("the state of an account", func() {
	branch := func(state *githubevents.State) githubevents.Entity { return state.Entities["branch/1/feature"] }

	It("is the same in whatever order, and however often, events arrive", func() {
		check := object{"id": 9, "name": "build", "head_sha": sha("a"), "status": "in_progress", "started_at": at(1), "app": object{"slug": "ci"}}
		done := object{"id": 9, "name": "build", "head_sha": sha("a"), "status": "completed", "conclusion": "success", "started_at": at(1), "completed_at": at(4), "app": object{"slug": "ci"}}
		gone := object{"id": 2, "full_name": "acme/old", "updated_at": at(3), "owner": object{"id": 7, "login": "acme"}}
		installation := object{"id": 42, "account": object{"id": 7, "login": "acme"}, "updated_at": at(0)}
		events := []githubevents.Event{
			event("installation", 0, object{"action": "created", "installation": installation, "repositories": []object{{"id": 1, "full_name": "acme/rules"}, {"id": 2, "full_name": "acme/old"}}}),
			event("push", 1, push(1, zero, sha("a"))),
			event("push", 2, push(2, sha("a"), sha("b"))),
			event("push", 2, push(2, sha("b"), sha("c"))),
			event("push", 2, push(2, sha("c"), sha("d"))),
			event("pull_request", 2, object{"action": "opened", "pull_request": pull(2), "repository": repository(2)}),
			event("pull_request", 3, object{"action": "labeled", "pull_request": pull(3, object{"title": "one"}), "repository": repository(3)}),
			event("pull_request", 3, object{"action": "edited", "pull_request": pull(3, object{"title": "two"}), "repository": repository(3)}),
			event("pull_request", 3, object{"action": "edited", "pull_request": pull(3, object{"title": "three"}), "repository": repository(3)}),
			event("check_run", 2, object{"action": "created", "check_run": check, "repository": repository(2)}),
			event("check_run", 4, object{"action": "completed", "check_run": done, "repository": repository(2)}),
			event("status", 4, object{"id": 3, "sha": sha("a"), "context": "lint", "state": "pending", "updated_at": at(3), "repository": repository(2)}),
			event("status", 5, object{"id": 4, "sha": sha("a"), "context": "lint", "state": "failure", "updated_at": at(4), "repository": repository(2)}),
			event("push", 2, object{"ref": "refs/heads/main", "before": zero, "after": sha("e"), "repository": mergeObjects(gone, object{"pushed_at": start.Unix()})}),
			event("repository", 5, object{"action": "deleted", "repository": gone}),
			event("repository", 6, object{"action": "renamed", "repository": repository(6, object{"full_name": "acme/policies"})}),
			event("star", 6, object{"action": "created", "repository": repository(6, object{"full_name": "acme/policies"})}),
		}
		expected := fold(events...)
		Expect(branch(expected).Branch.SHA).To(Equal(sha("d")))
		Expect(expected.Entities["check/1/"+sha("a")+"/check_run/ci/build"].Check.Conclusion).To(Equal("success"))
		Expect(expected.Entities["check/1/"+sha("a")+"/status/lint"].Check.Conclusion).To(Equal("failure"))
		Expect(expected.Entities).NotTo(HaveKey("branch/2/main"))
		Expect(expected.Entities["repository/1"].Repository.FullName).To(Equal("acme/policies"))
		Expect(expected.Entities["pull_request/1/5"].Unsure).To(BeTrue())
		random := rand.New(rand.NewSource(GinkgoRandomSeed()))
		for range 300 {
			shuffled := append(slices.Clone(events), events[random.Intn(len(events))], events[random.Intn(len(events))])
			random.Shuffle(len(shuffled), func(a, b int) { shuffled[a], shuffled[b] = shuffled[b], shuffled[a] })
			Expect(encoded(fold(shuffled...))).To(Equal(encoded(expected)))
		}
	})

	It("knows the branch of a check, and how long it took", func() {
		suite := object{"head_branch": "feature"}
		app := object{"slug": "ci"}
		state := fold(
			event("check_run", 4, object{"check_run": object{"id": 9, "name": "build", "head_sha": sha("a"), "status": "completed", "conclusion": "success", "started_at": at(1), "completed_at": at(4), "app": app, "check_suite": suite}, "repository": repository(2)}),
			event("check_run", 4, object{"check_run": object{"id": 10, "name": "test", "head_sha": sha("a"), "status": "in_progress", "started_at": at(2), "app": app, "check_suite": suite}, "repository": repository(2)}),
			event("check_run", 4, object{"check_run": object{"id": 11, "name": "lint", "head_sha": sha("a"), "status": "queued", "started_at": at(2), "app": app, "check_suite": suite}, "repository": repository(2)}),
			event("workflow_run", 5, object{"workflow_run": object{"id": 12, "name": "CI", "head_sha": sha("a"), "head_branch": "feature", "status": "completed", "conclusion": "success", "created_at": at(0), "run_started_at": at(1), "updated_at": at(5)}, "repository": repository(2)}),
			event("status", 4, object{"id": 3, "sha": sha("a"), "context": "cla", "state": "success", "updated_at": at(3), "branches": []object{{"name": "feature"}}, "repository": repository(2)}))
		check := func(name string) githubevents.Check { return *state.Entities["check/1/"+sha("a")+"/"+name].Check }
		for _, name := range []string{"check_run/ci/build", "check_run/ci/test", "check_run/ci/lint", "workflow_run/CI", "status/cla"} {
			Expect(check(name).Branch).To(Equal("feature"), name)
		}
		moment := func(second int) time.Time { return start.Add(time.Duration(second) * time.Second).UTC() }
		Expect([]time.Time{check("check_run/ci/build").StartedAt, check("check_run/ci/build").CompletedAt}).To(Equal([]time.Time{moment(1), moment(4)}))
		Expect([]time.Time{check("check_run/ci/test").StartedAt, check("check_run/ci/test").CompletedAt}).To(Equal([]time.Time{moment(2), {}}))
		Expect(check("check_run/ci/lint").StartedAt).To(BeZero(), "a check in the queue has not started")
		Expect([]time.Time{check("workflow_run/CI").StartedAt, check("workflow_run/CI").CompletedAt}).To(Equal([]time.Time{moment(1), moment(5)}))
		Expect(check("status/cla").StartedAt).To(BeZero(), "a status does not say when it started")
	})

	It("keeps a deleted branch deleted when its last push arrives late", func() {
		state := fold(event("push", 2, push(2, sha("a"), zero)), event("push", 3, push(1, zero, sha("a"))))
		Expect(branch(state).Deleted).To(BeTrue())
		Expect(state.Visible(branch(state))).To(BeFalse())
	})

	It("is unsure of a branch that came back to a commit within a second", func() {
		state := fold(event("push", 1, push(1, sha("a"), sha("b"))), event("push", 1, push(1, sha("b"), sha("a"))))
		Expect(branch(state).Unsure).To(BeTrue())
	})

	It("takes a merged pull request over an open one of the same second", func() {
		merged := event("pull_request", 2, object{"pull_request": pull(2, object{"state": "closed", "merged_at": at(2), "closed_at": at(2)}), "repository": repository(2)})
		open := event("pull_request", 2, object{"pull_request": pull(2), "repository": repository(2)})
		Expect(fold(merged, open).Entities["pull_request/1/5"].PullRequest.State).To(Equal(git.PullRequestMerged))
		Expect(fold(open, merged).Entities["pull_request/1/5"].PullRequest.State).To(Equal(git.PullRequestMerged))
	})

	It("keeps an installation suspended when the account is renamed", func() {
		installation := object{"id": 42, "account": object{"id": 7, "login": "acme"}, "updated_at": at(1), "suspended_at": at(1)}
		state := fold(event("installation", 1, object{"action": "suspend", "installation": installation}),
			event("organization", 2, object{"action": "renamed", "organization": object{"id": 7, "login": "acme-corp"}}))
		Expect(state.Entities["installation/7"].Installation.Suspended).To(BeTrue())
		Expect(state.Entities["organization/7"].Organization.Login).To(Equal("acme-corp"))
	})

	It("ignores events it does not know and payloads that were dropped", func() {
		dropped := event("push", 1, push(1, zero, sha("a")))
		dropped.Payload = nil
		Expect(fold(dropped).Entities).To(BeEmpty())
		Expect(fold(event("sponsorship", 1, object{"organization": object{"id": 7, "login": "acme"}})).Entities).To(HaveLen(1))
	})

	It("forgets what ended, but not a deleted repository", func() {
		state := fold(event("push", 1, push(1, sha("a"), zero)), event("push", 1, object{"ref": "refs/heads/main", "before": zero, "after": sha("b"), "repository": repository(1)}),
			event("repository", 2, object{"action": "deleted", "repository": object{"id": 2, "full_name": "acme/old", "owner": object{"id": 7, "login": "acme"}}}))
		state.Prune(start.Add(time.Hour))
		Expect(state.Entities).To(HaveKey("branch/1/main"))
		Expect(state.Entities).To(HaveKey("repository/2"))
		Expect(state.Entities).NotTo(HaveKey("branch/1/feature"))
	})
})

func mergeObjects(objects ...object) object {
	out := object{}
	for _, fields := range objects {
		for name, value := range fields {
			out[name] = value
		}
	}
	return out
}
