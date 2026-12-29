package query

import "time"

type QueryNotice struct {
	Severity string `json:"severity"`
	Message  string `json:"message"`
}
type MetricSource struct {
	Statistics []string  `json:"statistics,omitempty"`
	Expression string    `json:"expression"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	Step       string    `json:"step"`
	Samples    int       `json:"samples"`
}
type MetricMetadata struct {
	Sources []MetricSource `json:"sources,omitempty"`
	Notices []QueryNotice  `json:"notices,omitempty"`
	// ProfileWarnings are those of the profiles the statement read. They go on
	// its first Page, and are not notices about the metrics themselves.
	ProfileWarnings  []Warning `json:"-" yaml:"-"`
	ProfileTruncated bool      `json:"-" yaml:"-"`
}

// TakeProfileWarnings answers the ProfileWarnings once.
func (m *MetricMetadata) TakeProfileWarnings() []Warning {
	if m == nil {
		return nil
	}
	warnings := m.ProfileWarnings
	m.ProfileWarnings = nil
	return warnings
}
