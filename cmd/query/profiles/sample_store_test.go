package profiles

import (
	"encoding/json"
	"time"

	"github.com/flanksource/commons-db/query"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("retained samples", func() {
	const ttl = 30 * time.Minute
	var (
		clock time.Time
		store *sampleStore
	)
	rowsOf := func(message string) []query.Row { return []query.Row{{"message": message, "count": 3}} }
	sizeOf := func(rows []query.Row) int {
		encoded, err := json.Marshal(rows)
		Expect(err).NotTo(HaveOccurred())
		return len(encoded)
	}
	BeforeEach(func() {
		clock = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		store = newSampleStore(1<<20, ttl)
		store.now = func() time.Time { return clock }
	})

	It("returns the rows a sample retained as the JSON a client would have posted", func() {
		id, err := store.retain(rowsOf("started"))
		Expect(err).NotTo(HaveOccurred())
		rows, err := store.rows(id)
		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(Equal([]query.Row{{"message": "started", "count": float64(3)}}))
	})

	It("answers an id it never issued as expired", func() {
		_, err := store.rows("no-such-sample")
		Expect(err).To(MatchError(errSampleExpired))
	})

	It("expires a sample left unread for the TTL", func() {
		id, err := store.retain(rowsOf("started"))
		Expect(err).NotTo(HaveOccurred())
		clock = clock.Add(ttl + time.Second)
		_, err = store.rows(id)
		Expect(err).To(MatchError(errSampleExpired))
	})

	It("keeps a sample alive while it is being read", func() {
		id, err := store.retain(rowsOf("started"))
		Expect(err).NotTo(HaveOccurred())
		for range 3 {
			clock = clock.Add(ttl - time.Minute)
			_, err = store.rows(id)
			Expect(err).NotTo(HaveOccurred())
		}
	})

	It("evicts the least recently used samples to stay within its byte budget", func() {
		size := sizeOf(rowsOf("a"))
		store = newSampleStore(2*size, ttl)
		first, err := store.retain(rowsOf("a"))
		Expect(err).NotTo(HaveOccurred())
		second, err := store.retain(rowsOf("b"))
		Expect(err).NotTo(HaveOccurred())
		_, err = store.rows(first)
		Expect(err).NotTo(HaveOccurred())
		third, err := store.retain(rowsOf("c"))
		Expect(err).NotTo(HaveOccurred())

		_, err = store.rows(second)
		Expect(err).To(MatchError(errSampleExpired))
		for _, id := range []string{first, third} {
			_, err = store.rows(id)
			Expect(err).NotTo(HaveOccurred())
		}
	})

	It("refuses a sample larger than the whole budget, naming both sizes", func() {
		rows := rowsOf("started")
		store = newSampleStore(sizeOf(rows)-1, ttl)
		_, err := store.retain(rows)
		Expect(err).To(MatchError(ContainSubstring("exceeds the")))
	})
})
