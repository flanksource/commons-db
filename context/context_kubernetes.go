//go:build !wasm

package context

import (
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	"github.com/flanksource/commons/logger"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/flanksource/commons-db/cache"
	dutyKubernetes "github.com/flanksource/commons-db/kubernetes"
)

type KubernetesConnection interface {
	Populate(Context, bool) (kubernetes.Interface, *rest.Config, error)
	Hash() string
	CanExpire() bool
	String() string
}

func (k Context) WithKubernetes(conn KubernetesConnection) Context {
	if conn == nil {
		return k
	}
	return k.WithValue("kubernetes-connection", conn)
}

// KubeAuthFingerprint generates a unique SHA-256 hash to identify the Kubernetes API server
// and client authentication details from the REST configuration.
func (k Context) KubeAuthFingerprint() string {
	kc, _ := k.Kubernetes()
	if kc == nil {
		return ""
	}
	rc := kc.RestConfig()
	if rc == nil {
		return ""
	}
	return dutyKubernetes.RestConfigFingerprint(rc)
}

func (k Context) KubernetesConnection() KubernetesConnection {
	val := k.Value("kubernetes-connection")
	if val == nil {
		return nil
	}
	if v, ok := val.(KubernetesConnection); ok {
		return v
	}
	return nil
}

var k8sclientcache = cache.NewCache[*KubernetesClient]("k8s-client-cache", 24*time.Hour)

func (k Context) Kubernetes() (*dutyKubernetes.Client, error) {
	conn := k.KubernetesConnection()
	if conn == nil {
		return nil, fmt.Errorf("kubernetes connection not set")
	}
	connHash := conn.Hash()
	cacheKey := k.kubernetesCacheKey(connHash)
	if client, err := k8sclientcache.Get(k, cacheKey); err == nil {
		k.Counter("context_kubernetes_client_cache_hit", "connection", connHash).Add(1)
		if _, err := client.Refresh(k); err != nil {
			return nil, err
		}
		return client.DutyClient(), nil
	}
	client, err := NewKubernetesClient(k, conn, connHash)
	if err != nil {
		return nil, err
	}
	_ = k8sclientcache.Set(k, cacheKey, client)
	k.Counter("context_kubernetes_client_cache_miss", "connection", connHash).Add(1)
	return client.DutyClient(), nil
}

func (k Context) kubernetesCacheKey(hash string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q|scope=%q|db=%p", hash, k.ConnectionCacheScope(), k.DB()))))
}

type localKubernetesContextKeyType struct{}
type portForwardManagerKey struct{}

var localKubernetesContextKey localKubernetesContextKeyType

var (
	defaultLocalKubernetesOnce sync.Once
	defaultLocalKubernetes     *dutyKubernetes.Client
	defaultLocalKubernetesErr  error
)

func (k Context) WithLocalKubernetes(client *dutyKubernetes.Client) Context {
	return k.WithValue(localKubernetesContextKey, client)
}

// WithPortForwardManager selects a caller-owned manager for workload URL resolution.
func (k Context) WithPortForwardManager(manager *dutyKubernetes.ForwardManager) Context {
	return k.WithValue(portForwardManagerKey{}, manager)
}

func (k Context) LocalKubernetes(kubeconfigPaths ...string) (*dutyKubernetes.Client, error) {
	if client, ok := k.Value(localKubernetesContextKey).(*dutyKubernetes.Client); ok && client != nil {
		return client, nil
	}

	// Explicit paths describe a caller-specific client and must never populate or
	// reuse the process default.
	if len(kubeconfigPaths) > 0 {
		log := logger.GetLogger("k8s")
		client, rc, err := dutyKubernetes.NewClient(log, kubeconfigPaths...)
		if err != nil {
			return nil, err
		}
		return dutyKubernetes.NewKubeClient(log, client, rc), nil
	}

	defaultLocalKubernetesOnce.Do(func() {
		log := logger.GetLogger("k8s")
		client, rc, err := dutyKubernetes.NewClient(log)
		if err != nil {
			defaultLocalKubernetesErr = err
			return
		}
		defaultLocalKubernetes = dutyKubernetes.NewKubeClient(log, client, rc)
	})
	return defaultLocalKubernetes, defaultLocalKubernetesErr
}

// wrapKubernetes gives wrapped the cluster access k carries.
func (k Context) wrapKubernetes(wrapped Context) Context {
	wrapped = wrapped.WithKubernetes(k.KubernetesConnection())
	if client, ok := k.Value(localKubernetesContextKey).(*dutyKubernetes.Client); ok && client != nil {
		wrapped = wrapped.WithLocalKubernetes(client)
	}
	if manager, ok := k.Value(portForwardManagerKey{}).(*dutyKubernetes.ForwardManager); ok && manager != nil {
		wrapped = wrapped.WithPortForwardManager(manager)
	}
	if clients, ok := k.Value(kubeContextClientsKey{}).(KubeContextClients); ok && clients != nil {
		wrapped = wrapped.WithKubeContextClients(clients)
	}
	return wrapped
}
