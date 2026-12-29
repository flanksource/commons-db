package query

// Warning is something a source's rows leave out or could not answer, such as a
// row it could not name. The rows are otherwise complete: a read that stopped
// short is Truncated.
type Warning struct {
	Source  string `json:"source" yaml:"source"`
	Message string `json:"message" yaml:"message"`
	Count   int    `json:"count,omitempty" yaml:"count,omitempty"`
}
