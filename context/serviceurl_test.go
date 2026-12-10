package context

import (
	"context"
	"net/url"
	"testing"

	dutyKubernetes "github.com/flanksource/commons-db/kubernetes"
	"github.com/flanksource/commons-db/models"
	commons "github.com/flanksource/commons/context"
	"github.com/flanksource/commons/logger"
	"github.com/flanksource/gomplate/v4"
	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestContext(t *testing.T) {
	RegisterFailHandler(ginkgo.Fail)
	ginkgo.RunSpecs(t, "Context Suite")
}

var _ = ginkgo.Describe("parseServiceRef", func() {
	type want struct {
		ok                            bool
		strategy, name, ns, port, pth string
		kind, selector                string
	}
	cases := []struct {
		raw  string
		want want
	}{
		{"svc://db.prod:5432", want{ok: true, strategy: "svc", name: "db", ns: "prod", port: "5432"}},
		{"svc://db:5432", want{ok: true, strategy: "svc", name: "db", port: "5432"}},
		{"ip://db.prod:5432", want{ok: true, strategy: "ip", name: "db", ns: "prod", port: "5432"}},
		{"proxy://app.prod:8080/PASJava", want{ok: true, strategy: "proxy", name: "app", ns: "prod", port: "8080", pth: "/PASJava"}},
		{"proxy://orders.prod/x?kind=pod&port=http", want{ok: true, strategy: "proxy", name: "orders", ns: "prod", port: "http", pth: "/x", kind: "pod"}},
		{"proxy://.prod:8080?kind=deployment&selector=app%3Dorders", want{ok: true, strategy: "proxy", ns: "prod", port: "8080", kind: "deployment", selector: "app=orders"}},
		{"host://ingress.prod", want{ok: true, strategy: "host", name: "ingress", ns: "prod"}},
		{"portforward://db.prod:5432", want{ok: true, strategy: "portforward", name: "db", ns: "prod", port: "5432"}},
		{"portforward://db.prod:5432?kind=service", want{ok: true, strategy: "portforward", name: "db", ns: "prod", port: "5432", kind: "service"}},
		{"portforward://api.prod:8080?kind=deployment", want{ok: true, strategy: "portforward", name: "api", ns: "prod", port: "8080", kind: "deployment"}},
		{"portforward://.prod:5432?selector=app%3Ddb", want{ok: true, strategy: "portforward", ns: "prod", port: "5432", selector: "app=db"}},
		{"portforward://.prod:5432", want{ok: false}}, // no name and no selector
		{"postgres://user:pass@host:5432/db", want{ok: false}},
		{"http://prometheus:9090", want{ok: false}},
		{"user:pass@tcp(host:3306)/db", want{ok: false}},
		{"", want{ok: false}},
	}

	for _, tc := range cases {
		tc := tc
		ginkgo.It("parses "+tc.raw, func() {
			ref, ok := parseServiceRef(tc.raw)
			Expect(ok).To(Equal(tc.want.ok))
			if !tc.want.ok {
				return
			}
			Expect(ref.strategy).To(Equal(tc.want.strategy))
			Expect(ref.name).To(Equal(tc.want.name))
			Expect(ref.namespace).To(Equal(tc.want.ns))
			Expect(ref.port).To(Equal(tc.want.port))
			Expect(ref.path).To(Equal(tc.want.pth))
			Expect(ref.kind).To(Equal(tc.want.kind))
			Expect(ref.selector).To(Equal(tc.want.selector))
		})
	}
})

var _ = ginkgo.Describe("expandServiceURL", func() {
	ordersLabels := map[string]string{"app": "orders"}
	ordersPod := func(name string, ready corev1.ConditionStatus) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", Labels: ordersLabels},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 8080}}}}},
			Status: corev1.PodStatus{
				Phase:      corev1.PodRunning,
				Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: ready}},
			},
		}
	}
	newCtx := func() Context {
		clientset := fake.NewSimpleClientset(
			ordersPod("orders-0", corev1.ConditionFalse),
			ordersPod("orders-2", corev1.ConditionTrue),
			ordersPod("orders-1", corev1.ConditionTrue),
			&appsv1.StatefulSet{
				ObjectMeta: metav1.ObjectMeta{Name: "orders", Namespace: "prod"},
				Spec:       appsv1.StatefulSetSpec{Selector: &metav1.LabelSelector{MatchLabels: ordersLabels}},
			},
			&appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "idle", Namespace: "prod"},
				Spec:       appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "idle"}}},
			},
			&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod"},
				Spec:       corev1.ServiceSpec{ClusterIP: "10.0.0.5"},
			},
			&networkingv1.Ingress{
				ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod"},
				Spec: networkingv1.IngressSpec{
					Rules: []networkingv1.IngressRule{{Host: "app.example.com"}},
				},
			},
			&networkingv1.Ingress{
				ObjectMeta: metav1.ObjectMeta{Name: "secure", Namespace: "prod"},
				Spec: networkingv1.IngressSpec{
					Rules: []networkingv1.IngressRule{{Host: "secure.example.com"}},
					TLS:   []networkingv1.IngressTLS{{Hosts: []string{"secure.example.com"}}},
				},
			},
		)
		client := dutyKubernetes.NewKubeClient(logger.GetLogger("test"), clientset, &rest.Config{Host: "https://api.k8s.local"})
		return Context{Context: commons.NewContext(context.Background())}.WithLocalKubernetes(client)
	}

	ginkgo.It("svc:// builds in-cluster DNS with the type's scheme", func() {
		got, err := newCtx().expandServiceURL("svc://db.prod:5432", models.ConnectionTypePostgres, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal("postgres://db.prod.svc.cluster.local:5432"))
	})

	ginkgo.It("keeps the user info and query templates verbatim for the hydration templater", func() {
		got, err := newCtx().expandServiceURL("svc://$(username):$(password)@db.prod:1433?database=$(properties.database)&kind=service&encrypt=disable", models.ConnectionTypeSQLServer, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal("sqlserver://$(username):$(password)@db.prod.svc.cluster.local:1433?database=$(properties.database)&encrypt=disable"))
	})

	ginkgo.It("refuses user info on an apiserver proxy url", func() {
		_, err := newCtx().expandServiceURL("proxy://$(username):$(password)@app.prod:8080", models.ConnectionTypeHTTP, "")
		Expect(err).To(MatchError(ContainSubstring("cannot carry user info")))
	})

	ginkgo.It("keeps resolved credentials out of expansion errors", func() {
		for _, raw := range []string{"proxy://alice:s3cret@app.prod:8080", "svc://alice:s3cret@db.prod:5432?port=80"} {
			_, err := newCtx().expandServiceURL(raw, models.ConnectionTypeHTTP, "")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).ToNot(ContainSubstring("s3cret"))
			Expect(err.Error()).ToNot(ContainSubstring("alice"))
		}
	})

	ginkgo.DescribeTable("expands edge-case authorities and queries",
		func(raw, want string) {
			got, err := newCtx().expandServiceURL(raw, models.ConnectionTypePostgres, "")
			Expect(err).ToNot(HaveOccurred())
			Expect(got).To(Equal(want))
		},
		ginkgo.Entry("upper-case scheme keeps user info", "SVC://user:pass@db.prod:5432", "postgres://user:pass@db.prod.svc.cluster.local:5432"),
		ginkgo.Entry("an @ in the query is not user info", "svc://db.prod?database=a@b", "postgres://db.prod.svc.cluster.local?database=a@b"),
		ginkgo.Entry("an @ in the path is not user info", "svc://db.prod:5432/a@b", "postgres://db.prod.svc.cluster.local:5432/a@b"),
		ginkgo.Entry("percent-encoded workload keys are consumed", "svc://db.prod?%6bind=service&encrypt=disable", "postgres://db.prod.svc.cluster.local?encrypt=disable"),
	)

	ginkgo.It("svc:// falls back to the connection namespace when omitted", func() {
		got, err := newCtx().expandServiceURL("svc://db:8080/api", models.ConnectionTypeHTTP, "prod")
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal("http://db.prod.svc.cluster.local:8080/api"))
	})

	ginkgo.It("ip:// resolves the service cluster IP", func() {
		got, err := newCtx().expandServiceURL("ip://db.prod:5432", models.ConnectionTypePostgres, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal("postgres://10.0.0.5:5432"))
	})

	ginkgo.It("host:// resolves the first ingress host (http when no TLS)", func() {
		got, err := newCtx().expandServiceURL("host://web.prod", models.ConnectionTypeHTTP, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal("http://app.example.com"))
	})

	ginkgo.It("host:// upgrades to https when the ingress terminates TLS for the host", func() {
		got, err := newCtx().expandServiceURL("host://secure.prod", models.ConnectionTypeHTTP, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal("https://secure.example.com"))
	})

	ginkgo.It("host:// rejects non-HTTP connection types", func() {
		_, err := newCtx().expandServiceURL("host://web.prod", models.ConnectionTypePostgres, "")
		Expect(err).To(HaveOccurred())
	})

	ginkgo.It("proxy:// builds the apiserver service-proxy URL for HTTP", func() {
		got, err := newCtx().expandServiceURL("proxy://app.prod:8080/PASJava", models.ConnectionTypeHTTP, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal("https://api.k8s.local/api/v1/namespaces/prod/services/http:app:8080/proxy/PASJava"))
	})

	ginkgo.It("proxy:// with ?kind=service keeps the service-proxy URL", func() {
		got, err := newCtx().expandServiceURL("proxy://app.prod:8080/PASJava?kind=service", models.ConnectionTypeHTTP, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal("https://api.k8s.local/api/v1/namespaces/prod/services/http:app:8080/proxy/PASJava"))
	})

	ginkgo.It("keeps the escaped scrape path and query on the service proxy URL", func() {
		got, err := newCtx().ResolveConnectionURL("proxy://app.prod:8080/probe%3Fapp?module=http_2xx", models.ConnectionTypeHTTP, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal("https://api.k8s.local/api/v1/namespaces/prod/services/http:app:8080/proxy/probe%3Fapp?module=http_2xx"))
	})

	ginkgo.It("proxy:// with ?kind=pod builds the pod-proxy URL with the named port resolved", func() {
		got, err := newCtx().expandServiceURL("proxy://orders-1.prod/orders?kind=pod&port=http", models.ConnectionTypeHTTP, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal("https://api.k8s.local/api/v1/namespaces/prod/pods/http:orders-1:8080/proxy/orders"))
	})

	ginkgo.It("proxy:// with a workload kind proxies to its first Ready pod and keeps other query params", func() {
		got, err := newCtx().expandServiceURL("proxy://orders.prod:8080/orders?kind=statefulset&token=abc", models.ConnectionTypeHTTP, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal("https://api.k8s.local/api/v1/namespaces/prod/pods/http:orders-1:8080/proxy/orders?token=abc"))
	})

	ginkgo.It("proxy:// with a selector proxies to a Ready pod it selects", func() {
		got, err := newCtx().expandServiceURL("proxy://.prod:8080/?kind=deployment&selector=app%3Dorders", models.ConnectionTypeHTTP, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal("https://api.k8s.local/api/v1/namespaces/prod/pods/http:orders-1:8080/proxy/"))
	})

	ginkgo.It("proxy:// registers the apiserver identity for the resolved URL", func() {
		got, err := newCtx().expandServiceURL("proxy://orders-1.prod:8080/orders?kind=pod", models.ConnectionTypeHTTP, "")
		Expect(err).ToNot(HaveOccurred())
		u, err := url.Parse(got + "/health")
		Expect(err).ToNot(HaveOccurred())
		proxy, err := dutyKubernetes.APIServerProxyFor(u)
		Expect(err).ToNot(HaveOccurred())
		Expect(proxy).ToNot(BeNil())
		Expect(proxy.Config().Host).To(Equal("https://api.k8s.local"))
	})

	ginkgo.It("proxy:// fails naming the workload when no pod is Ready", func() {
		_, err := newCtx().expandServiceURL("proxy://idle.prod:8080?kind=deployment", models.ConnectionTypeHTTP, "")
		Expect(err).To(MatchError(ContainSubstring("deployment/idle in namespace prod")))
	})

	ginkgo.It("proxy:// rejects an unknown kind", func() {
		_, err := newCtx().expandServiceURL("proxy://orders.prod:8080?kind=cronjob", models.ConnectionTypeHTTP, "")
		Expect(err).To(MatchError(ContainSubstring(`kind "cronjob" is not one of`)))
	})

	ginkgo.It("proxy:// rejects non-HTTP connection types", func() {
		_, err := newCtx().expandServiceURL("proxy://db.prod:5432", models.ConnectionTypePostgres, "")
		Expect(err).To(HaveOccurred())
	})

	ginkgo.It("leaves plain DSNs untouched", func() {
		got, err := newCtx().expandServiceURL("postgres://user:pass@host:5432/db", models.ConnectionTypePostgres, "")
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal("postgres://user:pass@host:5432/db"))
	})

	ginkgo.It("resolves inline workload URLs through the public connection URL seam", func() {
		got, err := newCtx().ResolveConnectionURL("svc://db:5432", models.ConnectionTypePostgres, "prod")
		Expect(err).ToNot(HaveOccurred())
		Expect(got).To(Equal("postgres://db.prod.svc.cluster.local:5432"))
	})
})

