package context

import (
	"errors"

	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = ginkgo.Describe("1Password reader", func() {
	const reference = "op://prod/postgres/password"

	ginkgo.BeforeEach(func() {
		envCache.Flush()
		ginkgo.GinkgoT().Setenv("OP_SERVICE_ACCOUNT_TOKEN", "a-token")
		previousRead, previousCommand := opReadFunc, onePasswordCommandFunc
		opReadFunc = func(Context, string, string) (string, error) { return "from the service account", nil }
		onePasswordCommandFunc = func(Context, string, ...string) ([]byte, error) { return nil, errors.New("ran op") }
		ginkgo.DeferCleanup(func() {
			opReadFunc, onePasswordCommandFunc = previousRead, previousCommand
			envCache.Flush()
		})
	})
	answering := func(value string) OnePasswordReader {
		return func(Context, string) (string, error) { return value, nil }
	}

	ginkgo.It("answers for its own context, and shares no cache with another or a service account", func() {
		first, second := New().WithOnePasswordReader(answering("first")), New().WithOnePasswordReader(answering("second"))
		for ctx, want := range map[*Context]string{&first: "first", &second: "second"} {
			Expect(GetEnvStringFromCache(*ctx, reference, "")).To(Equal(want))
			Expect(GetEnvStringFromCache(ctx.Wrap(ctx), reference, "")).To(Equal(want), "a wrapped context keeps it")
			Expect(ctx.Wrap(ctx).ConnectionCacheScope()).To(Equal(ctx.ConnectionCacheScope()))
		}
		Expect(first.ConnectionCacheScope()).NotTo(Equal(second.ConnectionCacheScope()))
		Expect(GetEnvStringFromCache(New(), reference, "")).To(Equal("from the service account"))
	})

	ginkgo.It("falls back to no other identity when it fails", func() {
		ctx := New().WithOnePasswordReader(func(Context, string) (string, error) { return "", errors.New("vault is down") })
		_, err := GetEnvStringFromCache(ctx, reference, "")
		Expect(err).To(MatchError("vault is down"))
		_, err = ListOnePasswordVaults(ctx)
		Expect(err).To(MatchError(ContainSubstring("cannot list vaults")))
	})

	ginkgo.It("is given only references that were checked", func() {
		asked := false
		ctx := New().WithOnePasswordReader(func(Context, string) (string, error) { asked = true; return "", nil })
		_, err := GetOnePasswordValueFromCache(ctx, "op://vault/item/field\n--format=json")
		Expect(err).To(MatchError(ContainSubstring("invalid 1password reference")))
		Expect(asked).To(BeFalse())
	})
})
