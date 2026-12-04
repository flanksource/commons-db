package observability

import (
	"fmt"
	"strings"
	"time"

	"github.com/flanksource/commons-db/models"
	"github.com/flanksource/commons/logger"
	commonsProperties "github.com/flanksource/commons/properties"
)

const (
	PropertyErrorLevel            = "log.level.error"
	PropertySlowLevel             = "log.level.slow"
	PropertySlowThreshold         = "log.slowThreshold"
	PropertyOperationLevel        = "log.level.operation"
	PropertySQLLevel              = "log.level.sql"
	PropertySQLParamsLevel        = "log.level.sql.params"
	PropertyHTTPLevel             = "log.level.http"
	PropertyHTTPHeadersLevel      = "log.level.http.headers"
	PropertyHTTPRequestBodyLevel  = "log.level.http.request.body"
	PropertyHTTPResponseBodyLevel = "log.level.http.response.body"
	DefaultCollectorEntries       = 100
)

type Event string

const (
	EventError            Event = "error"
	EventSlow             Event = "slow"
	EventOperation        Event = "operation"
	EventSQL              Event = "sql"
	EventSQLParams        Event = "sql_params"
	EventHTTP             Event = "http"
	EventHTTPHeaders      Event = "http_headers"
	EventHTTPRequestBody  Event = "http_request_body"
	EventHTTPResponseBody Event = "http_response_body"
)

type ProviderFamily string

const (
	ProviderGeneric ProviderFamily = "generic"
	ProviderSQL     ProviderFamily = "sql"
	ProviderHTTP    ProviderFamily = "http"
)

type EventDefinition struct {
	Event         Event          `json:"event"`
	Property      string         `json:"property"`
	Label         string         `json:"label"`
	Description   string         `json:"description"`
	Default       string         `json:"default"`
	Captures      []string       `json:"captures"`
	Example       map[string]any `json:"example"`
	PrettyExample string         `json:"prettyExample"`
}

type Capability struct {
	Family         ProviderFamily    `json:"family"`
	SlowThreshold  string            `json:"slowThreshold"`
	ThresholdLabel string            `json:"thresholdLabel"`
	Events         []EventDefinition `json:"events"`
}

type eventLevel struct {
	level   logger.LogLevel
	enabled bool
}

type Policy struct {
	Family        ProviderFamily
	SlowThreshold time.Duration
	levels        map[Event]eventLevel
}

var supportedLevels = map[string]logger.LogLevel{
	"error":  logger.Error,
	"warn":   logger.Warn,
	"info":   logger.Info,
	"debug":  logger.Debug,
	"trace":  logger.Trace,
	"trace1": logger.Trace1,
	"trace2": logger.Trace2,
	"trace3": logger.Trace3,
	"trace4": logger.Trace4,
}

var commonEvents = []EventDefinition{
	{Event: EventError, Property: PropertyErrorLevel, Label: "Errors", Description: "Failed operations, including the sanitized request identity.", Default: "error", Captures: []string{"error", "operation", "duration"}},
	{Event: EventSlow, Property: PropertySlowLevel, Label: "Slow operations", Description: "Successful operations at or above the slow threshold.", Default: "warn", Captures: []string{"operation", "duration", "slow threshold"}},
}

var providerEvents = map[ProviderFamily][]EventDefinition{
	ProviderGeneric: {
		{Event: EventOperation, Property: PropertyOperationLevel, Label: "Operation summary", Description: "One completion record for a successful provider operation.", Default: "debug", Captures: []string{"operation", "duration", "result summary"}},
	},
	ProviderSQL: {
		{Event: EventSQL, Property: PropertySQLLevel, Label: "SQL statement", Description: "The sanitized SQL statement and its completion metrics.", Default: "trace", Captures: []string{"statement", "duration", "rows"}},
		{Event: EventSQLParams, Property: PropertySQLParamsLevel, Label: "SQL parameters", Description: "Bound arguments, with credential-shaped values redacted.", Default: "trace1", Captures: []string{"bound arguments"}},
	},
	ProviderHTTP: {
		{Event: EventHTTP, Property: PropertyHTTPLevel, Label: "Access summary", Description: "One method, sanitized URL, status and duration record per request.", Default: "debug", Captures: []string{"method", "URL", "status", "duration"}},
		{Event: EventHTTPHeaders, Property: PropertyHTTPHeadersLevel, Label: "Headers and parameters", Description: "Sanitized request and response headers plus query parameters.", Default: "trace", Captures: []string{"headers", "query parameters"}},
		{Event: EventHTTPRequestBody, Property: PropertyHTTPRequestBodyLevel, Label: "Request body", Description: "A bounded sanitized request body.", Default: "trace1", Captures: []string{"request body"}},
		{Event: EventHTTPResponseBody, Property: PropertyHTTPResponseBodyLevel, Label: "Response body", Description: "A bounded sanitized response body with explicit truncation metadata.", Default: "trace2", Captures: []string{"response body"}},
	},
}

