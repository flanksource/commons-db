package esdsl

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// instant is the moment every case below encodes, chosen so each epoch unit
// lands on a different, independently checkable number.
var instant = time.Date(2026, 4, 19, 11, 30, 15, 500_000_000, time.UTC)

var _ = Describe("EncodeTimeBound", func() {
	// A tail bounds its polls at an instant it picks itself rather than at a
	// parameter somebody supplied, so it needs the same field spelling the
	// parameter path produces — hence one encoder rather than two.
	DescribeTable("spells an instant the way the field is mapped",
		func(mapping TimeFieldMapping, format TimeFieldFormat, expected any) {
			search := Search{TimeField: "@timestamp", TimeFieldFormat: format}
			encoded, err := EncodeTimeBound(instant, search, &mapping)
			Expect(err).ToNot(HaveOccurred())
			Expect(encoded).To(Equal(expected))
		},
		Entry("date", TimeFieldMapping{Type: "date"}, TimeFieldFormat(""), "2026-04-19T11:30:15.5Z"),
		Entry("date_nanos", TimeFieldMapping{Type: "date_nanos"}, TimeFieldFormat(""), "2026-04-19T11:30:15.5Z"),
		Entry("date with epoch millis format", TimeFieldMapping{Type: "date", Format: "epoch_millis"}, TimeFieldFormat(""), int64(1776598215500)),
		Entry("date with epoch seconds format", TimeFieldMapping{Type: "date", Format: "epoch_second"}, TimeFieldFormat(""), int64(1776598215)),
		Entry("epoch seconds", TimeFieldMapping{Type: "long"}, TimeFieldFormatEpochSecond, int64(1776598215)),
		Entry("epoch millis", TimeFieldMapping{Type: "long"}, TimeFieldFormatEpochMillis, int64(1776598215500)),
		Entry("epoch micros", TimeFieldMapping{Type: "long"}, TimeFieldFormatEpochMicros, int64(1776598215500000)),
		Entry("epoch nanos", TimeFieldMapping{Type: "long"}, TimeFieldFormatEpochNanos, int64(1776598215500000000)),
	)

	It("refuses a date mapping whose only format cannot encode an RFC3339 or epoch bound", func() {
		_, err := EncodeTimeBound(instant, Search{TimeField: "@timestamp"}, &TimeFieldMapping{Type: "date", Format: "yyyy-MM-dd"})
		Expect(err).To(MatchError(ContainSubstring(`unsupported date format "yyyy-MM-dd"`)))
	})

	It("refuses a numeric field that does not say which epoch unit it stores", func() {
		_, err := EncodeTimeBound(instant, Search{TimeField: "ts"}, &TimeFieldMapping{Type: "long"})
		Expect(err).To(MatchError(ContainSubstring("requires timeFieldFormat")))
	})

	DescribeTable("encodes a date field from its mapping, whatever epoch unit the search declares",
		func(mapping TimeFieldMapping, expected any) {
			value, err := EncodeTimeBound(instant,
				Search{TimeField: "@timestamp", TimeFieldFormat: TimeFieldFormatEpochMillis}, &mapping)
			Expect(err).NotTo(HaveOccurred())
			Expect(value).To(Equal(expected))
		},
		Entry("date", TimeFieldMapping{Type: "date"}, "2026-04-19T11:30:15.5Z"),
		Entry("date_nanos", TimeFieldMapping{Type: "date_nanos"}, "2026-04-19T11:30:15.5Z"),
		Entry("date stored as epoch seconds", TimeFieldMapping{Type: "date", Format: "epoch_second"}, int64(1776598215)),
	)

	It("refuses a field whose mapping cannot hold an instant at all", func() {
		_, err := EncodeTimeBound(instant, Search{TimeField: "@timestamp"}, &TimeFieldMapping{Type: "keyword"})
		Expect(err).To(MatchError(ContainSubstring("incompatible OpenSearch mapping type")))
	})

	// The overflow guard is the reason the epoch path validates rather than
	// casting: a bound silently truncated to fit the field would filter on an
	// instant nobody chose.
	It("refuses an epoch value the mapped width cannot hold", func() {
		_, err := EncodeTimeBound(instant,
			Search{TimeField: "ts", TimeFieldFormat: TimeFieldFormatEpochMillis},
			&TimeFieldMapping{Type: "integer"})
		Expect(err).To(MatchError(ContainSubstring("overflows integer")))
	})

	It("refuses to encode against a field whose mapping was never resolved", func() {
		_, err := EncodeTimeBound(instant, Search{TimeField: "@timestamp"}, nil)
		Expect(err).To(MatchError(ContainSubstring("no resolved mapping")))
	})
})

var _ = Describe("EncodeTimeEdge", func() {
	const (
		// 2026-11-22T00:00:00Z and 2026-11-24T00:00:00Z in epoch milliseconds.
		nov22 = int64(1795305600000)
		nov24 = int64(1795478400000)
	)
	epochMillisDate := TimeFieldMapping{Type: "date", Format: "epoch_millis"}
	defaultDate := TimeFieldMapping{Type: "date"}

	// A date-only edge names a whole day, so an inclusive upper edge reaches the
	// end of it and an exclusive lower edge starts after it.
	DescribeTable("encodes one edge of a time range against the field's mapping",
		func(mapping TimeFieldMapping, edge TimeEdge, expected any, inclusive bool) {
			encoded, gotInclusive, err := EncodeTimeEdge(edge, Search{TimeField: "startTimeMillis"}, &mapping)
			Expect(err).ToNot(HaveOccurred())
			Expect([]any{encoded, gotInclusive}).To(Equal([]any{expected, inclusive}))
		},
		Entry("an inclusive date-only lower edge on an epoch_millis date",
			epochMillisDate, TimeEdge{Value: "2026-11-22", Inclusive: true}, nov22, true),
		Entry("an inclusive date-only upper edge becomes the exclusive start of the next day",
			epochMillisDate, TimeEdge{Value: "2026-11-23", Upper: true, Inclusive: true}, nov24, false),
		Entry("an exclusive date-only lower edge becomes the inclusive start of the next day",
			epochMillisDate, TimeEdge{Value: "2026-11-21"}, nov22, true),
		Entry("an exclusive date-only upper edge stays at the start of its day",
			epochMillisDate, TimeEdge{Value: "2026-11-24", Upper: true}, nov24, false),
		Entry("an instant on an epoch_millis date",
			epochMillisDate, TimeEdge{Value: "2026-11-22T00:00:00Z", Upper: true, Inclusive: true}, nov22, true),
		Entry("an instant on a default-format date is spelled RFC3339",
			defaultDate, TimeEdge{Value: "2026-11-22T10:15:00+02:00", Inclusive: true}, "2026-11-22T08:15:00Z", true),
		Entry("date math on a date field is left for OpenSearch",
			epochMillisDate, TimeEdge{Value: "now-15m", Inclusive: true}, "now-15m", true),
	)

	It("refuses a value that is neither a date nor date math", func() {
		_, _, err := EncodeTimeEdge(TimeEdge{Value: "yesterday", Inclusive: true}, Search{TimeField: "startTimeMillis"}, &epochMillisDate)
		Expect(err).To(MatchError(ContainSubstring(`timeField "startTimeMillis"`)))
	})
})
