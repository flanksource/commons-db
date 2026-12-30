// Package fixturestep adds kinds of fixture step from executables. An
// executable named fixture-<kind>, found in FIXTURE_PLUGINS_DIR or on $PATH,
// runs the steps of that kind by speaking flanksource.fixturesteps/v1 (see
// package plugin for the transport).
//
// A host opens a Registry over what Discover finds. A program serves the
// protocol by passing a Kind to Serve. The host does everything a step of any
// kind has: templates, conditions, retries, timeouts, connections and reports.
package fixturestep

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/flanksource/commons-db/plugin"
)

// Protocol is the version this package speaks.
const Protocol = "flanksource.fixturesteps/v1"

// The host's requests.
const (
	// MethodExecute runs a step once: ExecuteRequest → Outcome.
	MethodExecute = "step/execute"
	// MethodObserve reads the state an executed step waits on: ObserveRequest →
	// Observation. Only a kind whose Info says Observes answers it.
	MethodObserve = "step/observe"
)

// What a plugin notifies the host of while a request runs.
const (
	NotifyLog      = "step/log"
	NotifyProgress = "step/progress"
)

// DirVariable lists the directories searched before $PATH.
const DirVariable = "FIXTURE_PLUGINS_DIR"

const prefix = "fixture-"

// Family is the fixture-<kind> executables. problem is why a plugin may not add
// a kind, such as a built-in of that name; "" when it may.
func Family(problem func(kind string) string) plugin.Family {
	return plugin.Family{Prefix: prefix, DirVariable: DirVariable, Problem: problem}
}

// Info is what a plugin says of the kind it adds.
type Info struct {
	Protocol string `json:"protocol"`
	// Version is the plugin's own.
	Version string `json:"version,omitempty"`
	Kind    string `json:"kind"`
	Label   string `json:"label,omitempty"`
	Icon    string `json:"icon,omitempty"`
	// Schema is the JSON schema of the step's config: its keys besides those
	// every kind has.
	Schema json.RawMessage `json:"schema"`
	// RawKeys are the config keys the host leaves as written, for the plugin to
	// evaluate; it renders the templates in the others.
	RawKeys []string `json:"rawKeys,omitempty"`
	// Connections are the config keys that name a connection.
	Connections []ConnectionKey `json:"connections,omitempty"`
	// Observes reports that a step can be waited on.
	Observes bool `json:"observes,omitempty"`
}

// ConnectionKey is a config key that names a connection.
type ConnectionKey struct {
	Key string `json:"key"`
	// Credentials asks for the connection resolved. Without it the host gives
	// its reference, name and type, and no secret.
	Credentials bool `json:"credentials,omitempty"`
}

type Connection struct {
	// Reference is the connection:// it was named by; "" for one written inline.
	Reference  string            `json:"reference,omitempty"`
	Name       string            `json:"name,omitempty"`
	Type       string            `json:"type,omitempty"`
	URL        string            `json:"url,omitempty"`
	Username   string            `json:"username,omitempty"`
	Password   string            `json:"password,omitempty"`
	Properties map[string]string `json:"properties,omitempty"`
}

type ExecuteRequest struct {
	// RunID is the host's own for this request; each notification repeats it.
	RunID string `json:"runId"`
	// Step names the step, for messages.
	Step   string          `json:"step"`
	Config json.RawMessage `json:"config"`
	// FixtureDir is where the fixture is, which its relative paths are from.
	FixtureDir string `json:"fixtureDir"`
	// WorkDir is where the fixture runs, and TmpDir a directory of its own.
	WorkDir string `json:"workDir"`
	TmpDir  string `json:"tmpDir,omitempty"`
	// Connections are those the Info's keys name, by key.
	Connections map[string]Connection `json:"connections,omitempty"`
}

// Status is how a step ended. A step that could not run is an error instead.
type Status string

const (
	StatusPassed Status = "passed"
	StatusFailed Status = "failed"
)

type Outcome struct {
	Status Status `json:"status"`
	// Message is why it failed, or what it did, on one line.
	Message string `json:"message,omitempty"`
	// Outputs are what later steps and the step's own conditions read.
	Outputs Outputs `json:"outputs,omitempty"`
	// Findings are reported on the step. They do not set its Status.
	Findings []Finding `json:"findings,omitempty"`
	// View is a clicky document showing the result.
	View json.RawMessage `json:"view,omitempty"`
	// Handle is given back to each observation.
	Handle json.RawMessage `json:"handle,omitempty"`
}

type Severity string

const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
	SeverityInfo    Severity = "info"
)

type Finding struct {
	Severity Severity `json:"severity"`
	Rule     string   `json:"rule,omitempty"`
	Message  string   `json:"message"`
	File     string   `json:"file,omitempty"`
	Line     int      `json:"line,omitempty"`
}

type ObserveRequest struct {
	RunID  string          `json:"runId"`
	Handle json.RawMessage `json:"handle,omitempty"`
}

type Observation struct {
	Outputs Outputs `json:"outputs"`
}

// Outputs decode a whole number as an int64, so that an id past 2^53 is kept.
type Outputs map[string]any

func (o *Outputs) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var outputs map[string]any
	if err := decoder.Decode(&outputs); err != nil {
		return err
	}
	for name, value := range outputs {
		outputs[name] = plugin.Numbers(value)
	}
	*o = outputs
	return nil
}

// Log is output of the running step.
type Log struct {
	RunID string `json:"runId"`
	Text  string `json:"text"`
	// Stderr reports that it is not the step's ordinary output.
	Stderr bool `json:"stderr,omitempty"`
}

// Progress is how far the running step is.
type Progress struct {
	RunID   string `json:"runId"`
	Message string `json:"message,omitempty"`
	Done    int    `json:"done,omitempty"`
	Total   int    `json:"total,omitempty"`
}

// Validate is what is wrong with the declaration.
func (i Info) Validate() error {
	var schema map[string]any
	if err := json.Unmarshal(i.Schema, &schema); err != nil {
		return fmt.Errorf("fixture step %s: its schema is not a JSON object: %w", i.Kind, err)
	}
	if schema == nil {
		return fmt.Errorf("fixture step %s: its schema is null, not a JSON object", i.Kind)
	}
	return nil
}

func (r ExecuteRequest) CompletionID() string { return r.RunID }
func (r ObserveRequest) CompletionID() string { return r.RunID }

// Validate is what is wrong with the outcome.
func (o Outcome) Validate() error {
	if o.Status != StatusPassed && o.Status != StatusFailed {
		return fmt.Errorf("status %q is neither %s nor %s", o.Status, StatusPassed, StatusFailed)
	}
	if o.Status == StatusFailed && o.Message == "" {
		return fmt.Errorf("a failed step has no message")
	}
	for _, finding := range o.Findings {
		if !slices.Contains([]Severity{SeverityError, SeverityWarning, SeverityInfo}, finding.Severity) {
			return fmt.Errorf("finding %q has the unknown severity %q", finding.Message, finding.Severity)
		}
	}
	return nil
}
