package types

// KubernetesClientset stands in for client-go's clientset, which alone makes a
// WebAssembly module 45 MB larger. Nothing implements it there.
type KubernetesClientset interface{ unavailableInWebAssembly() }