func TestRunTemplate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		template gomplate.Template
		env      map[string]any
		want     string
	}{
		{
			name: "simple variable substitution",
			template: gomplate.Template{
				Template: "Hello {{.name}}!",
			},
			env: map[string]any{
				"name": "World",
			},
			want: "Hello World!",
		},
		{
			name: "simple variable substitution $ syntax",
			template: gomplate.Template{
				Template: "Hello $(.name)!",
			},
			env: map[string]any{
				"name": "World",
			},
			want: "Hello World!",
		},
		{
			name: "simple variable substitution $ syntax | explicit delimiters",
			template: gomplate.Template{
				Template:   "Hello $(.name)!",
				LeftDelim:  "{{",
				RightDelim: "}}",
			},
			env: map[string]any{
				"name": "World",
			},
			want: "Hello $(.name)!",
		},
		{
			name: "mixed $ and {{}} syntax variables",
			template: gomplate.Template{
				Template: "{{.greeting}} $(.name)!",
			},
			env: map[string]any{
				"greeting": "Hi",
				"name":     "Alice",
			},
			want: "Hi Alice!",
		},
		{
			name: "conditional statement",
			template: gomplate.Template{
				Template: "{{if .isAdmin}}Admin{{else}}User{{end}}",
			},
			env: map[string]any{
				"isAdmin": true,
			},
			want: "Admin",
		},
		{
			name: "conditional statement with $ syntax",
			template: gomplate.Template{
				Template: "$(if .isAdmin)Admin$(else)User$(end)",
			},
			env: map[string]any{
				"isAdmin": true,
			},
			want: "Admin",
		},
		{
			name: "missing variable renders empty",
			template: gomplate.Template{
				Template: "Hello {{.missing}}!",
			},
			env:  map[string]any{},
			want: "Hello !",
		},
		{
			name: "missing variable under Strict renders text/template's <no value>",
			template: gomplate.Template{
				Template: "Hello {{.missing}}!",
				Strict:   true,
			},
			env:  map[string]any{},
			want: "Hello <no value>!",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			ctx := New()

			got, err := ctx.RunTemplate(tt.template, tt.env)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(got).To(Equal(tt.want))
		})
	}
}
