package searchactivity

import (
	"context"
	"errors"
	"fmt"
	"time"

	opensearch "github.com/opensearch-project/opensearch-go/v2"
)

type ClusterSnapshot struct {
	Summary  Sample
	Searches []Sample
}

// ReadCluster samples active searches and the pressure across the whole cluster.
func ReadCluster(ctx context.Context, client *opensearch.Client) (ClusterSnapshot, error) {
	if client == nil {
		return ClusterSnapshot{}, errors.New("search activity needs an opensearch client")
	}
	tasks, err := readTasks(ctx, client)
	if err != nil {
		return ClusterSnapshot{}, err
	}
	groups, err := groupTasks(tasks)
	if err != nil {
		return ClusterSnapshot{}, err
	}
	health, err := readHealth(ctx, client)
	if err != nil {
		return ClusterSnapshot{}, err
	}
	nodes, err := readNodes(ctx, client, nil)
	if err != nil {
		return ClusterSnapshot{}, err
	}
	summary := Sample{SampledAt: time.Now().UTC(), Engine: EngineOpenSearch}
	summary.applyHealth(health)
	summary.applyNodes(nodes)
	result := ClusterSnapshot{Summary: summary, Searches: make([]Sample, 0, len(groups))}
	for key, group := range groups {
		lead := groupLeader(key, group)
		sample := Sample{SampledAt: summary.SampledAt, Engine: EngineOpenSearch, QueryID: lead.opaqueID()}
		sample.applyTaskGroup(lead, group)
		sample.applyHealth(health)
		for _, node := range taskNodes(group) {
			if stats, ok := nodes[node]; ok {
				sample.applyNode(stats)
			}
		}
		result.Searches = append(result.Searches, sample)
	}
	return result, nil
}

func groupLeader(root string, group []taskInfo) taskInfo {
	lead := group[0]
	for _, task := range group {
		if task.key() == root {
			return task
		}
		if task.RunningNanos > lead.RunningNanos || task.RunningNanos == lead.RunningNanos && task.key() < lead.key() {
			lead = task
		}
	}
	return lead
}

func groupTasks(tasks []taskInfo) (map[string][]taskInfo, error) {
	parents := make(map[string]string, len(tasks))
	for _, task := range tasks {
		parents[task.key()] = task.ParentTaskID
	}
	groups := make(map[string][]taskInfo)
	for _, task := range tasks {
		root := task.key()
		for steps := 0; parents[root] != ""; steps++ {
			if steps >= len(tasks) {
				return nil, fmt.Errorf("read opensearch tasks: cyclic ancestry for task %s", task.key())
			}
			root = parents[root]
		}
		groups[root] = append(groups[root], task)
	}
	return groups, nil
}
