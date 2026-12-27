package providers

import (
	"fmt"
	"time"

	"github.com/flanksource/commons/duration"
	promAPI "github.com/prometheus/client_golang/api"
	promV1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"github.com/samber/lo"
	"github.com/timberio/go-datemath"

	"github.com/flanksource/commons-db/connection"
	"github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/observability"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/query/providers/internal/providerkit"
)

func init() {
	query.RegisterProvider(&prometheusProvider{})
}

// prometheusProvider runs a PromQL instant or range query and returns one row
// per sample. Ported from duty/dataquery/prometheus.go.
type prometheusProvider struct{}

func (prometheusProvider) Type() string { return "prometheus" }

// PrometheusOptions are decoded from ProviderRequest.Options.
type PrometheusOptions struct {
	// Language is promql (the default) or sql, which runs metric SQL over range samples.
	Language string `json:"language,omitempty"`

	// URL is an inline Prometheus address used when no stored connection is referenced.
	URL string `json:"url,omitempty"`

	// Range, when set, runs a PromQL range query.
	Range *PrometheusRange `json:"range,omitempty"`

	// SelectLabels restricts result labels to a deterministic subset.
	SelectLabels []string `json:"selectLabels,omitempty"`
}

// Validate refuses an unsupported language and a range the provider could not query.
func (o PrometheusOptions) Validate() error {
	if o.Language != "" && o.Language != "promql" && o.Language != "sql" {
		return fmt.Errorf("unsupported prometheus language %q", o.Language)
	}
	if o.Range == nil {
		return nil
	}
	return o.Range.Validate()
}

// PrometheusRange is a range query's window: Start and End are times or date
// math such as now-1h, Step a duration such as 15s.
type PrometheusRange struct {
	Start string `json:"start"`
	End   string `json:"end"`
	Step  string `json:"step"`
}

// Validate refuses a range with a missing or unreadable bound or step, a step
// that is not positive, or an end before its start.
func (pr PrometheusRange) Validate() error {
	_, err := pr.toPrometheusRange(time.Now())
	return err
}

func (pr PrometheusRange) toPrometheusRange(now time.Time) (promV1.Range, error) {
	if pr.Start == "" || pr.End == "" || pr.Step == "" {
		return promV1.Range{}, fmt.Errorf("prometheus range requires start, end and step")
	}

	start, err := datemath.ParseAndEvaluate(pr.Start, datemath.WithNow(now))
	if err != nil {
		return promV1.Range{}, fmt.Errorf("invalid prometheus range start time: %w", err)
	}
	end, err := datemath.ParseAndEvaluate(pr.End, datemath.WithNow(now))
	if err != nil {
		return promV1.Range{}, fmt.Errorf("invalid prometheus range end time: %w", err)
	}
	step, err := duration.ParseDuration(pr.Step)
	if err != nil {
		return promV1.Range{}, fmt.Errorf("invalid prometheus range step: %w", err)
	}

	stepDuration := time.Duration(step)
	if stepDuration <= 0 {
		return promV1.Range{}, fmt.Errorf("prometheus range step must be greater than zero")
	}
	if end.Before(start) {
		return promV1.Range{}, fmt.Errorf("prometheus range end time must be after start time")
	}

	return promV1.Range{Start: start, End: end, Step: stepDuration}, nil
}

func (prometheusProvider) Execute(ctx context.Context, req query.ProviderRequest) ([]query.Row, error) {
	if req.Query == "" {
		return nil, fmt.Errorf("prometheus query is required")
	}

	client, opts, err := newPrometheusClient(ctx, req)
	if err != nil {
		return nil, err
	}
	if opts.Language == "sql" {
		return executePrometheusSQL(ctx, req, client, opts)
	}

	result, err := runPromQL(ctx, client, req.Query, opts.Range)
	if err != nil {
		return nil, err
	}

	return transformPrometheusResult(result, opts.SelectLabels)
}

