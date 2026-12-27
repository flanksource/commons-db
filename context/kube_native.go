//go:build !wasm

package context

import (
	"fmt"
	"strconv"
	"strings"

	dutyKubernetes "github.com/flanksource/commons-db/kubernetes"
)

type localClient = dutyKubernetes.Client

func localKubernetesCacheScope(ctx Context) (*dutyKubernetes.Client, string, error) {
	client, err := ctx.LocalKubernetes()
	if err != nil {
		return nil, "", fmt.Errorf("error creating kubernetes client: %w", err)
	}
	scope := dutyKubernetes.RestConfigFingerprint(client.RestConfig())
	if scope == "" {
		scope = fmt.Sprintf("client-%p", client)
	}
	return client, scope, nil
}

// expandProxyURL builds an apiserver proxy URL: services/proxy for kind
// service, else pods/proxy to the Ready pod the workload resolves to. It
// registers the client's rest config for the URL, so connection transports
// authenticate to the apiserver (dutyKubernetes.APIServerProxyFor).
//
// RBAC: create/get on services/proxy or pods/proxy, and for workload kinds
// get on the kind plus list on pods.
func expandProxyURL(k Context, w workloadURL) (string, error) {
	if w.scheme != "http" && w.scheme != "https" {
		return "", fmt.Errorf("workload url %q: proxy strategy only supports HTTP connections", w.raw)
	}
	restConfig := w.client.RestConfig()
	base := strings.TrimRight(restConfig.Host, "/")
	if base == "" {
		return "", fmt.Errorf("workload url %q: apiserver host unknown", w.raw)
	}
	resource, target, err := proxyTarget(k, w)
	if err != nil {
		return "", fmt.Errorf("workload url %q: %w", w.raw, err)
	}
	proxyBase := fmt.Sprintf("%s/api/v1/namespaces/%s/%s/%s/proxy", base, w.ref.namespace, resource, target)
	if err := dutyKubernetes.RegisterAPIServerProxy(proxyBase, restConfig); err != nil {
		return "", fmt.Errorf("workload url %q: %w", w.raw, err)
	}
	return proxyBase + w.ref.path, nil
}

// proxyTarget returns the proxy resource (services or pods) and its
// `[scheme:]name[:port]` segment.
func proxyTarget(k Context, w workloadURL) (string, string, error) {
	if w.ref.kindOrService() == "service" {
		if w.ref.name == "" {
			return "", "", fmt.Errorf("a service proxy needs a service name; select pods with a workload kind")
		}
		if w.ref.port == "" {
			return "services", w.ref.name, nil
		}
		return "services", fmt.Sprintf("%s:%s:%s", w.scheme, w.ref.name, w.ref.port), nil
	}
	pod, err := dutyKubernetes.ResolvePodPort(k, w.client, dutyKubernetes.WorkloadTarget{
		Namespace: w.ref.namespace, Kind: w.ref.kind, Name: w.ref.name, LabelSelector: w.ref.selector, Port: w.ref.port,
	})
	if err != nil {
		return "", "", err
	}
	return "pods", fmt.Sprintf("%s:%s:%d", w.scheme, pod.Pod, pod.Port), nil
}

func expandPortForwardURL(k Context, w workloadURL) (string, error) {
	remotePort := 0
	if w.ref.port != "" {
		p, err := strconv.Atoi(w.ref.port)
		if err != nil {
			return "", fmt.Errorf("workload url %q: invalid port %q: %w", w.raw, w.ref.port, err)
		}
		remotePort = p
	}
	manager, _ := k.Value(portForwardManagerKey{}).(*dutyKubernetes.ForwardManager)
	if manager == nil {
		manager = dutyKubernetes.DefaultForwardManager()
	}
	localPort, err := manager.Forward(k, w.client, w.client.RestConfig(), dutyKubernetes.PortForwardOptions{
		Namespace:     w.ref.namespace,
		Name:          w.ref.name,
		LabelSelector: w.ref.selector,
		RemotePort:    remotePort,
		Kind:          w.ref.kindOrService(),
	})
	if err != nil {
		return "", fmt.Errorf("workload url %q: %w", w.raw, err)
	}
	return buildServiceURL(w.scheme, "localhost", strconv.Itoa(localPort), w.ref.path), nil
}
