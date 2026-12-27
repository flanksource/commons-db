// Package kubernetesevents is the kubernetes_events trace kind: the events a
// cluster still holds, and those it goes on to report.
package kubernetesevents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"

	"github.com/flanksource/commons-db/connection"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/recordresults"
	"github.com/flanksource/commons-db/tracing"
)

// KindName is the name the kind is served as.
const KindName = "kubernetes_events"

const (
	pageSize = 500
	// maxFailures is how many times in a row the watch may fail to resume.
	maxFailures = 5
)

// Params choose the cluster and namespace whose events are read.
type Params struct {
	Connection string `json:"connection" clicky:"required,title=Connection"`
	// Namespace is empty for every namespace the connection reads.
	Namespace string `json:"namespace,omitempty" clicky:"title=Namespace"`
}

func (p Params) Validate() error {
	if strings.TrimSpace(p.Connection) == "" {
		return errors.New("connection is required: the cluster whose events to read")
	}
	return nil
}

// Event is one event as last reported: a repeat raises its count.
type Event struct {
	Key       string    `json:"key" pretty:"hide" filter:"exact"`
	LastSeen  time.Time `json:"lastSeen" pretty:"label=Last seen" sort:"lastSeen"`
	FirstSeen time.Time `json:"firstSeen" pretty:"label=First seen" sort:"firstSeen"`
	Type      string    `json:"type" filter:"terms"`
	Reason    string    `json:"reason" filter:"terms"`
	Namespace string    `json:"namespace" filter:"terms"`
	Kind      string    `json:"kind" filter:"terms"`
	Name      string    `json:"name" filter:"terms"`
	Message   string    `json:"message" filter:"text"`
	Count     int32     `json:"count" sort:"count"`
	Source    string    `json:"source,omitempty" filter:"terms"`
	Host      string    `json:"host,omitempty" filter:"terms"`
}

// FromEvent reads an event written through either of the events APIs: the
// newer one leaves the older one's times and counts empty.
func FromEvent(event *corev1.Event) Event {
	first := earliest(event.FirstTimestamp.Time, event.EventTime.Time, event.CreationTimestamp.Time)
	last, count := cmp.Or(event.LastTimestamp.Time, event.EventTime.Time, first), max(event.Count, 1)
	if event.Series != nil {
		last, count = cmp.Or(event.Series.LastObservedTime.Time, last), max(event.Series.Count, count)
	}
	return Event{
		Key: string(event.UID), FirstSeen: first.UTC(), LastSeen: last.UTC(), Type: event.Type, Reason: event.Reason,
		Namespace: event.InvolvedObject.Namespace, Kind: event.InvolvedObject.Kind, Name: event.InvolvedObject.Name,
		Message: strings.TrimSpace(event.Message), Count: count,
		Source: cmp.Or(event.Source.Component, event.ReportingController), Host: event.Source.Host,
	}
}

func earliest(times ...time.Time) time.Time {
	for _, at := range times {
		if !at.IsZero() {
			return at
		}
	}
	return time.Time{}
}

type target struct {
	client    kubernetes.Interface
	namespace string
}

type events struct {
	open func(dbcontext.Context, Params) (target, error)
	// retryAfter paces a watch that failed to resume.
	retryAfter time.Duration
}

func (events) Params() Params { return Params{} }

func (events) Schema() recordresults.ResultType[Event] {
	return recordresults.ResultType[Event]{
		Title: "Kubernetes events", TimeColumn: "lastSeen", KeyColumn: "key", OnConflict: recordstore.OnConflictReplace,
	}
}

type captureKey struct{}

type capture struct {
	target
	version string
}

// Prepare reads the events the cluster holds, so one that cannot be read
// refuses the start.
func (e events) Prepare(ctx dbcontext.Context, params Params, records tracing.Emitter[Event]) (dbcontext.Context, func() error, error) {
	opened, err := e.open(ctx, params)
	if err != nil {
		return ctx, nil, err
	}
	run := &capture{target: opened}
	return ctx.WithValue(captureKey{}, run), nil, run.list(ctx, func(event Event) error {
		// Nothing drains the buffer until the capture runs, so waiting for
		// room here would wait for ever.
		if !records.TryEmit(event) {
			return fmt.Errorf("the cluster holds more events than one read can take; pick a namespace")
		}
		return nil
	})
}

