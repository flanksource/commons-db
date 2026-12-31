// Package eventsource adds sources of events from executables. An executable
// named event-<kind>, found in EVENT_PLUGINS_DIR or on $PATH, emits the events
// of that kind by speaking flanksource.events/v1 (see package plugin for the
// transport).
//
// A host opens a Registry over what Discover finds. A program serves the
// protocol by passing a Source to Serve. A plugin only emits: the host stores
// events, drops those it has, and buffers, batches and acts on them.
package eventsource

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/commons-db/plugin"
	"github.com/flanksource/commons-db/plugin/fixturestep"
)

// Protocol is the version this package speaks.
const Protocol = "flanksource.events/v1"

// The host's requests.
const (
	// MethodSubscribe emits events until the host cancels it: SubscribeRequest →
	// an error, since a subscription does not end by itself.
	MethodSubscribe = "event/subscribe"
	// MethodAck says that the host has stored an event: AckRequest → {}. A
	// subscription sends its next event only after it.
	MethodAck = "event/ack"
)

// NotifyReceived gives the host an event: Received.
const NotifyReceived = "event/received"

// DirVariable lists the directories searched before $PATH.
const DirVariable = "EVENT_PLUGINS_DIR"

const prefix = "event-"

// Family is the event-<kind> executables. problem is why a plugin may not add a
// kind, such as a built-in of that name; "" when it may.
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
	// Schema is the JSON schema of the source's config: its keys besides those
	// every kind has.
	Schema json.RawMessage `json:"schema"`
	// Connections are the config keys that name a connection.
	Connections []fixturestep.ConnectionKey `json:"connections,omitempty"`
}

// Validate is what is wrong with the declaration.
func (i Info) Validate() error {
	var schema map[string]any
	if err := json.Unmarshal(i.Schema, &schema); err != nil {
		return fmt.Errorf("event source %s: its schema is not a JSON object: %w", i.Kind, err)
	}
	if schema == nil {
		return fmt.Errorf("event source %s: its schema is null, not a JSON object", i.Kind)
	}
	return nil
}

type SubscribeRequest struct {
	// RunID is the host's own for this subscription; each event repeats it.
	RunID string `json:"runId"`
	// Source names the subscription, for messages.
	Source string          `json:"source"`
	Config json.RawMessage `json:"config"`
	// Cursor is that of the last event the host stored; "" when it has none.
	Cursor string `json:"cursor,omitempty"`
	// Connections are those the Info's keys name, by key.
	Connections map[string]fixturestep.Connection `json:"connections,omitempty"`
}

func (r SubscribeRequest) CompletionID() string { return r.RunID }

// Unbounded keeps the subscription open past the client's request timeout.
func (SubscribeRequest) Unbounded() bool { return true }

type Event struct {
	// ID identifies the event within its source. The host stores one id once, so
	// an event sent again must keep it.
	ID string `json:"id"`
	// Time is when it happened; the host uses the time it arrived when unset.
	Time time.Time       `json:"time,omitzero"`
	Data json.RawMessage `json:"data"`
	// Cursor is where a later subscription resumes after this event.
	Cursor string `json:"cursor,omitempty"`
}

// Validate is what is wrong with the event.
func (e Event) Validate() error {
	if e.ID == "" {
		return errors.New("an event has no id")
	}
	if len(e.Data) == 0 {
		return fmt.Errorf("event %q has no data", e.ID)
	}
	return nil
}

type Received struct {
	RunID string `json:"runId"`
	Event Event  `json:"event"`
}

type AckRequest struct {
	RunID string `json:"runId"`
	ID    string `json:"id"`
}
