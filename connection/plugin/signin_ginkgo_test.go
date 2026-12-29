package plugin_test

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/connection/plugin"
	"github.com/flanksource/commons-db/connection/plugin/plugintest"
)

func (f full) SignInStatus(ctx context.Context, reference plugin.Reference) (plugin.SignInStatus, error) {
	if f.mode == "vague" {
		return plugin.SignInStatus{State: "perhaps"}, nil
	}
	if _, err := f.Describe(ctx, reference); err != nil {
		return plugin.SignInStatus{}, err
	}
	if reference.Name == "malawi" {
		return plugin.SignInStatus{State: plugin.SignInRequired, Message: "the session has expired", Command: "fake login"}, nil
	}
	return plugin.SignInStatus{State: plugin.SignedIn, User: "ada"}, nil
}

func (f full) StartSignIn(context.Context, plugin.Reference) (plugin.SignIn, error) {
	started := plugin.SignIn{ID: "s1", URL: "https://login.example.com/authorize", ExpiresAt: time.Unix(1_800_000_000, 0).UTC()}
	switch f.mode {
	case "script":
		started.URL = "javascript:alert(1)"
	case "cleartext":
		started.URL = "http://login.example.com/authorize"
	case "loopback":
		started.URL = "http://127.0.0.1:8080/authorize"
	case "nameless":
		started.ID = ""
	}
	return started, nil
}

func (full) PollSignIn(_ context.Context, _ plugin.Reference, id string) (plugin.SignInStatus, error) {
	if id != "s1" {
		return plugin.SignInStatus{}, plugin.Refuse(plugin.ReasonNotFound, "there is no sign-in %q", id)
	}
	return plugin.SignInStatus{State: plugin.SignInPending}, nil
}

var _ = Describe("signing in", func() {
	kenya := plugin.Reference{Type: "fake", Name: "kenya"}
	malawi := plugin.Reference{Type: "fake", Name: "malawi"}

	It("says whether the login works, starts a new one, and follows it", func(ctx SpecContext) {
		registry := open("full")
		Expect(registry.SignInStatus(ctx, kenya)).To(Equal(plugin.SignInStatus{State: plugin.SignedIn, User: "ada"}))
		Expect(registry.SignInStatus(ctx, malawi)).To(Equal(plugin.SignInStatus{State: plugin.SignInRequired, Message: "the session has expired", Command: "fake login"}))
		Expect(registry.StartSignIn(ctx, malawi)).To(Equal(plugin.SignIn{ID: "s1", URL: "https://login.example.com/authorize", ExpiresAt: time.Unix(1_800_000_000, 0).UTC()}))
		Expect(registry.PollSignIn(ctx, malawi, "s1")).To(Equal(plugin.SignInStatus{State: plugin.SignInPending}))
		_, err := registry.PollSignIn(ctx, malawi, "s2")
		Expect(plugin.ReasonOf(err)).To(Equal(plugin.ReasonNotFound))
	})

	It("is unsupported by a plugin that does not declare it", func(ctx SpecContext) {
		registry := open("plain")
		_, status := registry.SignInStatus(ctx, kenya)
		_, start := registry.StartSignIn(ctx, kenya)
		_, poll := registry.PollSignIn(ctx, kenya, "s1")
		for _, err := range []error{status, start, poll} {
			Expect(plugin.ReasonOf(err)).To(Equal(plugin.ReasonUnsupported))
		}
	})

	DescribeTable("refuses to send a person somewhere unsafe", func(ctx SpecContext, mode string) {
		_, err := open(mode).StartSignIn(ctx, kenya)
		Expect(err).To(MatchError(ContainSubstring("the sign-in")))
	}, Entry("a script", "script"), Entry("cleartext to another machine", "cleartext"), Entry("one that cannot be followed", "nameless"))

	It("allows http on this machine", func(ctx SpecContext) {
		Expect(open("loopback").StartSignIn(ctx, kenya)).To(HaveField("URL", "http://127.0.0.1:8080/authorize"))
	})

	It("refuses a state it does not know, which the checker reports", func(ctx SpecContext) {
		_, err := open("vague").SignInStatus(ctx, kenya)
		Expect(err).To(MatchError(ContainSubstring(`"perhaps"`)))
		setenv("FAKE_RELEASED", GinkgoT().TempDir()+"/released")
		Expect(plugintest.Check(ctx, plugintest.Options{Binary: plugin.Binary{Type: "fake", Path: install("fake", "vague")}})).To(MatchError(ContainSubstring("sign-in status of entry 0")))
	})
})

var _ = Describe("an entry's URL", func() {
	It("is shown in a list, and may not hold a credential", func() {
		listed := plugin.Entry{Ref: "connection://fake/kenya", Name: "kenya", Type: "fake", URL: "https://kenya.example.com/api"}
		Expect(listed.Model()).To(HaveField("URL", "https://kenya.example.com/api"))
		listed.URL = "https://ada:hunter2@kenya.example.com"
		_, err := listed.Model()
		Expect(err).To(MatchError(And(ContainSubstring("credential"), Not(ContainSubstring("hunter2")))))
	})
})