func CapabilityFor(connectionType string) Capability {
	family := familyFor(connectionType)
	events := append(cloneDefinitions(commonEvents), cloneDefinitions(providerEvents[family])...)
	previewProvider := strings.TrimSpace(connectionType)
	if previewProvider == "" {
		previewProvider = string(family)
	}
	for index := range events {
		events[index].Example = runtimeJSONExample(events[index], family, previewProvider)
		events[index].PrettyExample = runtimePrettyExample(events[index], family, previewProvider)
	}
	return Capability{
		Family:         family,
		SlowThreshold:  "1s",
		ThresholdLabel: "Slow threshold",
		Events:         events,
	}
}

func PolicyFor(connection *models.Connection) (Policy, error) {
	connectionType := ""
	properties := map[string]string(nil)
	if connection != nil {
		connectionType = connection.Type
		properties = connection.Properties
	}
	capability := CapabilityFor(connectionType)
	policy := Policy{
		Family:        capability.Family,
		SlowThreshold: time.Second,
		levels:        make(map[Event]eventLevel, len(capability.Events)),
	}
	if raw := strings.TrimSpace(properties[PropertySlowThreshold]); raw != "" {
		threshold, err := time.ParseDuration(raw)
		if err != nil {
			return Policy{}, fmt.Errorf("connection property %s: %w", PropertySlowThreshold, err)
		}
		if threshold <= 0 {
			return Policy{}, fmt.Errorf("connection property %s must be positive, got %q", PropertySlowThreshold, raw)
		}
		policy.SlowThreshold = threshold
	}
	for _, definition := range capability.Events {
		// A connection property wins over the process property (-P), which wins over the default.
		value, source := definition.Default, "connection property"
		if override := strings.TrimSpace(commonsProperties.Get(definition.Property)); override != "" {
			value, source = strings.ToLower(override), "property"
		}
		if override := strings.TrimSpace(properties[definition.Property]); override != "" {
			value, source = strings.ToLower(override), "connection property"
		}
		if value == "off" {
			policy.levels[definition.Event] = eventLevel{}
			continue
		}
		level, ok := supportedLevels[value]
		if !ok {
			return Policy{}, fmt.Errorf("%s %s has unsupported log level %q", source, definition.Property, value)
		}
		policy.levels[definition.Event] = eventLevel{level: level, enabled: true}
	}
	return policy, nil
}

func (p Policy) Level(event Event) logger.LogLevel {
	return p.levels[event].level
}

func (p Policy) Enabled(event Event) bool {
	return p.levels[event].enabled
}

func (p Policy) Completion(duration time.Duration, err error) (Event, logger.LogLevel) {
	selected := EventOperation
	if err != nil {
		selected = EventError
	} else if duration >= p.SlowThreshold {
		selected = EventSlow
	} else {
		switch p.Family {
		case ProviderSQL:
			selected = EventSQL
		case ProviderHTTP:
			selected = EventHTTP
		}
	}
	return selected, p.Level(selected)
}

func SupportedLevelNames() []string {
	return []string{"off", "error", "warn", "info", "debug", "trace", "trace1", "trace2", "trace3", "trace4"}
}

// ParseLevelName resolves one of SupportedLevelNames to its level. "off" is not
// a level and reports ok=false along with off=true, so a caller can tell "switch
// this feature off" from "that is not a level I know" and reject the latter
// rather than quietly running at a level nobody asked for.
func ParseLevelName(name string) (level logger.LogLevel, off bool, ok bool) {
	normalized := strings.ToLower(strings.TrimSpace(name))
	if normalized == "" || normalized == "off" {
		return logger.Info, true, true
	}
	level, found := supportedLevels[normalized]
	return level, false, found
}

func familyFor(connectionType string) ProviderFamily {
	switch connectionType {
	case models.ConnectionTypePostgres, models.ConnectionTypeMySQL, models.ConnectionTypeSQLServer,
		models.ConnectionTypeClickHouse, models.ConnectionTypeSQLite:
		return ProviderSQL
	case models.ConnectionTypeHTTP, models.ConnectionTypeOpenSearch, models.ConnectionTypeOpenTelemetry,
		models.ConnectionTypePrometheus, models.ConnectionTypeLoki, models.ConnectionTypeJaeger,
		models.ConnectionTypeJira, models.ConnectionTypeKubernetes:
		return ProviderHTTP
	default:
		return ProviderGeneric
	}
}

func cloneDefinitions(source []EventDefinition) []EventDefinition {
	out := make([]EventDefinition, len(source))
	for i, definition := range source {
		out[i] = definition
		out[i].Captures = append([]string(nil), definition.Captures...)
		out[i].Example = cloneMap(definition.Example)
	}
	return out
}

func cloneMap(source map[string]any) map[string]any {
	out := make(map[string]any, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}
