package kubernetesevents

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	dbcontext "github.com/flanksource/commons-db/context"
	_ "github.com/flanksource/commons-db/query/providers/sqlite"
	"github.com/flanksource/commons-db/tracing"
	"github.com/flanksource/commons-db/tracing/tracingtest"
)

func TestKubernetesEvents(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Kubernetes Events Trace Suite")
}

var seen = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func event(namespace, name string, count int32) *corev1.Event {
	return &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Namespace: namespace, Name: name, UID: types.UID(name)},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: namespace, Name: "api-1"},
		Type:           "Warning", Reason: "BackOff", Message: "Back-off restarting", Count: count,
		FirstTimestamp: metav1.NewTime(seen), LastTimestamp: metav1.NewTime(seen.Add(time.Minute)),
		Source: corev1.EventSource{Component: "kubelet", Host: "node-1"},
	}
}

var _ = Describe("kubernetes events", func() {
	start := func(client *fake.Clientset, namespace string) tracingtest.Env {
		env := tracingtest.NewEnv(map[string]tracing.TracePlugin{KindName: newKind(events{
			open: func(dbcontext.Context, Params) (target, error) {
				return target{client: client, namespace: namespace}, nil
			},
			retryAfter: 10 * time.Millisecond,
		})})
		return env
	}

	It("reads what the cluster holds, then follows, keeping a repeat once", func() {
		client := fake.NewClientset(event("shop", "crash", 1), event("other", "elsewhere", 1))
		watching := make(chan struct{}, 10)
		client.PrependWatchReactor("events", func(k8stesting.Action) (bool, watch.Interface, error) { watching <- struct{}{}; return false, nil, nil })
		env := start(client, "shop")
		session := env.Start(KindName, `{"connection":"connection://k8s","namespace":"shop"}`)
		Eventually(watching).WithTimeout(5 * time.Second).Should(Receive())
		Eventually(func() int64 { return session.Snapshot().EventCount }).WithTimeout(5 * time.Second).Should(BeNumerically(">=", 1))
		time.Sleep(50 * time.Millisecond)
		_, err := client.CoreV1().Events("shop").Update(context.Background(), event("shop", "crash", 4), metav1.UpdateOptions{})
		Expect(err).NotTo(HaveOccurred())
		rows := func() []any {
			info := session.Snapshot()
			if info.Events == nil {
				return nil
			}
			var counts []any
			for _, row := range env.Rows(info) {
				Expect(row["namespace"]).To(Equal("shop"))
				counts = append(counts, row["count"])
			}
			return counts
		}
		Eventually(rows).WithTimeout(5 * time.Second).Should(ConsistOf(BeNumerically("==", 4)))
	})

	It("refuses to start on a cluster whose events it may not list", func() {
		client := fake.NewClientset()
		client.PrependReactor("list", "events", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, errors.New("forbidden") })
		env := start(client, "")
		_, err := env.Runtime.Start(dbcontext.New(), tracing.StartRequest{Kind: KindName, Params: json.RawMessage(`{"connection":"connection://k8s"}`)})
		Expect(err).To(MatchError(ContainSubstring("forbidden")))
	})

	It("reads an event the newer events API wrote", func() {
		at := seen.Add(time.Hour)
		got := FromEvent(&corev1.Event{
			ObjectMeta: metav1.ObjectMeta{UID: "u1"}, EventTime: metav1.NewMicroTime(seen), ReportingController: "scheduler",
			Series: &corev1.EventSeries{Count: 9, LastObservedTime: metav1.NewMicroTime(at)},
		})
		Expect(got).To(And(HaveField("FirstSeen", seen), HaveField("LastSeen", at), HaveField("Count", int32(9)), HaveField("Source", "scheduler")))
	})
})
