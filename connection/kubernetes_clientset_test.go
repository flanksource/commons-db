package connection

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	dbcontext "github.com/flanksource/commons-db/context"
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

	It("is nil, and not a nil *Clientset, when there is no config", func() {
		client, config, err := clientset(nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(config).To(BeNil())
		Expect(client == nil).To(BeTrue())
	})
})
