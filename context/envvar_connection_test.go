package context

import (
	gocontext "context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/flanksource/commons/logger"
	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	dutyKubernetes "github.com/flanksource/commons-db/kubernetes"
	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons-db/types"
)

var _ = ginkgo.Describe("the credential of another connection", func() {
	var (
		stored map[string]models.Connection
		asked  map[string]int
		mu     sync.Mutex
		ctx    Context
	)

	ginkgo.BeforeEach(func() {
		envCache.Flush()
		ginkgo.DeferCleanup(envCache.Flush)
		stored, asked = map[string]models.Connection{}, map[string]int{}
		ctx = cacheTestContext("https://cluster", "principal", "from-secret", "endpoint").WithConnectionResolver(func(_ Context, reference string) (*models.Connection, error) {
			mu.Lock()
			defer mu.Unlock()
			asked[reference]++
			connection, ok := stored[reference]
			if !ok {
				return nil, nil
			}
			connection.Name = reference
			return &connection, nil
		})
	})

	at := func(after time.Duration) *time.Time {
		expires := time.Now().Add(after)
		return &expires
	}
	read := func(reference string) (string, error) {
		return GetEnvStringFromCache(ctx, reference, "prod")
	}

	ginkgo.DescribeTable("is its password or token", func(connection models.Connection, expected string) {
		stored["connection://vault/key"] = connection
		Expect(read("connection://vault/key")).To(Equal(expected))
	},
		ginkgo.Entry("a password", models.Connection{Type: "telltale-vault", Password: "hunter2\n"}, "hunter2"),
		ginkgo.Entry("a password beside a user name", models.Connection{Type: models.ConnectionTypePostgres, URL: "secret://none/none", Username: "app", Password: "hunter2"}, "hunter2"),
		ginkgo.Entry("a bearer token", models.Connection{Type: models.ConnectionTypeHTTP, Properties: types.JSONStringMap{"bearer": "hunter2"}}, "hunter2"),
		ginkgo.Entry("the password of a connection with basic authentication", models.Connection{Type: models.ConnectionTypeHTTP,
			Properties: types.JSONStringMap{"authType": "basic", "password": "hunter2", "bearer": "stale"}}, "hunter2"),
		ginkgo.Entry("a reference", models.Connection{Type: models.ConnectionTypeGithub, Namespace: "prod", Password: "secret://database/password"}, "from-secret"),
	)

	ginkgo.DescribeTable("says why there is none", func(connection models.Connection, expected string) {
		stored["connection://vault/key"] = connection
		_, err := read("connection://vault/key")
		Expect(err).To(MatchError(And(ContainSubstring("the credential of connection://vault/key: "), ContainSubstring(expected), Not(ContainSubstring("hunter2")))))
	},
		ginkgo.Entry("two keys", models.Connection{Type: models.ConnectionTypeAWS, Username: "AKIAEXAMPLE", Password: "hunter2"}, "not one value"),
		ginkgo.Entry("a password and a token", models.Connection{Type: models.ConnectionTypeHTTP, Password: "hunter2", Properties: types.JSONStringMap{"bearer": "hunter2"}}, "both a password and a bearer token"),
		ginkgo.Entry("only a certificate", models.Connection{Type: models.ConnectionTypeGithub, Certificate: "hunter2"}, "without a password or a token"),
		ginkgo.Entry("an OAuth client", models.Connection{Type: models.ConnectionTypeHTTP, Password: "hunter2", Properties: types.JSONStringMap{"authType": "oauth"}}, "its authType is oauth"),
		ginkgo.Entry("a connection that did not load", models.Connection{Type: models.ConnectionTypeGithub, Password: "hunter2", Warnings: []string{"it is not valid"}}, "it is not valid"),
		ginkgo.Entry("an end within the minute", models.Connection{Type: "telltale-vault", Password: "hunter2", ExpiresAt: at(59 * time.Second)}, "it expires too soon"),
	)

	ginkgo.It("says that a connection is not there, and refuses what is no reference", func() {
		_, err := read("connection://vault/none")
		Expect(err).To(MatchError("the credential of connection://vault/none: there is no such connection"))
		wrong := "hunter2"
		_, err = GetEnvValueFromCache(ctx, types.EnvVar{ValueFrom: &types.EnvVarSource{Connection: &wrong}}, "prod")
		Expect(err).To(MatchError(And(ContainSubstring("invalid connection reference"), Not(ContainSubstring("hunter2")))))
	})

	ginkgo.It("is looked up once for all who ask together, and until it is refused", func() {
		const callers = 100
		stored["connection://vault/key"] = models.Connection{Type: "telltale-vault", Password: "one", ExpiresAt: at(time.Hour)}
		var done sync.WaitGroup
		var wrong atomic.Int32
		for range callers {
			done.Go(func() {
				if value, err := read("connection://vault/key"); err != nil || value != "one" {
					wrong.Add(1)
				}
			})
		}
		done.Wait()
		Expect(wrong.Load()).To(BeZero())
		Expect(asked).To(Equal(map[string]int{"connection://vault/key": 1}))

		mu.Lock()
		stored["connection://vault/key"] = models.Connection{Type: "telltale-vault", Password: "two", ExpiresAt: at(time.Hour)}
		mu.Unlock()
		Expect(read("connection://vault/key")).To(Equal("one"))
		Expect(InvalidateConnectionCredential(ctx, "connection://vault/key")).To(Succeed())
		Expect(read("connection://vault/key")).To(Equal("two"))
	})

	ginkgo.It("is not kept until a minute before the end, also of what it was made from", func() {
		ctx = ctx.WithSecretTTL(0)
		stored["connection://vault/short"] = models.Connection{Type: "telltale-vault", Password: "short", ExpiresAt: at(time.Minute + 100*time.Millisecond)}
		stored["connection://app"] = models.Connection{Type: models.ConnectionTypeHTTP, Properties: types.JSONStringMap{"bearer": "connection://vault/short"}}
		Expect(read("connection://app")).To(Equal("short"))
		Expect(read("connection://app")).To(Equal("short"))
		Expect(asked).To(Equal(map[string]int{"connection://app": 1, "connection://vault/short": 1}))
		time.Sleep(110 * time.Millisecond)
		mu.Lock()
		stored["connection://vault/short"] = models.Connection{Type: "telltale-vault", Password: "next", ExpiresAt: at(time.Hour)}
		mu.Unlock()
		Expect(read("connection://app")).To(Equal("next"))
	})

	ginkgo.It("is dropped with the secret that it was made from", func() {
		stored["connection://prod/db"] = models.Connection{Type: models.ConnectionTypePostgres, Namespace: "prod", Password: "secret://database/password"}
		Expect(read("connection://prod/db")).To(Equal("from-secret"))
		client, err := ctx.LocalKubernetes()
		Expect(err).NotTo(HaveOccurred())
		_, err = client.CoreV1().Secrets("prod").Update(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "database", Namespace: "prod"}, Data: map[string][]byte{"password": []byte("rotated")}}, metav1.UpdateOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(read("connection://prod/db")).To(Equal("from-secret"))
		headers := `[{"name":"X-Key","valueFrom":{"connection":"connection://prod/db"}}]`
		Expect(InvalidateConnectionSecrets(ctx, &models.Connection{Type: models.ConnectionTypeHTTP, Properties: types.JSONStringMap{HeadersProperty: headers}})).To(Succeed())
		Expect(read("connection://prod/db")).To(Equal("rotated"))
	})

	ginkgo.It("does not keep a failure", func() {
		_, err := read("connection://vault/late")
		Expect(err).To(HaveOccurred())
		stored["connection://vault/late"] = models.Connection{Type: "telltale-vault", Password: "here"}
		Expect(read("connection://vault/late")).To(Equal("here"))
	})

	ginkgo.It("names the connections of a cycle, wherever callers begin in it", func(spec ginkgo.SpecContext) {
		stored["connection://a"] = models.Connection{Type: models.ConnectionTypeGithub, Password: "connection://b"}
		stored["connection://b"] = models.Connection{Type: models.ConnectionTypeGithub, Password: "connection://a"}
		_, err := read("connection://a")
		Expect(err).To(MatchError(ContainSubstring("a connection needs its own credential: connection://a -> connection://b -> connection://a")))

		both := make(chan struct{})
		var once sync.Once
		inner := ctx.ConnectionResolver()
		var arrived atomic.Int32
		ctx = ctx.WithConnectionResolver(func(ctx Context, reference string) (*models.Connection, error) {
			if arrived.Add(1) == 2 {
				once.Do(func() { close(both) })
			}
			<-both
			return inner(ctx, reference)
		})
		failures := make(chan error, 2)
		for _, reference := range []string{"connection://a", "connection://b"} {
			go func() {
				_, err := read(reference)
				failures <- err
			}()
		}
		for range 2 {
			Eventually(spec, failures).Should(Receive(MatchError(ContainSubstring("a connection needs its own credential"))))
		}
	}, ginkgo.NodeTimeout(20*time.Second))

	ginkgo.It("stops at too many connections", func() {
		name := func(i int) string { return fmt.Sprintf("connection://n%d", i) }
		for i := range maxConnectionDepth + 1 {
			stored[name(i)] = models.Connection{Type: models.ConnectionTypeGithub, Password: name(i + 1)}
		}
		stored[name(maxConnectionDepth-1)] = models.Connection{Type: models.ConnectionTypeGithub, Password: "deep"}
		Expect(read(name(0))).To(Equal("deep"))
		envCache.Flush()
		stored[name(maxConnectionDepth-1)] = models.Connection{Type: models.ConnectionTypeGithub, Password: name(maxConnectionDepth)}
		_, err := read(name(0))
		Expect(err).To(MatchError(And(ContainSubstring("more than 8 connections"), ContainSubstring("connection://n0 -> connection://n1"))))
	})

	ginkgo.It("is read as the other connection is, not from the cluster this one selects", func() {
		other := dutyKubernetes.NewKubeClient(logger.GetLogger("test"), fake.NewSimpleClientset(
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "database", Namespace: "prod"}, Data: map[string][]byte{"password": []byte("from-other-cluster")}}), &rest.Config{Host: "https://other"})
		ctx = ctx.WithKubeContextClients(func(dutyKubernetes.Options) (*dutyKubernetes.Client, error) { return other, nil })
		stored["connection://prod/db"] = models.Connection{Type: models.ConnectionTypePostgres, Namespace: "prod", Password: "secret://database/password"}
		hydrated, err := HydrateConnection(ctx.Wrap(gocontext.Background()), &models.Connection{Type: models.ConnectionTypeHTTP, Namespace: "prod", Username: "secret://database/password", Password: "connection://prod/db",
			Properties: types.JSONStringMap{KubeContextProperty: "other"}})
		Expect(err).NotTo(HaveOccurred())
		Expect([]string{hydrated.Username, hydrated.Password}).To(Equal([]string{"from-other-cluster", "from-secret"}))
	})

	ginkgo.It("is not shared by contexts that resolve a reference in their own way", func() {
		stored["connection://vault/key"] = models.Connection{Type: "telltale-vault", Password: "mine"}
		Expect(read("connection://vault/key")).To(Equal("mine"))
		theirs := ctx.WithConnectionResolver(func(Context, string) (*models.Connection, error) {
			return &models.Connection{Type: "telltale-vault", Password: "theirs"}, nil
		})
		Expect(GetEnvStringFromCache(theirs, "connection://vault/key", "prod")).To(Equal("theirs"))
	})

	ginkgo.It("leaves the property that names another connection as it is", func() {
		hydrated, err := HydrateConnection(ctx, &models.Connection{Type: models.ConnectionTypeOpenTelemetry, Properties: types.JSONStringMap{NestedConnectionProperty: "connection://prod/search"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(hydrated.Properties).To(HaveKeyWithValue(NestedConnectionProperty, "connection://prod/search"))
		Expect(asked).To(BeEmpty())
	})

	ginkgo.It("waits longer than other lookups, and no longer than it may", func() {
		Expect(connectionTimeout(ctx)).To(Equal(2 * time.Minute))
		slow := ctx.WithConnectionResolver(func(ctx Context, _ string) (*models.Connection, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		})
		short, cancel := slow.WithTimeout(20 * time.Millisecond)
		defer cancel()
		_, err := GetEnvStringFromCache(short, "connection://vault/slow", "prod")
		Expect(err).To(And(MatchError(gocontext.DeadlineExceeded), MatchError(ContainSubstring("connection://vault/slow"))))
	})
})
