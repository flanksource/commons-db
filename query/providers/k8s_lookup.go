package providers

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/kubernetes/workload"
	"github.com/flanksource/commons-db/logs/k8s"
	"github.com/flanksource/commons-db/query"
)

func (k8sLogsProvider) LookupFilterValues(
	ctx context.Context,
	req query.ProviderRequest,
	lookup query.FilterValueSearch,
) ([]query.FilterOption, *query.Total, error) {
	binding, search, limit := lookup.Binding, lookup.Search, lookup.Limit
	selector, err := kubernetesTargetSelector(req.Query, req.Filters)
	if err != nil {
		return nil, nil, err
	}
	scoped, err := connection.KubernetesNamespace(ctx, req.Connection)
	if err != nil {
		return nil, nil, err
	}
	// A connection scoped to one namespace offers only that namespace: every
	// other one is a choice its reads would refuse.
	if binding.Field == "namespace" && scoped != "" {
		if search != "" && !strings.Contains(strings.ToLower(scoped), strings.ToLower(search)) {
			return []query.FilterOption{}, &query.Total{Value: 0, Exact: true}, nil
		}
		return []query.FilterOption{{Value: scoped}}, &query.Total{Value: 1, Exact: true}, nil
	}
	if selector, err = scopeToConnectionNamespace(ctx, req.Connection, selector); err != nil {
		return nil, nil, err
	}
	client, _, err := (connection.KubeconfigConnection{ConnectionName: req.Connection}).Populate(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("populate Kubernetes connection: %w", err)
	}
	// Namespaces are listed from the cluster rather than read off the workloads:
	// those are capped, and a namespace whose workloads fall past the cap is
	// still one an author can narrow to.
	if binding.Field == "namespace" {
		options, err := kubernetesNamespaceOptions(ctx, client, search)
		if err != nil {
			return nil, nil, err
		}
		total := &query.Total{Value: int64(len(options)), Exact: true}
		if limit > 0 && len(options) > limit {
			options = options[:limit]
		}
		return options, total, nil
	}
	if binding.Kind == query.ColumnFilterKindWorkload {
		options, err := kubernetesWorkloadOptions(ctx, client, selector, search)
		if err != nil {
			return nil, nil, err
		}
		total := &query.Total{Value: int64(len(options)), Exact: true}
		if limit > 0 && len(options) > limit {
			options = options[:limit]
		}
		return options, total, nil
	}
	// The same cap an execution reads under, so what is offered is what it reads.
	max, err := connection.KubernetesMaxResources(ctx, req.Connection)
	if err != nil {
		return nil, nil, err
	}
	names := binding.Field == "pod" || binding.Field == "container"
	list := workload.ListOptions{Selector: selector, Limit: max}
	var selected workload.ListResult
	if names {
		selected, err = kubernetesReadResources(ctx, client, list, req.Filters)
	} else {
		selected, err = workload.List(ctx, client, list)
	}
	if err != nil {
		return nil, nil, err
	}
	var counts map[string]int64
	if names {
		counts, err = kubernetesNameCounts(ctx, client, selected.Resources, kubernetesNameLookup{field: binding.Field, filters: req.Filters})
	} else {
		counts, err = kubernetesFilterOptionCounts(binding, selected.Resources)
	}
	if err != nil {
		return nil, nil, err
	}
	options := make([]query.FilterOption, 0, len(counts))
	for value, count := range counts {
		if search == "" || strings.Contains(strings.ToLower(value), strings.ToLower(search)) {
			options = append(options, query.FilterOption{Value: value, Count: count})
		}
	}
	sort.Slice(options, func(left, right int) bool { return options[left].Value < options[right].Value })
	total := &query.Total{Value: int64(len(options)), Exact: true}
	if limit > 0 && len(options) > limit {
		options = options[:limit]
	}
	return options, total, nil
}

type kubernetesNameLookup struct {
	// field is pod or container.
	field   string
	filters []query.ColumnFilterValue
}

