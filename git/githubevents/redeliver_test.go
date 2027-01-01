package githubevents_test

import (
	"context"
	"errors"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/git/githubevents"
)

type fakeDeliveries struct {
	attempts []git.GitHubDelivery
	since    []time.Time
	asked    []int64
	refuse   int64
}

func (f *fakeDeliveries) List(_ context.Context, since time.Time) ([]git.GitHubDelivery, error) {
	f.since = append(f.since, since)
	return f.attempts, nil
}

func (f *fakeDeliveries) Redeliver(_ context.Context, id int64) error {
	if id == f.refuse {
		return errors.New("500")
	}
	f.asked = append(f.asked, id)
	return nil
}

var _ = Describe("redelivery", func() {
	attempt := func(id int64, guid string, minute, status int) git.GitHubDelivery {
		return git.GitHubDelivery{ID: id, GUID: guid, DeliveredAt: start.Add(time.Duration(minute) * time.Minute), StatusCode: status}
	}
	It("asks again once for each event no attempt delivered", func(ctx SpecContext) {
		deliveries := &fakeDeliveries{attempts: []git.GitHubDelivery{
			attempt(4, "failed", 4, 503), attempt(3, "delivered", 3, 202), attempt(2, "delivered", 2, 503), attempt(1, "failed", 1, 0)}}
		now := start
		sweep := githubevents.Redelivery{Deliveries: deliveries, Now: func() time.Time { return now }}
		Expect(sweep.Sweep(ctx)).To(Equal(1))
		Expect(deliveries.asked).To(Equal([]int64{4}))

		now = start.Add(5 * time.Minute)
		_, err := sweep.Sweep(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(deliveries.since).To(Equal([]time.Time{start.Add(-72 * time.Hour), start.Add(-10 * time.Minute)}))
	})

	It("looks as far back again after a request failed", func(ctx SpecContext) {
		deliveries := &fakeDeliveries{attempts: []git.GitHubDelivery{attempt(1, "failed", 1, 503)}, refuse: 1}
		sweep := githubevents.Redelivery{Deliveries: deliveries, Now: func() time.Time { return start }}
		_, err := sweep.Sweep(ctx)
		Expect(err).To(MatchError(ContainSubstring("failed")))
		_, err = sweep.Sweep(ctx)
		Expect(err).To(HaveOccurred())
		Expect(deliveries.since[1]).To(Equal(deliveries.since[0]))
	})
})