func (e events) Handle(ctx dbcontext.Context, _ Params, records tracing.Emitter[Event], _ tracing.Records[Event]) error {
	run := ctx.Value(captureKey{}).(*capture)
	emit := func(event Event) error { return records.Emit(ctx, event) }
	for failures := 0; ; {
		progressed, err := run.follow(ctx, emit)
		if ctx.Err() != nil {
			return nil
		}
		if apierrors.IsResourceExpired(err) || apierrors.IsGone(err) {
			err = run.list(ctx, emit)
		}
		if progressed || err == nil {
			failures = 0
		}
		if err != nil {
			if failures++; failures >= maxFailures {
				return fmt.Errorf("follow kubernetes events: %w", err)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(e.retryAfter):
		}
	}
}

// list reads every event the cluster holds, leaving the capture where a watch
// goes on from.
func (c *capture) list(ctx context.Context, emit func(Event) error) error {
	options := metav1.ListOptions{Limit: pageSize}
	for {
		page, err := c.client.CoreV1().Events(c.namespace).List(ctx, options)
		if err != nil {
			return fmt.Errorf("list kubernetes events: %w", err)
		}
		for index := range page.Items {
			if err := emit(FromEvent(&page.Items[index])); err != nil {
				return err
			}
		}
		if c.version, options.Continue = page.ResourceVersion, page.Continue; options.Continue == "" {
			return nil
		}
	}
}

// follow watches until the server ends the watch, which it does every few
// minutes, reporting whether it saw anything.
func (c *capture) follow(ctx context.Context, emit func(Event) error) (progressed bool, err error) {
	watcher, err := c.client.CoreV1().Events(c.namespace).Watch(ctx, metav1.ListOptions{ResourceVersion: c.version, AllowWatchBookmarks: true})
	if err != nil {
		return false, err
	}
	defer watcher.Stop()
	for {
		var change watch.Event
		var open bool
		select {
		case <-ctx.Done():
			return progressed, nil
		case change, open = <-watcher.ResultChan():
		}
		if !open {
			return progressed, nil
		}
		if change.Type == watch.Error {
			return progressed, apierrors.FromObject(change.Object)
		}
		event, ok := change.Object.(*corev1.Event)
		if !ok {
			continue
		}
		progressed = true
		c.version = event.ResourceVersion
		// An event deleted is one the cluster let go of, not one that happened.
		if change.Type == watch.Added || change.Type == watch.Modified {
			if err := emit(FromEvent(event)); err != nil {
				return progressed, err
			}
		}
	}
}

func openCluster(ctx dbcontext.Context, params Params) (target, error) {
	scoped, err := connection.KubernetesNamespace(ctx, params.Connection)
	if err != nil {
		return target{}, err
	}
	if scoped != "" && params.Namespace != "" && params.Namespace != scoped {
		return target{}, fmt.Errorf("connection reads only namespace %q, not %q", scoped, params.Namespace)
	}
	client, _, err := (connection.KubeconfigConnection{ConnectionName: params.Connection}).Populate(ctx)
	if err != nil {
		return target{}, err
	}
	if client == nil {
		return target{}, errors.New("the kubernetes connection returned no client")
	}
	return target{client: client, namespace: cmp.Or(params.Namespace, scoped)}, nil
}

func newKind(handler events) *tracing.Handler[Params, Event] {
	return tracing.NewHandler[Params, Event](handler, tracing.Capabilities{Historical: true, Follow: true}).WithSecretMasking("key")
}

// Kind is the kubernetes_events kind.
func Kind() *tracing.Handler[Params, Event] {
	return newKind(events{open: openCluster, retryAfter: 2 * time.Second})
}
