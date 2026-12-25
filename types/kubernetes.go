//go:build !wasm

package types

import "k8s.io/client-go/kubernetes"

// KubernetesClientset is the client DutyContext gives access to.
type KubernetesClientset = kubernetes.Interface
