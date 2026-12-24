package progress

import (
	"context"
	"sync"
	"time"

	"github.com/flanksource/clicky/task"
	"github.com/flanksource/commons-db/git"
)

// quietRead is how long a read runs before it is worth a task. Opening a commit
// for a few files takes milliseconds, and an operation does it many times.
const quietRead = time.Second

// objectRead is an unfinished read: its latest event, and its step once shown.
type objectRead struct {
	event git.ReadProgress
	step  *task.Step
	// show shows the read when its quiet period ends, as a blocked read reports nothing.
	show *time.Timer
}

// Reads shows the object reads that take longer than quietRead, or fail.
func Reads(options TaskOptions) git.ReadObserver { return reads(options, quietRead) }

func reads(options TaskOptions, quiet time.Duration) git.ReadObserver {
	var mu sync.Mutex
	open := map[string]*objectRead{}
	return func(ctx context.Context, event git.ReadProgress) {
		mu.Lock()
		defer mu.Unlock()
		read := open[event.ID]
		if read == nil {
			read = &objectRead{}
			open[event.ID] = read
			read.show = time.AfterFunc(quiet, func() {
				mu.Lock()
				defer mu.Unlock()
				if open[event.ID] == read && read.step == nil {
					read.report(ctx, options)
				}
			})
		}
		read.event = event
		if event.Done {
			read.show.Stop()
			delete(open, event.ID)
		}
		if read.step != nil || event.Err != nil {
			read.report(ctx, options)
		}
	}
}

// report brings the read's step up to its latest event, starting it if needed.
func (r *objectRead) report(ctx context.Context, options TaskOptions) {
	event := r.event
	if r.step == nil {
		group := task.GroupFromContext(ctx)
		if group == nil && options.Group != nil {
			group = options.Group(ctx)
		}
		if group == nil {
			group = task.StartGroup[any]("["+repositoryName(event.Repository)+"] Read objects", task.WithGroupContext(ctx)).Group
		}
		r.step = group.StartStep(taskName(event.Repository, "Read objects", event.Ref), task.WithContext(ctx))
		r.step.Task().SetLabels(map[string]string{"repository": repositoryName(event.Repository), "ref": event.Ref, "operation": "cat-file"})
	}
	r.step.Task().SetProgress(int(event.Current), int(event.Total))
	r.step.Task().SetProgressMetrics(task.ProgressMetrics{Unit: "objects", Bytes: event.Bytes, BytesPerSecond: event.BytesPerSecond})
	if event.Done {
		r.step.Task().SetDescription("")
		r.step.Finish(event.Err)
		return
	}
	r.step.Task().SetDescription("Reading objects")
}
