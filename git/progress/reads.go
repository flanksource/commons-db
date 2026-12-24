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

// Reads shows the object reads that take longer than quietRead, or fail.
func Reads(options TaskOptions) git.ReadObserver { return reads(options, time.Now) }

func reads(options TaskOptions, now func() time.Time) git.ReadObserver {
	var mu sync.Mutex
	steps := map[string]*task.Step{}
	started := map[string]time.Time{}
	return func(ctx context.Context, event git.ReadProgress) {
		mu.Lock()
		defer mu.Unlock()
		step := steps[event.ID]
		if step == nil {
			if _, ok := started[event.ID]; !ok {
				started[event.ID] = now()
			}
			if event.Err == nil && now().Sub(started[event.ID]) < quietRead {
				if event.Done {
					delete(started, event.ID)
				}
				return
			}
			delete(started, event.ID)
			group := task.GroupFromContext(ctx)
			if group == nil && options.Group != nil {
				group = options.Group(ctx)
			}
			if group == nil {
				group = task.StartGroup[any]("["+repositoryName(event.Repository)+"] Read objects", task.WithGroupContext(ctx)).Group
			}
			step = group.StartStep(taskName(event.Repository, "Read objects", event.Ref), task.WithContext(ctx))
			step.Task().SetLabels(map[string]string{"repository": repositoryName(event.Repository), "ref": event.Ref, "operation": "cat-file"})
			steps[event.ID] = step
		}
		step.Task().SetProgress(int(event.Current), int(event.Total))
		step.Task().SetProgressMetrics(task.ProgressMetrics{Unit: "objects", Bytes: event.Bytes, BytesPerSecond: event.BytesPerSecond})
		if event.Done {
			step.Task().SetDescription("")
			step.Finish(event.Err)
			delete(steps, event.ID)
			return
		}
		step.Task().SetDescription("Reading objects")
	}
}
