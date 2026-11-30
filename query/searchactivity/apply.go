package searchactivity

import "time"

// applyTasks reports the coordinating task of the walk and the cost of every
// task it fanned out to. With no task the sample stays between pages.
func (s *Sample) applyTasks(tasks []taskInfo) {
	if len(tasks) == 0 {
		return
	}
	s.applyTaskGroup(coordinatingTask(tasks), tasks)
}

func (s *Sample) applyTaskGroup(lead taskInfo, tasks []taskInfo) {
	s.State = StateRunning
	s.TaskID = lead.key()
	s.Node, s.Action, s.Description = lead.Node, lead.Action, lead.Description
	if lead.StartMillis > 0 {
		s.StartedAt = time.UnixMilli(lead.StartMillis).UTC()
	}
	s.ElapsedMs = float64(lead.RunningNanos) / float64(time.Millisecond)
	s.Cancellable, s.Cancelled = lead.Cancellable, lead.Cancelled
	for _, task := range tasks {
		if task.ResourceStats == nil || task.ResourceStats.Total == nil {
			continue
		}
		if cpu := task.ResourceStats.Total.CPUNanos; cpu != nil {
			s.CPUMs = ptr(deref(s.CPUMs) + float64(*cpu)/float64(time.Millisecond))
		}
		if memory := task.ResourceStats.Total.MemoryBytes; memory != nil {
			s.MemoryBytes = ptr(deref(s.MemoryBytes) + *memory)
		}
	}
}

// coordinatingTask is the task the walk's request started: the one with no
// parent, else a top-level search or scroll, else the first.
func coordinatingTask(tasks []taskInfo) taskInfo {
	for _, task := range tasks {
		if task.ParentTaskID == "" {
			return task
		}
	}
	for _, task := range tasks {
		if task.Action == "indices:data/read/search" || task.Action == "indices:data/read/scroll" {
			return task
		}
	}
	return tasks[0]
}

func (s *Sample) applyHealth(health clusterHealth) {
	s.Cluster, s.Status = health.Cluster, health.Status
	s.ActiveShardsPercent = health.ActiveShardsPercent
	s.UnassignedShards, s.RelocatingShards, s.PendingTasks = health.UnassignedShards, health.RelocatingShards, health.PendingTasks
}

// applyNodes reports the worst of the nodes read: the highest heap, CPU and
// search thread pool reading any of them has.
func (s *Sample) applyNodes(nodes map[string]nodeStats) {
	for _, node := range nodes {
		s.applyNode(node)
	}
}

func (s *Sample) applyNode(node nodeStats) {
	s.HeapPercent = worst(s.HeapPercent, node.JVM.Mem.HeapUsedPercent)
	s.CPUPercent = worst(s.CPUPercent, node.OS.CPU.Percent)
	s.SearchActive = worst(s.SearchActive, node.ThreadPool.Search.Active)
	s.SearchQueue = worst(s.SearchQueue, node.ThreadPool.Search.Queue)
	s.SearchRejected = worst(s.SearchRejected, node.ThreadPool.Search.Rejected)
}

func worst[T int64 | float64](current, reading *T) *T {
	if reading == nil || current != nil && *current >= *reading {
		return current
	}
	return ptr(*reading)
}

func ptr[T any](value T) *T { return &value }

func deref[T int64 | float64](value *T) T {
	if value == nil {
		return 0
	}
	return *value
}
