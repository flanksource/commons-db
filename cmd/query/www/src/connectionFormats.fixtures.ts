import type { DetectedFormat } from "./connectionFormats";

const daysAgo = (days: number) => new Date(Date.now() - days * 86_400_000).toISOString();

function traces(format: string, title: string, index: string, days: number, shape: "jaeger" | "flat"): DetectedFormat {
  return {
    format, title, signal: "traces", index, newest: { index, created: daysAgo(days) },
    properties: { index, format: shape },
  };
}

export const jaeger = traces("jaeger", "Jaeger spans", "jaeger-span-*", 0, "jaeger");
export const dataPrepper = traces("data-prepper", "OpenTelemetry spans (Data Prepper)", "otel-v1-apm-span-*", 1, "flat");
export const oldJaeger = traces("jaeger", "Jaeger spans", "jaeger-span-archive-*", 48, "jaeger");
export const unreadable: DetectedFormat = {
  ...traces("otel", "OpenTelemetry spans", "spans-custom", 3, "flat"),
  problem: "duration has no recognized source unit",
};
export const kubernetesLogs: DetectedFormat = {
  format: "kubernetes-flat", title: "Kubernetes logs", signal: "logs", index: "logstash-*",
  newest: { index: "logstash-2026.12.23", created: daysAgo(0) },
  profile: {
    provider: { type: "opensearch", options: { index: "logstash-*", search: { timeField: "@timestamp" } } },
    render: "logs",
    params: [{ name: "namespace", type: "list", field: "kubernetes_namespace_name" }],
    columns: [{ name: "timestamp", type: "datetime" }, { name: "message", label: "Message" }],
  },
};
