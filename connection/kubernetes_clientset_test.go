package connection

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/pkg/kube/auth"
	"github.com/flanksource/commons-db/types"
)

// What other modules call, or are given as an interface.
var (
	_ dbcontext.KubernetesConnection = KubernetesConnection{}

	_, _, _ interface {
		KubernetesClient(dbcontext.Context, bool) (kubernetes.Interface, *rest.Config, error)
	} = &EKSConnection{}, &GKEConnection{}, &CNRMConnection{}
)

var _ = Describe("A Kubernetes connection's clientset", func() {
	conn := KubernetesConnection{KubeconfigConnection: KubeconfigConnection{Kubeconfig: &types.EnvVar{ValueStatic: `{"apiVersion":"v1","kind":"Config","current-context":"c",
"contexts":[{"name":"c","context":{"cluster":"c"}}],"clusters":[{"name":"c","cluster":{"server":"https://cluster.example.test"}}]}`}}}

	It("comes with the config that it is of", func() {
		client, config, err := conn.Populate(dbcontext.New(), false)
		Expect(err).NotTo(HaveOccurred())
		Expect(config.Host).To(Equal("https://cluster.example.test"))
		Expect(client.CoreV1().RESTClient().Get().URL().Host).To(Equal("cluster.example.test"))
	})

	It("keeps the config when client construction fails", func() {
		cfg := &rest.Config{Host: "https://cluster.example.test", TLSClientConfig: rest.TLSClientConfig{CAData: []byte("invalid")}}
		client, got, err := clientset(cfg, nil)
		Expect(err).To(HaveOccurred())
		Expect(client == nil).To(BeTrue())
		Expect(got).To(BeIdenticalTo(cfg))
	})

	It("isolates named clients, callbacks and inspection keys by reader", func() {
		base := dbcontext.New().WithConnectionResolver(func(_ dbcontext.Context, _ string) (*models.Connection, error) {
			return &models.Connection{Name: "shared", Certificate: "op://team/cluster/config"}, nil
		}).WithKubernetes(KubernetesConnection{KubeconfigConnection: KubeconfigConnection{ConnectionName: "connection://shared"}})
		var scopes, keys []string
		for _, host := range []string{"first.example.test", "second.example.test"} {
			ctx := base.WithOnePasswordReader(func(dbcontext.Context, string) (string, error) {
				cfg, err := kubeconfigBytes(&rest.Config{Host: "https://" + host, BearerToken: "fixture"})
				return string(cfg), err
			})
			scopes = append(scopes, ctx.ConnectionCacheScope())
			client, err := ctx.Kubernetes()
			Expect(err).NotTo(HaveOccurred())
			Expect(client.RestConfig().Host).To(Equal("https://" + host))
			key := client.RestConfig().AuthProvider.Config["conn"]
			keys = append(keys, key)
			Expect(auth.GetAuthenticator(key)).ToNot(BeNil())
			cached, err := ctx.Kubernetes()
			Expect(err).NotTo(HaveOccurred())
			Expect(cached.RestConfig().Host).To(Equal("https://" + host))
		}
		Expect(scopes[0]).NotTo(Equal(scopes[1]))
		Expect(keys[0]).NotTo(Equal(keys[1]))
	})

	It("is nil, and not a nil *Clientset, when there is no config", func() {
		client, config, err := clientset(nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(config).To(BeNil())
		Expect(client == nil).To(BeTrue())
	})
})
