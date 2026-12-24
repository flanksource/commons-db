package progress

import (
	"context"

	"github.com/flanksource/clicky/task"
	"github.com/flanksource/commons-db/git/readcache"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("nested cache progress", func() {
	It("keeps internal executable checks out of user task counts", func() {
		group := task.StartGroup[bool]("comparison")
		observer := CacheTasks(TaskOptions{})
		event := readcache.Event{ID: "version", Metadata: readcache.Metadata{Operation: "version", Internal: true}, Disposition: "lookup"}
		observer(group.Context(), event)
		event.Done, event.Disposition = true, "hit"
		observer(group.Context(), event)
		Expect(group.GetTasks()).To(BeEmpty())
	})
	It("names the read and attaches it to the active child rather than the supplied ancestor", func() {
		parent := task.StartGroup[bool]("PR")
		child := task.StartGroup[bool]("left side", task.WithParentGroup(parent.Group))
		observer := CacheTasks(TaskOptions{Group: func(context.Context) *task.Group { return parent.Group }})
		event := readcache.Event{ID: "read", Metadata: readcache.Metadata{Operation: "blame", Repository: "example/repo", Ref: "main"}, Disposition: "lookup"}
		observer(child.Context(), event)
		Expect(child.GetTasks()).To(BeEmpty(), "a lookup is not work yet")
		event.Disposition = "load"
		observer(child.Context(), event)
		Expect(parent.GetTasks()).To(BeEmpty())
		Expect(child.GetTasks()).To(HaveLen(1))
		Expect(child.GetTasks()[0].GetTask().Name()).To(Equal("[example/repo] Blame main"))
		event.Done = true
		observer(child.Context(), event)
		Expect(parent.WaitFor().Status).To(Equal(task.StatusSuccess))
	})
	It("shows no task for a read the cache answers", func() {
		group := task.StartGroup[bool]("comparison")
		observer := CacheTasks(TaskOptions{})
		event := readcache.Event{ID: "blobs", Metadata: readcache.Metadata{Operation: "blobs", Repository: "example/repo", Ref: "main"}, Disposition: "lookup"}
		observer(group.Context(), event)
		event.Done, event.Disposition = true, "hit"
		observer(group.Context(), event)
		Expect(group.GetTasks()).To(BeEmpty())
	})
})
