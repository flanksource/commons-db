---
title: k8s
description: The k8s kind — pod logs read straight from the Kubernetes API for every workload a target selector matches, cursor-paged forward in time, with a live tail.
sidebar:
  label: k8s
  order: 11
---

The `k8s` kind reads container logs from the Kubernetes API, for every workload the profile's target selector matches. It needs no log stack, but it only reaches pods that still exist. To read the same lines after a shipper has put them in Loki, use [`loki`](/query/kinds/loki/).

## Connection

A [`kubernetes`](/connections/types/kubernetes/) connection, referenced as `provider.connection: connection://name`. The connection can scope its reads to one namespace. A query that names no namespace then reads only that namespace, and a query that pins another namespace fails with `query reads namespace ..., but connection ... is scoped to namespace ...`. The connection's `max_resources` property caps how many workloads one target resolves to, 20 by default, and a result cut by it is reported as truncated.

## Spec fields

The workload target is written in the `query`, in the Kubernetes query grammar. Provider options describe only how logs are read from the matching pods.

| Field | YAML key | Meaning |
| --- | --- | --- |
| Target | `query` | The workload selector, for example `kind=Deployment namespace=tenant-a name=checkout`. The keys are `kind`, `apiVersion`, `namespace`, `name`, `uid` and `labels.<key>` |
| Pods | `options.pods` | A list of resource selectors that narrow the pods resolved from the selected workloads |
| Containers | `options.containers` | Match expressions that pick which containers of each pod to read. A leading `!` excludes |
| Start | `options.start` | The start of the read. Defaults to `now-1h` |
| End | `options.end` | The end of the read |
| Limit | `options.limit` | The most lines to read, as a string |

The options `kind`, `apiVersion`, `namespace`, `name`, `uid` and `labels` are refused, with a message that says to declare them in `query`.

A read is always bounded below. When nothing sets a start, it starts at `now-1h`, because an unbounded read would buffer every line every pod in scope still retains before serving a row.

## Generated controls

The kind generates the filter controls for every profile it backs, so a profile does not declare them. The time range defaults to `>=now-1h` and is generated only when the profile declares no `time-from` or `time-to` parameter of its own. A namespace picker is generated unless the target pins one namespace or the profile declares a `namespace` parameter. A workload picker offers the pods the target resolves to, and a label picker offers the labels of the selected workloads. Picking one pod narrows the pods the scope resolves to, because selectors only ever combine with `AND`, and a pod folded into a `kind=Deployment` scope would match no workload at all.

## Capabilities

| Capability | Support |
| --- | --- |
| Column filters | Yes: the generated time, namespace, workload and labels controls |
| Filter value lookup | Yes |
| Requested sort | No. The order is fixed at ascending time |
| Paging | Cursor only. Offset paging is refused |
| Live tail | Yes, one held-open read per container |

## Order and paging

The kubelet can resume forward from a timestamp and from nothing else. There is no upper bound, no offset and no continuation token, so ascending time is the only order a cursor can page. The kind supplies that order, so a profile declares no `order`:

```yaml
order:
  - {column: timestamp}
  - {column: id, unique: true}
```

A profile that declares any other order fails with `a Kubernetes log cursor resumes from a timestamp the API can seek to, so it pages only by timestamp ascending then id`.

A page moves the start up to the cursor's second, reads at most `limit + 1` lines per container, and discards the part of that second it already served. Each container's own stream is ascending, so the first `limit + 1` lines overall cannot include a line outside the first `limit + 1` of its own stream. That bound makes a page cost the same however deep the walk is, unlike buffering the whole window and slicing it. The id on each line is the pod, the container and the position within its instant, which is the tiebreaker for two lines written in the same instant by different containers.

## Example

```yaml
profile: Kubernetes Pod Logs
render: logs
provider:
  type: k8s
  connection: connection://kubernetes
limits:
  pageSize: 500
  maxPageSize: 500
query: "kind={{.params.kind}} namespace={{.params.namespace}} name={{.params.name}}"
processors:
  - use: logs.dedupe
params:
  - name: namespace
    label: Namespace
    type: string
    required: true
  - name: kind
    label: Kind
    type: enum
    default: Deployment
    options: [Pod, Deployment, StatefulSet, DaemonSet]
  - name: name
    label: Name
    type: string
    required: true
columns:
  - name: timestamp
    label: Time
    type: datetime
  - name: pod
    label: Pod
  - name: container
    label: Container
  - name: count
    label: Seen
    type: number
  - name: message
    label: Message
```

## Rows

Each row has `timestamp`, `message` and `id`. It also carries `hash`, `severity`, `host` and `source` when the line has them, and the pod and container the line was read from, since a multi-container pod would otherwise be unattributable. The read metadata wins over a pod label of the same name, because it states where the line actually came from. Rows are oldest first, merged across containers by timestamp and then id.

## Live tail

`Stream` follows every selected container as the kubelet writes it, with the same target, bounds and ids a page resolves, so a session started from a page's cursor continues that walk instead of beginning a second one. It refuses an order other than ascending time. A target that matches no containers fails with `nothing to tail: ... matched no containers`. One container failing stops the whole tail. See [streaming and sessions](/query/streaming/).

## Limits and gotchas

- Only existing pods have logs to read. A deleted pod's lines are gone from here.
- A workload list longer than the connection's `max_resources` is truncated, and the page reports it.
- `logs.dedupe` folds within a page, so the same message can surface again on a later page. See [processors](/query/processors/).
