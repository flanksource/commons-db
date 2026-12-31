package eventsource_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/flanksource/clicky/jsonrpc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/plugin"
	"github.com/flanksource/commons-db/plugin/eventsource"
)

func TestEventSource(t *testing.T) {
	if len(os.Args) > 2 && os.Args[len(os.Args)-2] == "events" {
		serve := func(mode string) error { return eventsource.Serve(context.Background(), fake{mode: mode}) }
		if os.Args[len(os.Args)-1] == "malformed" {
			serve = func(string) error { return plugin.Serve(context.Background(), malformed) }
		}
		if err := serve(os.Args[len(os.Args)-1]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	RegisterFailHandler(Fail)
	RunSpecs(t, "Event source plugins")
}

// malformed is a plugin made without this package, whose event has a time that
// is not one.
func malformed(notify plugin.Notify) jsonrpc.Handler {
	return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == plugin.MethodInitialize {
			info := fake{}.Info()
			info.Protocol = eventsource.Protocol
			return info, nil
		}
		var request eventsource.SubscribeRequest
		if err := json.Unmarshal(params, &request); err != nil {
			return nil, err
		}
		event := map[string]any{"id": "1", "time": "yesterday", "data": 1}
		if err := notify(eventsource.NotifyReceived, map[string]any{"runId": request.RunID, "event": event}); err != nil {
			return nil, err
		}
		<-ctx.Done()
		return nil, errors.Join(ctx.Err(), notify(plugin.NotifyCompleted, request.RunID))
	}
}

type fake struct{ mode string }

func (f fake) Info() eventsource.Info {
	kind := "fake"
	if f.mode == "misnamed" {
		kind = "other"
	}
	return eventsource.Info{Kind: kind, Schema: json.RawMessage(`{"type":"object"}`)}
}

// Subscribe emits the events after the cursor, each once the one before it was
// acknowledged, then stays open.
func (f fake) Subscribe(ctx context.Context, request eventsource.SubscribeRequest, emit eventsource.Emit) error {
	var after int
	if request.Cursor != "" {
		if _, err := fmt.Sscan(request.Cursor, &after); err != nil {
			return err
		}
	}
	if f.mode == "dies" {
		time.AfterFunc(200*time.Millisecond, func() { os.Exit(7) })
	}
	for i := after + 1; i <= 3; i++ {
		id := fmt.Sprint(i)
		if f.mode == "anonymous" {
			id = ""
		}
		event := eventsource.Event{ID: id, Cursor: fmt.Sprint(i), Data: json.RawMessage(`{"n":9007199254740993}`)}
		if err := emit(ctx, event); err != nil {
			return err
		}
	}
	switch f.mode {
	case "crash":
		os.Exit(7)
	case "ends":
		return nil
	case "fails":
		return errors.New("queue was deleted")
	}
	<-ctx.Done()
	return ctx.Err()
}

func open(mode string, options eventsource.Options) *eventsource.Registry {
	GinkgoHelper()
	dir := GinkgoT().TempDir()
	script := fmt.Sprintf("#!/bin/sh\necho started >> \"$0.starts\"\nexec '%s' -test.run='^TestEventSource$' events %s\n", os.Args[0], mode)
	Expect(os.WriteFile(filepath.Join(dir, "event-fake"), []byte(script), 0o700)).To(Succeed())
	options.Host, options.Binaries = "test", eventsource.Family(nil).Discover(plugin.SearchPath{Dirs: dir})
	registry := eventsource.Open(options)
	DeferCleanup(registry.Close)
	return registry
}

var _ = Describe("event source plugins", func() {
	request := eventsource.SubscribeRequest{Source: "jobs", Config: json.RawMessage(`{}`)}

	It("describes its kind", func(ctx SpecContext) {
		registry := open("good", eventsource.Options{})
		Expect(registry.Kinds()).To(Equal([]string{"fake"}))
		Expect(registry.Info(ctx, "fake")).To(HaveField("Protocol", eventsource.Protocol))
	})

	It("delivers events in order, from the cursor", func(ctx SpecContext) {
		registry := open("good", eventsource.Options{})
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		resumed := request
		resumed.Cursor = "1"
		var got []string
		err := registry.Subscribe(child, "fake", resumed, func(_ context.Context, event eventsource.Event) error {
			got = append(got, event.ID+" "+string(event.Data))
			if event.ID == "3" {
				cancel()
			}
			return nil
		})
		Expect(err).To(MatchError(context.Canceled))
		Expect(got).To(Equal([]string{`2 {"n":9007199254740993}`, `3 {"n":9007199254740993}`}))
	})

	It("sends no second event before the first is stored", func(ctx SpecContext) {
		registry := open("good", eventsource.Options{})
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		received, store := make(chan string, 3), make(chan struct{})
		go func() {
			defer GinkgoRecover()
			_ = registry.Subscribe(child, "fake", request, func(ctx context.Context, event eventsource.Event) error {
				received <- event.ID
				select {
				case <-store:
				case <-ctx.Done():
				}
				return ctx.Err()
			})
		}()
		Eventually(received, 5*time.Second).Should(Receive(Equal("1")))
		Consistently(received, 200*time.Millisecond).ShouldNot(Receive())
		close(store)
		Eventually(received).Should(Receive(Equal("2")))
	})

	It("outlives the idle and request timeouts", func(ctx SpecContext) {
		registry := open("good", eventsource.Options{Idle: 50 * time.Millisecond, Timeout: 300 * time.Millisecond})
		Expect(registry.Info(ctx, "fake")).To(HaveField("Kind", "fake"))
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- registry.Subscribe(child, "fake", request, func(context.Context, eventsource.Event) error { return nil })
		}()
		Consistently(done, time.Second).ShouldNot(Receive())
		cancel()
		Eventually(done).Should(Receive(MatchError(context.Canceled)))
	})

	It("ends with the error of an event that could not be stored", func(ctx SpecContext) {
		full := errors.New("store is full")
		err := open("good", eventsource.Options{}).Subscribe(ctx, "fake", request, func(context.Context, eventsource.Event) error { return full })
		Expect(err).To(MatchError(full))
	}, SpecTimeout(10*time.Second))

	It("stops storing an event when its plugin dies, and does not start it again to acknowledge", func(ctx SpecContext) {
		registry := open("dies", eventsource.Options{})
		err := registry.Subscribe(ctx, "fake", request, func(ctx context.Context, _ eventsource.Event) error {
			<-ctx.Done()
			return nil
		})
		Expect(err).To(MatchError(ContainSubstring("event-fake")))
		Expect(err).NotTo(MatchError(context.Canceled))
		starts, err := os.ReadFile(registry.Binaries()[0].Path + ".starts")
		Expect(err).NotTo(HaveOccurred())
		Expect(string(starts)).To(Equal("started\n"))
	}, SpecTimeout(10*time.Second))

	DescribeTable("reports as an error", func(ctx SpecContext, mode, message string) {
		err := open(mode, eventsource.Options{}).Subscribe(ctx, "fake", request, func(context.Context, eventsource.Event) error { return nil })
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("a crash", "crash", "event-fake", SpecTimeout(10*time.Second)),
		Entry("a subscription that ends by itself", "ends", "ended its subscription", SpecTimeout(10*time.Second)),
		Entry("a subscription that fails", "fails", "queue was deleted", SpecTimeout(10*time.Second)),
		Entry("an event without an id", "anonymous", "has no id", SpecTimeout(10*time.Second)),
		Entry("an event that does not decode", "malformed", "does not decode", SpecTimeout(10*time.Second)),
		Entry("a plugin whose name is not its kind", "misnamed", `adds event source "fake", and it says "other"`, SpecTimeout(10*time.Second)),
	)
})
