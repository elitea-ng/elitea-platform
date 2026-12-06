package observability

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/otlptranslator"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
)

// SecondsBuckets are the bucket boundaries, in seconds, of every histogram
// whose unit is "s" (the HTTP server duration among them). They are fixed so
// a dashboard or alert written against one release reads the same series on
// the next: changing them is a breaking change and needs an upgrade note.
// The range runs from 5 ms to one minute, because long requests (event
// streams, model calls) end in the top buckets rather than in +Inf.
var SecondsBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}

// metricsPipeline is the meter provider and the registry its Prometheus
// reader writes into.
type metricsPipeline struct {
	provider *sdkmetric.MeterProvider
	registry *prometheus.Registry
}

// newMetricsPipeline builds an SDK meter provider whose only reader is a
// Prometheus reader on a private registry (never the client library's
// global default registry, so nothing else in the process can add a family
// to this scrape by accident).
//
// It runs on every install, whatever OTEL_SDK_DISABLED and the OTLP endpoint
// say: the reader is pulled from the service's own internal metrics listener
// and sends nothing anywhere, so those two switches keep governing trace
// export only.
//
// Naming is the Prometheus convention (otlptranslator
// UnderscoreEscapingWithSuffixes): dots become underscores, the unit is a
// suffix ("s" becomes _seconds, "By" becomes _bytes) and a counter ends in
// _total (once: an instrument already named ..._total does not get a second
// one). Neither target_info nor the otel_scope_* labels are written: every
// family carries only the attributes its instrument records.
func newMetricsPipeline(res *resource.Resource, dropped []string) (*metricsPipeline, error) {
	registry := prometheus.NewRegistry()
	reader, err := otelprom.New(
		otelprom.WithRegisterer(registry),
		otelprom.WithTranslationStrategy(otlptranslator.UnderscoreEscapingWithSuffixes),
		otelprom.WithoutTargetInfo(),
		otelprom.WithoutScopeInfo(),
	)
	if err != nil {
		return nil, fmt.Errorf("observability: create Prometheus metric reader: %w", err)
	}
	provider := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(reader),
		sdkmetric.WithResource(res),
		sdkmetric.WithView(exportView(dropped)),
	)
	return &metricsPipeline{provider: provider, registry: registry}, nil
}

// exportView is the one view of the pipeline. One function rather than one
// view per rule, because the SDK makes a separate stream for EVERY view an
// instrument matches: a dropped seconds histogram matched by a drop view and
// a bucket view would still be exported once.
//
//   - An instrument named in dropped is not exported at all (its records are
//     discarded). A service uses it for an instrument whose labels would break
//     the bounded-cardinality rule of its metrics listener.
//   - A histogram in seconds gets SecondsBuckets.
func exportView(dropped []string) sdkmetric.View {
	dropped = slices.Clone(dropped)
	return func(instrument sdkmetric.Instrument) (sdkmetric.Stream, bool) {
		// A view returns the whole stream: name, description and unit are
		// the instrument's own, and only the aggregation changes.
		stream := sdkmetric.Stream{Name: instrument.Name, Description: instrument.Description, Unit: instrument.Unit}
		switch {
		case slices.Contains(dropped, instrument.Name):
			stream.Aggregation = sdkmetric.AggregationDrop{}
		case instrument.Kind == sdkmetric.InstrumentKindHistogram && instrument.Unit == "s":
			stream.Aggregation = sdkmetric.AggregationExplicitBucketHistogram{Boundaries: slices.Clone(SecondsBuckets)}
		default:
			return sdkmetric.Stream{}, false
		}
		return stream, true
	}
}

// installMetrics installs the pipeline as the process-wide meter provider.
// Instruments created before this call against otel.Meter (package init()
// functions do that) are delegates that bind to the FIRST provider set, so
// New calls this before any other work and a process calls New once.
func installMetrics(res *resource.Resource, dropped []string) (*metricsPipeline, error) {
	pipeline, err := newMetricsPipeline(res, dropped)
	if err != nil {
		return nil, err
	}
	otel.SetMeterProvider(pipeline.provider)
	return pipeline, nil
}

// MetricsHandler serves the Prometheus text of every instrument the process
// created against the global meter provider. A disabled or zero Provider
// answers with an empty body.
func (p *Provider) MetricsHandler() http.Handler {
	if p == nil || p.metrics == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", string(expfmt.NewFormat(expfmt.TypeTextPlain)))
		})
	}
	return promhttp.HandlerFor(p.metrics.registry, promhttp.HandlerOpts{})
}

// WriteTextContext writes the same families as MetricsHandler, in the
// Prometheus text format (0.0.4), to w. It is the form a listener that also
// serves hand-written families uses: it writes those first and this after,
// in one response, and the caller is responsible for no family name being
// written twice.
func (p *Provider) WriteTextContext(_ context.Context, w io.Writer) error {
	if p == nil || p.metrics == nil {
		return nil
	}
	families, err := p.metrics.registry.Gather()
	if err != nil {
		return fmt.Errorf("observability: gather metrics: %w", err)
	}
	encoder := expfmt.NewEncoder(w, expfmt.NewFormat(expfmt.TypeTextPlain))
	for _, family := range families {
		if err := encoder.Encode(family); err != nil {
			return fmt.Errorf("observability: encode metric family %s: %w", family.GetName(), err)
		}
	}
	return nil
}

// NewLocalMetrics builds the same meter pipeline New installs (naming, fixed
// buckets, dropped instruments) WITHOUT installing it as the process-wide
// provider. It is for tests that need the exported form of instruments in
// isolation; a service calls New.
func NewLocalMetrics(dropped []string) (*Provider, error) {
	pipeline, err := newMetricsPipeline(resource.Empty(), dropped)
	if err != nil {
		return nil, err
	}
	return &Provider{metrics: pipeline}, nil
}

// MeterProvider is the provider's meter provider: the process-wide one for a
// Provider from New, a private one for NewLocalMetrics. Nil for a zero
// Provider.
func (p *Provider) MeterProvider() metric.MeterProvider {
	if p == nil || p.metrics == nil {
		return nil
	}
	return p.metrics.provider
}
