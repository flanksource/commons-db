package searchactivity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	opensearch "github.com/opensearch-project/opensearch-go/v2"
	"github.com/opensearch-project/opensearch-go/v2/opensearchapi"
)

// Filter names the walk to sample, by the X-Opaque-Id every one of its
// requests carries, and how far it has read so far.
type Filter struct {
	OpaqueID string
	Progress SearchProgress
}

// searchActions are the task actions a search walk runs under: the search
// itself, its shard-level phases and its scroll pages.
var searchActions = []string{"indices:data/read/search*", "indices:data/read/scroll*"}

// Read takes one sample of the walk filter names with three reads: its tasks,
// the cluster's health and the stats of the nodes running them. A failed read
// fails the sample; a walk with no running task is between pages, not an
// error.
func Read(ctx context.Context, client *opensearch.Client, filter Filter) (Sample, error) {
	if client == nil {
		return Sample{}, errors.New("search activity needs an opensearch client")
	}
	if filter.OpaqueID == "" {
		return Sample{}, errors.New("search activity needs the X-Opaque-Id of the walk to sample")
	}
	tasks, err := readTasks(ctx, client)
	if err != nil {
		return Sample{}, err
	}
	tasks = slices.DeleteFunc(tasks, func(task taskInfo) bool { return task.opaqueID() != filter.OpaqueID })
	health, err := readHealth(ctx, client)
	if err != nil {
		return Sample{}, err
	}
	nodes, err := readNodes(ctx, client, taskNodes(tasks))
	if err != nil {
		return Sample{}, err
	}
	sample := Sample{
		SampledAt: time.Now().UTC(), Engine: EngineOpenSearch, State: StateBetweenPages,
		QueryID: filter.OpaqueID, SearchProgress: filter.Progress.Derive(),
	}
	sample.applyTasks(tasks)
	sample.applyHealth(health)
	sample.applyNodes(nodes)
	return sample, nil
}

type taskInfo struct {
	Node          string            `json:"node"`
	ID            int64             `json:"id"`
	Action        string            `json:"action"`
	Description   string            `json:"description"`
	StartMillis   int64             `json:"start_time_in_millis"`
	RunningNanos  int64             `json:"running_time_in_nanos"`
	Cancellable   bool              `json:"cancellable"`
	Cancelled     bool              `json:"cancelled"`
	ParentTaskID  string            `json:"parent_task_id"`
	Headers       map[string]string `json:"headers"`
	ResourceStats *struct {
		Total *struct {
			CPUNanos    *int64 `json:"cpu_time_in_nanos"`
			MemoryBytes *int64 `json:"memory_in_bytes"`
		} `json:"total"`
	} `json:"resource_stats"`
}

func (t taskInfo) key() string { return fmt.Sprintf("%s:%d", t.Node, t.ID) }

func (t taskInfo) opaqueID() string { return t.Headers["X-Opaque-Id"] }

func readTasks(ctx context.Context, client *opensearch.Client) ([]taskInfo, error) {
	list := client.Tasks.List
	res, err := list(list.WithContext(ctx), list.WithActions(searchActions...), list.WithDetailed(true), list.WithGroupBy("none"))
	var body struct {
		Tasks        []taskInfo        `json:"tasks"`
		NodeFailures []json.RawMessage `json:"node_failures"`
		TaskFailures []json.RawMessage `json:"task_failures"`
	}
	if err := decode("tasks", res, err, &body); err != nil {
		return nil, err
	}
	if len(body.NodeFailures)+len(body.TaskFailures) > 0 {
		return nil, fmt.Errorf("read opensearch tasks: partial response (%d node failures, %d task failures)", len(body.NodeFailures), len(body.TaskFailures))
	}
	return body.Tasks, nil
}

type clusterHealth struct {
	TimedOut            bool    `json:"timed_out"`
	Cluster             string  `json:"cluster_name"`
	Status              string  `json:"status"`
	ActiveShardsPercent float64 `json:"active_shards_percent_as_number"`
	UnassignedShards    int64   `json:"unassigned_shards"`
	RelocatingShards    int64   `json:"relocating_shards"`
	PendingTasks        int64   `json:"number_of_pending_tasks"`
}

func readHealth(ctx context.Context, client *opensearch.Client) (clusterHealth, error) {
	health := client.Cluster.Health
	res, err := health(health.WithContext(ctx), health.WithFilterPath("cluster_name", "status", "timed_out",
		"active_shards_percent_as_number", "unassigned_shards", "relocating_shards", "number_of_pending_tasks"))
	var body clusterHealth
	if err := decode("cluster health", res, err, &body); err != nil {
		return body, err
	}
	if body.TimedOut || body.Cluster == "" || body.Status == "" {
		return body, errors.New("read opensearch cluster health: incomplete response")
	}
	return body, nil
}

type nodeStats struct {
	JVM struct {
		Mem struct {
			HeapUsedPercent *float64 `json:"heap_used_percent"`
		} `json:"mem"`
	} `json:"jvm"`
	OS struct {
		CPU struct {
			Percent *float64 `json:"percent"`
		} `json:"cpu"`
	} `json:"os"`
	ThreadPool struct {
		Search struct {
			Active   *int64 `json:"active"`
			Queue    *int64 `json:"queue"`
			Rejected *int64 `json:"rejected"`
		} `json:"search"`
	} `json:"thread_pool"`
}

func readNodes(ctx context.Context, client *opensearch.Client, nodeIDs []string) (map[string]nodeStats, error) {
	stats := client.Nodes.Stats
	res, err := stats(stats.WithContext(ctx), stats.WithNodeID(nodeIDs...), stats.WithMetric("jvm", "os", "thread_pool"),
		stats.WithFilterPath("_nodes.failed", "nodes.*.jvm.mem.heap_used_percent", "nodes.*.os.cpu.percent", "nodes.*.thread_pool.search"))
	var body struct {
		Nodes  map[string]nodeStats `json:"nodes"`
		Counts struct {
			Failed int `json:"failed"`
		} `json:"_nodes"`
	}
	if err := decode("node stats", res, err, &body); err != nil {
		return nil, err
	}
	if body.Counts.Failed > 0 {
		return nil, fmt.Errorf("read opensearch node stats: partial response (%d failed nodes)", body.Counts.Failed)
	}
	return body.Nodes, nil
}

// taskNodes are the nodes running the walk's tasks, or every data node when
// none is running.
func taskNodes(tasks []taskInfo) []string {
	var nodes []string
	for _, task := range tasks {
		if !slices.Contains(nodes, task.Node) {
			nodes = append(nodes, task.Node)
		}
	}
	if len(nodes) == 0 {
		return []string{"data:true"}
	}
	slices.Sort(nodes)
	return nodes
}

func decode(operation string, res *opensearchapi.Response, err error, into any) error {
	if err != nil {
		return fmt.Errorf("read opensearch %s: %w", operation, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.IsError() {
		return fmt.Errorf("read opensearch %s: %s", operation, res.String())
	}
	if err := json.NewDecoder(res.Body).Decode(into); err != nil {
		return fmt.Errorf("decode opensearch %s: %w", operation, err)
	}
	return nil
}
