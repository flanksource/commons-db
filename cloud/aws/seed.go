package aws

import (
	"context"
	"fmt"
	"net/url"
	"time"
)

// The operations in this file provision fixtures — log events and metric
// datapoints — in emulators and integration tests. No commons-db caller
// reads through them in production.

// CreateLogGroup creates a log group.
func (c *Logs) CreateLogGroup(ctx context.Context, group string) error {
	in := struct {
		LogGroupName string `json:"logGroupName"`
	}{group}
	return c.svc.jsonRPC(ctx, logsProtocol, "CreateLogGroup", in, nil)
}

// CreateLogStream creates a log stream in a group.
func (c *Logs) CreateLogStream(ctx context.Context, group, stream string) error {
	in := struct {
		LogGroupName  string `json:"logGroupName"`
		LogStreamName string `json:"logStreamName"`
	}{group, stream}
	return c.svc.jsonRPC(ctx, logsProtocol, "CreateLogStream", in, nil)
}

// LogEvent is one event for PutLogEvents; Timestamp is epoch milliseconds.
type LogEvent struct {
	Timestamp int64  `json:"timestamp"`
	Message   string `json:"message"`
}

// PutLogEvents appends events to a log stream.
func (c *Logs) PutLogEvents(ctx context.Context, group, stream string, events []LogEvent) error {
	in := struct {
		LogGroupName  string     `json:"logGroupName"`
		LogStreamName string     `json:"logStreamName"`
		LogEvents     []LogEvent `json:"logEvents"`
	}{group, stream, events}
	return c.svc.jsonRPC(ctx, logsProtocol, "PutLogEvents", in, nil)
}

// MetricDatum is one datapoint for PutMetricData.
type MetricDatum struct {
	MetricName string
	Dimensions []Dimension
	Timestamp  time.Time
	Value      float64
	Unit       string
}

// PutMetricData publishes datapoints under a namespace.
func (c *CloudWatch) PutMetricData(ctx context.Context, namespace string, data []MetricDatum) error {
	params := url.Values{"Namespace": {namespace}}
	for i, d := range data {
		prefix := fmt.Sprintf("MetricData.member.%d", i+1)
		params.Set(prefix+".MetricName", d.MetricName)
		params.Set(prefix+".Value", fmt.Sprint(d.Value))
		params.Set(prefix+".Timestamp", d.Timestamp.UTC().Format(time.RFC3339))
		if d.Unit != "" {
			params.Set(prefix+".Unit", d.Unit)
		}
		encodeDimensions(params, prefix+".Dimensions", d.Dimensions)
	}
	return c.svc.queryCall(ctx, cloudWatchAPIVersion, "PutMetricData", params, nil)
}
