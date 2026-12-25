package connection

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"time"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/client-go/rest"
)

var _ = Describe("Kubernetes response handling", func() {
	DescribeTable("rejects invalid temporary credentials", func(status string) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"status":%s}`, status)
		}))
		DeferCleanup(server.Close)
		cfg, err := kubeconfigBytes(&rest.Config{Host: server.URL})
		Expect(err).NotTo(HaveOccurred())
		conn := KubernetesConnection{KubeconfigConnection: KubeconfigConnection{Kubeconfig: &types.EnvVar{ValueStatic: string(cfg)}}}
		data, _, err := conn.ServiceAccountKubeconfig(dbcontext.New(), ServiceAccountToken{Namespace: "team", ServiceAccount: "reader", TTL: time.Hour})
		Expect(err).To(HaveOccurred())
		Expect(data).To(BeNil())
	}, Entry("missing token", `{"expirationTimestamp":"2099-01-01T00:00:00Z"}`), Entry("missing expiry", `{"token":"issued"}`), Entry("expired", `{"token":"issued","expirationTimestamp":"2000-01-01T00:00:00Z"}`))

	It("honors a throttled cluster read with Retry-After", func() {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_, _ = fmt.Fprint(w, `{"kind":"ContainerCluster"}`)
		}))
		DeferCleanup(server.Close)
		cluster := CNRMConnection{ClusterResource: "app", ClusterResourceNamespace: "team"}
		_, err := cluster.clusterResource(dbcontext.New(), &rest.Config{Host: server.URL})
		Expect(err).NotTo(HaveOccurred())
		Expect(calls.Load()).To(Equal(int32(2)))
	})
})
