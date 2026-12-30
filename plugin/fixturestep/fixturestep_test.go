package fixturestep_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/plugin"
	"github.com/flanksource/commons-db/plugin/fixturestep"
)

func TestFixtureStep(t *testing.T) {
	if len(os.Args) > 2 && os.Args[len(os.Args)-2] == "fixture" {
		if err := fixturestep.Serve(context.Background(), fake{mode: os.Args[len(os.Args)-1]}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	RegisterFailHandler(Fail)
	RunSpecs(t, "Fixture step plugins")
}

type fake struct{ mode string }

// numbers are outputs whose whole numbers a float64 would round.
func numbers() map[string]any {
	return map[string]any{"id": int64(9007199254740993), "nested": map[string]any{"at": []any{int64(1767084560123456789), 1.5}}}
}

func (f fake) Info() fixturestep.Info {
	info := fixturestep.Info{Kind: "fake", Label: "Fake", Schema: json.RawMessage(`{"type":"object"}`), Connections: []fixturestep.ConnectionKey{{Key: "connection"}}}
	if f.mode == "misnamed" {
		info.Kind = "other"
	}
	return info
}

func (f fake) Execute(ctx context.Context, request fixturestep.ExecuteRequest, run fixturestep.Run) (fixturestep.Outcome, error) {
	switch f.mode {
	case "stubborn", "cooperative":
		if err := run.Log(fmt.Sprint(os.Getpid())); err != nil {
			return fixturestep.Outcome{}, err
		}
		if f.mode == "cooperative" {
			<-ctx.Done()
			return fixturestep.Outcome{}, ctx.Err()
		}
		time.Sleep(time.Minute)
	case "crash":
		os.Exit(7)
	case "slow":
		<-ctx.Done()
		return fixturestep.Outcome{}, ctx.Err()
	case "numbers":
		return fixturestep.Outcome{Status: fixturestep.StatusPassed, Outputs: numbers()}, nil
	case "statusless":
		return fixturestep.Outcome{}, nil
	case "failing":
		return fixturestep.Outcome{Status: fixturestep.StatusFailed, Message: "1 of 2 failed"}, nil
	}
	for i := range 3 {
		if err := run.Log(fmt.Sprintf("%s line %d", request.Step, i)); err != nil {
			return fixturestep.Outcome{}, err
		}
	}
	if err := run.Progress(fixturestep.Progress{Done: 1, Total: 2}); err != nil {
		return fixturestep.Outcome{}, err
	}
	var config map[string]any
	if err := json.Unmarshal(request.Config, &config); err != nil {
		return fixturestep.Outcome{}, err
	}
	return fixturestep.Outcome{Status: fixturestep.StatusPassed, Outputs: config, Handle: json.RawMessage(`{"at":1}`),
		Findings: []fixturestep.Finding{{Severity: fixturestep.SeverityWarning, Message: "stale"}}}, nil
}

func (f fake) Observe(_ context.Context, request fixturestep.ObserveRequest) (fixturestep.Observation, error) {
	if f.mode == "stubborn" || f.mode == "cooperative" {
		return fixturestep.Observation{Outputs: map[string]any{"pid": fmt.Sprint(os.Getpid())}}, nil
	}
	if f.mode == "numbers" {
		return fixturestep.Observation{Outputs: numbers()}, nil
	}
	return fixturestep.Observation{Outputs: map[string]any{"handle": string(request.Handle)}}, nil
}

func open(mode string) *fixturestep.Registry {
	GinkgoHelper()
	dir := GinkgoT().TempDir()
	script := fmt.Sprintf("#!/bin/sh\nexec '%s' -test.run='^TestFixtureStep$' fixture %s\n", os.Args[0], mode)
	Expect(os.WriteFile(filepath.Join(dir, "fixture-fake"), []byte(script), 0o700)).To(Succeed())
	registry := fixturestep.Open(fixturestep.Options{Host: "test", Binaries: fixturestep.Family(nil).Discover(plugin.SearchPath{Dirs: dir})})
	DeferCleanup(registry.Close)
	return registry
}

var _ = Describe("fixture step plugins", func() {
	request := func(name string) fixturestep.ExecuteRequest {
		return fixturestep.ExecuteRequest{Step: name, Config: json.RawMessage(`{"name":"` + name + `"}`)}
	}

	It("describes its kind", func(ctx SpecContext) {
		registry := open("good")
		Expect(registry.Kinds()).To(Equal([]string{"fake"}))
		info, err := registry.Info(ctx, "fake")
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Observes).To(BeTrue())
		Expect(info.Connections).To(Equal([]fixturestep.ConnectionKey{{Key: "connection"}}))
	})

	It("gives each of two steps running together its own log, before its outcome", func(ctx SpecContext) {
		registry := open("good")
		type result struct {
			outcome fixturestep.Outcome
			logs    []string
			done    int
			err     error
		}
		results := make(chan result, 2)
		for _, name := range []string{"one", "two"} {
			go func() {
				var got result
				got.outcome, got.err = registry.Execute(ctx, "fake", request(name), fixturestep.Events{
					Log:      func(log fixturestep.Log) { got.logs = append(got.logs, log.Text) },
					Progress: func(progress fixturestep.Progress) { got.done = progress.Done },
				})
				results <- got
			}()
		}
		for range 2 {
			got := <-results
			Expect(got.err).NotTo(HaveOccurred())
			name := got.outcome.Outputs["name"].(string)
			Expect(got.logs).To(Equal([]string{name + " line 0", name + " line 1", name + " line 2"}))
			Expect(got.done).To(Equal(1))
			Expect(got.outcome.Findings).To(HaveLen(1))
		}
	})

	It("observes from the outcome's handle", func(ctx SpecContext) {
		registry := open("good")
		outcome, err := registry.Execute(ctx, "fake", request("one"), fixturestep.Events{})
		Expect(err).NotTo(HaveOccurred())
		observation, err := registry.Observe(ctx, "fake", outcome.Handle)
		Expect(err).NotTo(HaveOccurred())
		Expect(observation.Outputs).To(BeEquivalentTo(map[string]any{"handle": `{"at":1}`}))
	})

	It("keeps whole numbers past 2^53 in what a step and an observation answer", func(ctx SpecContext) {
		registry := open("numbers")
		outcome, err := registry.Execute(ctx, "fake", request("one"), fixturestep.Events{})
		Expect(err).NotTo(HaveOccurred())
		Expect(outcome.Outputs).To(BeEquivalentTo(numbers()))
		observation, err := registry.Observe(ctx, "fake", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(observation.Outputs).To(BeEquivalentTo(numbers()))
	})

	It("answers a failed step, which is not an error", func(ctx SpecContext) {
		outcome, err := open("failing").Execute(ctx, "fake", request("one"), fixturestep.Events{})
		Expect(err).NotTo(HaveOccurred())
		Expect(outcome).To(Equal(fixturestep.Outcome{Status: fixturestep.StatusFailed, Message: "1 of 2 failed"}))
	})

	It("cancels a step its caller gave up on, and runs the next", func(ctx SpecContext) {
		registry := open("slow")
		Expect(registry.Info(ctx, "fake")).To(HaveField("Kind", "fake"))
		short, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		_, err := registry.Execute(short, "fake", request("one"), fixturestep.Events{})
		Expect(err).To(MatchError(context.DeadlineExceeded))
		Expect(registry.Observe(ctx, "fake", json.RawMessage(`1`))).To(HaveField("Outputs", HaveKeyWithValue("handle", "1")))
	})

	DescribeTable("after cancellation", func(ctx SpecContext, mode, runID string) {
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		started := make(chan json.RawMessage, 1)
		client := plugin.NewClient(plugin.ClientOptions{
			Binary: open(mode).Binaries()[0], Protocol: fixturestep.Protocol, Grace: 300 * time.Millisecond,
			OnNotification: func(method string, params json.RawMessage) {
				if method == fixturestep.NotifyLog {
					started <- params
					cancel()
				}
			},
		})
		DeferCleanup(client.Close)
		req := request("one")
		req.RunID = runID
		Expect(client.Call(child, fixturestep.MethodExecute, req, nil)).To(MatchError(context.Canceled))
		var log fixturestep.Log
		Expect(json.Unmarshal(<-started, &log)).To(Succeed())
		pid := func() (any, error) {
			var observation fixturestep.Observation
			err := client.Call(ctx, fixturestep.MethodObserve, fixturestep.ObserveRequest{RunID: "probe"}, &observation)
			return observation.Outputs["pid"], err
		}
		if mode == "cooperative" {
			Consistently(pid, 600*time.Millisecond).Should(Equal(log.Text))
		} else {
			// A probe the old child already holds ends only when it is killed, 5s after it is told to stop.
			Eventually(pid, 8*time.Second).Should(And(Not(BeNil()), Not(Equal(log.Text))))
		}
	},
		Entry("replaces a child that ignores cancellation after the grace period", "stubborn", "one", SpecTimeout(12*time.Second)),
		Entry("keeps a child that acknowledges completion", "cooperative", "one", SpecTimeout(12*time.Second)),
		Entry("keeps a child for requests without a completion ID", "cooperative", "", SpecTimeout(12*time.Second)),
	)

	It("waits for an active callback on cancellation", func(ctx SpecContext) {
		registry := open("good")
		child, cancel := context.WithCancel(ctx)
		defer cancel()
		blocked, release := make(chan struct{}), make(chan struct{})
		done := make(chan error, 1)
		go func() {
			_, err := registry.Execute(child, "fake", request("one"), fixturestep.Events{Log: func(log fixturestep.Log) {
				if log.Text == "one line 0" {
					cancel()
					close(blocked)
					<-release
				}
			}})
			done <- err
		}()
		Eventually(blocked, 3*time.Second).Should(BeClosed())
		func() {
			defer close(release)
			Consistently(done, 100*time.Millisecond).ShouldNot(Receive())
		}()
		Eventually(done).Should(Receive(MatchError(context.Canceled)))
	})

	It("does not wait for a plugin that never says what it is", func(ctx SpecContext) {
		path := filepath.Join(GinkgoT().TempDir(), "fixture-fake")
		Expect(os.WriteFile(path, []byte("#!/bin/sh\nread asked\nread never\n"), 0o700)).To(Succeed())
		registry := fixturestep.Open(fixturestep.Options{Start: 200 * time.Millisecond, Binaries: []plugin.Binary{{Type: "fake", Path: path}}})
		DeferCleanup(registry.Close)
		_, err := registry.Execute(ctx, "fake", request("one"), fixturestep.Events{})
		Expect(err).To(MatchError(ContainSubstring("deadline exceeded")))
		_, err = registry.Observe(ctx, "fake", nil)
		Expect(err).To(MatchError(ContainSubstring("deadline exceeded")))
	}, SpecTimeout(10*time.Second))

	DescribeTable("requires a schema that is an object", func(schema string, valid bool) {
		err := fixturestep.Info{Kind: "fake", Schema: json.RawMessage(schema)}.Validate()
		Expect(err == nil).To(Equal(valid))
	},
		Entry("empty", `{}`, true),
		Entry("null", `null`, false),
		Entry("a list", `[]`, false),
	)

	DescribeTable("reports as an error", func(ctx SpecContext, mode, message string) {
		_, err := open(mode).Execute(ctx, "fake", request("one"), fixturestep.Events{})
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("a crash", "crash", "fixture-fake"),
		Entry("an outcome without a status", "statusless", `status "" is neither`),
		Entry("a plugin whose name is not its kind", "misnamed", `adds fixture step "fake", and it says "other"`),
	)
})