// kubernetesNameCounts counts the pods a pod or container name stands for,
// among those the request's other filters leave.
func kubernetesNameCounts(ctx context.Context, client kubernetes.Interface, resources []workload.Resource, lookup kubernetesNameLookup) (map[string]int64, error) {
	pods, err := workload.ResolvePods(ctx, client, resources)
	if err != nil {
		return nil, err
	}
	picked, err := kubernetesPodSelectors(lookup.filters)
	if err != nil {
		return nil, err
	}
	containers := nameFilter(lookup.filters, "container")
	counts := map[string]int64{}
	for _, pod := range podsNamed(k8s.SelectPods(pods, picked), nameFilter(lookup.filters, "pod")) {
		read := slices.DeleteFunc(slices.Clone(pod.Spec.Containers), func(container corev1.Container) bool {
			return len(containers) > 0 && !containers.Match(container.Name)
		})
		if lookup.field == "pod" && len(read) > 0 {
			counts[pod.Name]++
		}
		if lookup.field == "container" {
			for _, container := range read {
				counts[container.Name]++
			}
		}
	}
	return counts, nil
}

// kubernetesNamespaceOptions lists the cluster's namespaces containing search,
// in name order. A namespace carries no count: counting would mean listing
// every workload in the cluster, which is the read the cap exists to prevent.
func kubernetesNamespaceOptions(ctx context.Context, client kubernetes.Interface, search string) ([]query.FilterOption, error) {
	namespaces, err := client.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list Kubernetes namespaces: %w", err)
	}
	options := []query.FilterOption{}
	for _, namespace := range namespaces.Items {
		if search == "" || strings.Contains(strings.ToLower(namespace.Name), strings.ToLower(search)) {
			options = append(options, query.FilterOption{Value: namespace.Name})
		}
	}
	sort.Slice(options, func(i, j int) bool { return options[i].Value < options[j].Value })
	return options, nil
}

// kubernetesReadResources lists the resources a read covers, at most max of
// them. A picked pod is found among every pod in scope, since a pick does not
// narrow the selector the cap applies to.
func kubernetesReadResources(ctx context.Context, client kubernetes.Interface, options workload.ListOptions, filters []query.ColumnFilterValue) (workload.ListResult, error) {
	picksPod := slices.ContainsFunc(filters, func(filter query.ColumnFilterValue) bool {
		return filter.Kind == query.ColumnFilterKindWorkload && selectsPod(filter)
	})
	if !picksPod {
		return workload.List(ctx, client, options)
	}
	selected, err := workload.List(ctx, client, workload.ListOptions{Selector: options.Selector, Pods: true})
	if err != nil {
		return workload.ListResult{}, err
	}
	selected.Resources = slices.DeleteFunc(selected.Resources, func(resource workload.Resource) bool { return resource.Kind != "Pod" })
	return selected, nil
}

// kubernetesWorkloadOptions lists the workloads in scope containing search and
// the pods they run, uncapped: a pick narrows the read to itself, so any of
// them can be read. Controllers come first, because pods outnumber them and
// would fill a short list.
func kubernetesWorkloadOptions(ctx context.Context, client kubernetes.Interface, selector workload.Selector, search string) ([]query.FilterOption, error) {
	selected, err := workload.List(ctx, client, workload.ListOptions{Selector: selector, Pods: true})
	if err != nil {
		return nil, err
	}
	controllers, pods := []query.FilterOption{}, []query.FilterOption{}
	for _, resource := range selected.Resources {
		option := query.FilterOption{Value: resource.Namespace + "/" + resource.Kind + "/" + resource.Name, Count: 1}
		if !strings.Contains(strings.ToLower(option.Value), strings.ToLower(search)) {
			continue
		}
		if resource.Kind == "Pod" {
			pods = append(pods, option)
		} else {
			controllers = append(controllers, option)
		}
	}
	return append(controllers, pods...), nil
}

func kubernetesFilterOptionCounts(
	binding query.ColumnFilterBinding,
	resources []workload.Resource,
) (map[string]int64, error) {
	counts := make(map[string]int64)
	switch {
	case binding.Kind == query.ColumnFilterKindLabels && binding.Field == "labels":
		for _, resource := range resources {
			for key, value := range resource.Labels {
				counts[key+"="+value]++
			}
		}
	case strings.HasPrefix(binding.Field, "labels."):
		key := strings.TrimPrefix(binding.Field, "labels.")
		for _, resource := range resources {
			if value, ok := resource.Labels[key]; ok {
				counts[value]++
			}
		}
	default:
		return nil, fmt.Errorf("filter field %q has no Kubernetes lookup", binding.Field)
	}
	return counts, nil
}