func newPrometheusClient(ctx context.Context, req query.ProviderRequest) (annotatedPrometheus, PrometheusOptions, error) {
	opts, err := providerkit.DecodeOptions[PrometheusOptions](req.Options)
	if err != nil {
		return annotatedPrometheus{}, opts, err
	}
	conn := connection.PrometheusConnection{}
	conn.ConnectionName = req.Connection
	if opts.URL != "" {
		conn.URL, err = providerkit.ResolveInlineURL(ctx, opts.URL, "prometheus")
		if err != nil {
			return annotatedPrometheus{}, opts, err
		}
	}
	if err := conn.Populate(ctx); err != nil {
		return annotatedPrometheus{}, opts, fmt.Errorf("failed to populate prometheus connection: %w", err)
	}
	// Build the Prometheus client with a HAR-instrumented transport so requests
	// are captured under the "prometheus" feature.
	transport := observability.ApplyHTTPObservability(ctx, "prometheus", conn.TransportContext(ctx), nil)
	apiClient, err := promAPI.NewClient(promAPI.Config{Address: conn.URL, RoundTripper: transport})
	if err != nil {
		return annotatedPrometheus{}, opts, fmt.Errorf("failed to create prometheus client: %w", err)
	}
	return annotatedPrometheus{API: promV1.NewAPI(apiClient), client: apiClient, metadata: req.MetricMetadata}, opts, nil
}

func runPromQL(ctx context.Context, client promV1.API, promQL string, r *PrometheusRange) (model.Value, error) {
	if r != nil {
		promRange, err := r.toPrometheusRange(time.Now())
		if err != nil {
			return nil, err
		}

		result, warnings, err := client.QueryRange(ctx, promQL, promRange)
		if err != nil {
			return nil, fmt.Errorf("failed to execute PromQL range query: %w", err)
		}
		if len(warnings) > 0 {
			ctx.Warnf("Prometheus query warnings: %v", warnings)
		}
		return result, nil
	}

	result, warnings, err := client.Query(ctx, promQL, time.Now())
	if err != nil {
		return nil, fmt.Errorf("failed to execute PromQL query: %w", err)
	}
	if len(warnings) > 0 {
		ctx.Warnf("Prometheus query warnings: %v", warnings)
	}
	return result, nil
}

func rowFromMetric(metric model.Metric, selectLabels []string) query.Row {
	row := make(query.Row)
	for label, value := range metric {
		if len(selectLabels) == 0 || lo.Contains(selectLabels, string(label)) {
			row[string(label)] = string(value)
		}
	}
	return row
}

func transformPrometheusResult(result model.Value, selectLabels []string) ([]query.Row, error) {
	if result == nil {
		return []query.Row{}, nil
	}

	var results []query.Row
	switch v := result.(type) {
	case model.Vector:
		for _, sample := range v {
			if sample.Histogram != nil {
				return nil, fmt.Errorf("raw native histograms are unsupported; use histogram_quantile or histogram_avg in PromQL")
			}
			row := rowFromMetric(sample.Metric, selectLabels)
			row["timestamp"] = sample.Timestamp.Time()
			row["value"] = float64(sample.Value)
			results = append(results, row)
		}
	case model.Matrix:
		for _, sampleStream := range v {
			if len(sampleStream.Histograms) > 0 {
				return nil, fmt.Errorf("raw native histograms are unsupported; use histogram_quantile or histogram_avg in PromQL")
			}
			for _, samplePair := range sampleStream.Values {
				row := rowFromMetric(sampleStream.Metric, selectLabels)
				row["timestamp"] = samplePair.Timestamp.Time()
				row["value"] = float64(samplePair.Value)
				results = append(results, row)
			}
		}
	case *model.Scalar:
		results = append(results, query.Row{"value": float64(v.Value), "timestamp": v.Timestamp.Time()})
	case *model.String:
		results = append(results, query.Row{"value": v.Value})
	default:
		return nil, fmt.Errorf("unsupported prometheus result type: %T", result)
	}

	return results, nil
}
