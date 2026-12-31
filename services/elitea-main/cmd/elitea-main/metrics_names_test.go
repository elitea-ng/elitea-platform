package main

// ADR-0058 E8.7 (#2441): the names on Main's metrics listener are a contract.
// Alerts and dashboards read them, so a rename must fail CI, and one scrape
// carries hand-written families and the OTel instruments together, so no
// name may appear twice (a second # TYPE makes Prometheus reject the whole
// scrape).
//
// The test composes the listener body the way production does (the audit
// export's families, then every hand-written writer, then the OTel output)
// and compares the parsed family names with testdata/metrics-names.txt.
//
// The OTel side cannot come from running every package: most instruments
// record only on a database or worker path. Instead the test reads Main's
// source for every instrument it creates (name, kind, unit), creates each one
// on the export pipeline Main installs (same naming, buckets and dropped
// list), records one value, and scrapes. A new instrument, a renamed one or a
// changed unit changes the scrape, and the golden file with it.
//
// Regenerate after a deliberate change:
//
//	go test ./cmd/elitea-main -run TestMetricsListenerNames -update-metrics-names

import (
	"bytes"
	"context"
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/pgxstats"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/admissionqueue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/breaker"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// noLossDB is a LossDB the composed body never calls: writing the loss
// counter reads only the monitor's memory.
type noLossDB struct{ auditexport.LossDB }

var updateMetricsNames = flag.Bool("update-metrics-names", false, "rewrite testdata/metrics-names.txt from the composed scrape")

const metricsNamesGolden = "testdata/metrics-names.txt"

// instrumentMethods are the metric.Meter methods that create an instrument.
var instrumentMethods = map[string]bool{
	"Int64Counter": true, "Float64Counter": true,
	"Int64UpDownCounter": true, "Float64UpDownCounter": true,
	"Int64Histogram": true, "Float64Histogram": true,
	"Int64Gauge": true, "Float64Gauge": true,
	"Int64ObservableCounter": true, "Float64ObservableCounter": true,
	"Int64ObservableUpDownCounter": true, "Float64ObservableUpDownCounter": true,
	"Int64ObservableGauge": true, "Float64ObservableGauge": true,
}

// indirectInstruments are instruments whose name the scan cannot read from
// the call (a table loop). Each is checked to still be in its file, so a
// rename there fails until this list follows it.
var indirectInstruments = []sourceInstrument{
	{file: "internal/application/runevidence/retention.go", method: "Int64Counter", name: "retention.step_content.expired"},
	{file: "internal/application/runevidence/retention.go", method: "Int64Counter", name: "retention.step_content.purged"},
	{file: "internal/application/runevidence/retention.go", method: "Int64Counter", name: "retention.step_record.deleted_runs"},
	{file: "internal/application/runevidence/retention.go", method: "Int64Counter", name: "retention.steps.skipped_hold"},
	{file: "internal/application/runevidence/retention.go", method: "Int64Counter", name: "retention.steps.errors"},
	{file: "internal/application/runevidence/retention.go", method: "Int64Counter", name: "run_steps.anchored"},
	{file: "internal/application/runevidence/retention.go", method: "Int64Counter", name: "retention.step_content.orphans"},
}

type sourceInstrument struct {
	file   string // relative to the module root
	method string
	name   string
	unit   string
}

// scanInstruments parses every non-test Go file of the module and returns
// the instruments it creates. A name argument that is neither a string
// literal nor a package-level string constant of the same directory fails
// the test unless indirectInstruments lists the file.
func scanInstruments(t *testing.T) []sourceInstrument {
	t.Helper()
	root := filepath.Join("..", "..")
	indirectFiles := map[string]bool{}
	for _, instrument := range indirectInstruments {
		indirectFiles[instrument.file] = true
		source, err := os.ReadFile(filepath.Join(root, instrument.file))
		if err != nil || !bytes.Contains(source, []byte(strconv.Quote(instrument.name))) {
			t.Fatalf("indirect instrument %q is no longer in %s: update indirectInstruments", instrument.name, instrument.file)
		}
	}
	type dirFiles struct {
		files     map[string]*ast.File
		constants map[string]string
	}
	dirs := map[string]*dirFiles{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); name == "testdata" || name == "node_modules" || (strings.HasPrefix(name, ".") && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		dir := dirs[filepath.Dir(path)]
		if dir == nil {
			dir = &dirFiles{files: map[string]*ast.File{}, constants: map[string]string{}}
			dirs[filepath.Dir(path)] = dir
		}
		dir.files[path] = file
		for _, decl := range file.Decls {
			general, ok := decl.(*ast.GenDecl)
			if !ok || (general.Tok != token.CONST && general.Tok != token.VAR) {
				continue
			}
			for _, spec := range general.Specs {
				value := spec.(*ast.ValueSpec)
				for i, name := range value.Names {
					if i < len(value.Values) {
						if literal, ok := value.Values[i].(*ast.BasicLit); ok && literal.Kind == token.STRING {
							dir.constants[name.Name], _ = strconv.Unquote(literal.Value)
						}
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan the module: %v", err)
	}

	var found []sourceInstrument
	for _, dir := range dirs {
		for path, file := range dir.files {
			relative, _ := filepath.Rel(root, path)
			relative = filepath.ToSlash(relative)
			ast.Inspect(file, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !instrumentMethods[selector.Sel.Name] {
					return true
				}
				instrument := sourceInstrument{file: relative, method: selector.Sel.Name}
				switch arg := call.Args[0].(type) {
				case *ast.BasicLit:
					instrument.name, _ = strconv.Unquote(arg.Value)
				case *ast.Ident:
					instrument.name = dir.constants[arg.Name]
				}
				if instrument.name == "" {
					if !indirectFiles[relative] {
						t.Errorf("%s: %s with a name the scan cannot read: list it in indirectInstruments", fset.Position(call.Pos()), selector.Sel.Name)
					}
					return true
				}
				for _, option := range call.Args[1:] {
					optionCall, ok := option.(*ast.CallExpr)
					if !ok || len(optionCall.Args) != 1 {
						continue
					}
					if optionSelector, ok := optionCall.Fun.(*ast.SelectorExpr); ok && optionSelector.Sel.Name == "WithUnit" {
						if literal, ok := optionCall.Args[0].(*ast.BasicLit); ok {
							instrument.unit, _ = strconv.Unquote(literal.Value)
						}
					}
				}
				found = append(found, instrument)
				return true
			})
		}
	}
	found = append(found, indirectInstruments...)
	slices.SortFunc(found, func(a, b sourceInstrument) int { return strings.Compare(a.name, b.name) })
	return found
}

// recordInstrument creates the instrument on meter and records one value, so
// the exporter writes its family.
func recordInstrument(t *testing.T, meter metric.Meter, instrument sourceInstrument) {
	t.Helper()
	ctx := context.Background()
	unit := metric.WithUnit(instrument.unit)
	var err error
	switch instrument.method {
	case "Int64Counter":
		var i metric.Int64Counter
		if i, err = meter.Int64Counter(instrument.name, unit); err == nil {
			i.Add(ctx, 1)
		}
	case "Float64Counter":
		var i metric.Float64Counter
		if i, err = meter.Float64Counter(instrument.name, unit); err == nil {
			i.Add(ctx, 1)
		}
	case "Int64UpDownCounter":
		var i metric.Int64UpDownCounter
		if i, err = meter.Int64UpDownCounter(instrument.name, unit); err == nil {
			i.Add(ctx, 1)
		}
	case "Float64UpDownCounter":
		var i metric.Float64UpDownCounter
		if i, err = meter.Float64UpDownCounter(instrument.name, unit); err == nil {
			i.Add(ctx, 1)
		}
	case "Int64Histogram":
		var i metric.Int64Histogram
		if i, err = meter.Int64Histogram(instrument.name, unit); err == nil {
			i.Record(ctx, 1)
		}
	case "Float64Histogram":
		var i metric.Float64Histogram
		if i, err = meter.Float64Histogram(instrument.name, unit); err == nil {
			i.Record(ctx, 1)
		}
	case "Int64Gauge":
		var i metric.Int64Gauge
		if i, err = meter.Int64Gauge(instrument.name, unit); err == nil {
			i.Record(ctx, 1)
		}
	case "Float64Gauge":
		var i metric.Float64Gauge
		if i, err = meter.Float64Gauge(instrument.name, unit); err == nil {
			i.Record(ctx, 1)
		}
	case "Int64ObservableCounter":
		_, err = meter.Int64ObservableCounter(instrument.name, unit,
			metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error { o.Observe(1); return nil }))
	case "Float64ObservableCounter":
		_, err = meter.Float64ObservableCounter(instrument.name, unit,
			metric.WithFloat64Callback(func(_ context.Context, o metric.Float64Observer) error { o.Observe(1); return nil }))
	case "Int64ObservableUpDownCounter":
		_, err = meter.Int64ObservableUpDownCounter(instrument.name, unit,
			metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error { o.Observe(1); return nil }))
	case "Float64ObservableUpDownCounter":
		_, err = meter.Float64ObservableUpDownCounter(instrument.name, unit,
			metric.WithFloat64Callback(func(_ context.Context, o metric.Float64Observer) error { o.Observe(1); return nil }))
	case "Int64ObservableGauge":
		_, err = meter.Int64ObservableGauge(instrument.name, unit,
			metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error { o.Observe(1); return nil }))
	case "Float64ObservableGauge":
		_, err = meter.Float64ObservableGauge(instrument.name, unit,
			metric.WithFloat64Callback(func(_ context.Context, o metric.Float64Observer) error { o.Observe(1); return nil }))
	default:
		t.Fatalf("instrument method %s has no recorder", instrument.method)
	}
	if err != nil {
		t.Fatalf("create %s %q: %v", instrument.method, instrument.name, err)
	}
}

// auditExportWriter is the audit export's own families as an ExtraMetrics
// (Service.metricsHandler writes them first).
type auditExportWriter struct{ metrics *auditexport.Metrics }

func (a auditExportWriter) WriteTextContext(_ context.Context, w io.Writer) error {
	return a.metrics.WriteText(w)
}

// composedMetricsBody is the full body of the metrics listener with an audit
// exporter configured: the export's families, Main's hand-written writers in
// auditExportAtBoot's order, then the OTel output of otel.
func composedMetricsBody(t *testing.T, otel *observability.Provider) string {
	t.Helper()
	signals := mustInstallSecuritySignals(t, func(string) (string, bool) { return "", false }, true)
	t.Cleanup(signals.uninstall)
	loss, err := auditexport.NewLossMonitor(noLossDB{}, func(context.Context, pgx.Tx, securitysignal.ExportLoss) error { return nil }, 0, nil)
	if err != nil {
		t.Fatalf("loss monitor: %v", err)
	}
	body := mainMetrics{
		auditExportWriter{auditexport.NewMetrics()},
		loss,
		breaker.NewMetrics(),
		adminaccess.NewBreakGlassMetrics(nil),
		admissionqueue.NewMetrics(nil),
		securitySignalMetrics(signals),
		otel,
	}
	var text bytes.Buffer
	if err := body.WriteTextContext(context.Background(), &text); err != nil {
		t.Fatalf("write the composed body: %v", err)
	}
	return text.String()
}

// familyLines returns "name type" per # TYPE line of body, sorted: every
// family the listener declares, a family with no sample yet included (the
// break-glass gauge with no database, an export counter before its first
// sink). It fails on a body Prometheus would reject, a duplicated # TYPE
// among them.
func familyLines(t *testing.T, body string) []string {
	t.Helper()
	var lines []string
	seen := map[string]bool{}
	for line := range strings.SplitSeq(body, "\n") {
		if !strings.HasPrefix(line, "# TYPE ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 4 {
			t.Errorf("malformed TYPE line %q", line)
			continue
		}
		if seen[fields[2]] {
			t.Errorf("family %s has a second # TYPE in one scrape: Prometheus rejects the scrape", fields[2])
		}
		seen[fields[2]] = true
		lines = append(lines, fields[2]+" "+fields[3])
	}
	parser := expfmt.NewTextParser(model.LegacyValidation)
	if _, err := parser.TextToMetricFamilies(strings.NewReader(body)); err != nil {
		t.Fatalf("the composed body does not parse as Prometheus text: %v", err)
	}
	slices.Sort(lines)
	return lines
}

func TestMetricsListenerNamesMatchTheGoldenList(t *testing.T) {
	otel, err := observability.NewLocalMetrics(droppedInstruments)
	if err != nil {
		t.Fatalf("NewLocalMetrics: %v", err)
	}
	meter := otel.MeterProvider().Meter("elitea-main")
	instruments := scanInstruments(t)
	if len(instruments) < 40 {
		t.Fatalf("the scan found %d instruments; it is reading the wrong tree", len(instruments))
	}
	for _, instrument := range instruments {
		recordInstrument(t, meter, instrument)
	}
	// The pool statistics (ADR-0058 E8.23) are instruments of package
	// pgxstats, which the source scan does not read: registered here the
	// way registerPoolMetrics registers them.
	if _, err := pgxstats.Register(otel.MeterProvider(), pgxstats.Pool{Name: mainPoolName, Stat: func() pgxstats.Stat { return staticPoolStat{} }}); err != nil {
		t.Fatalf("register the pool statistics: %v", err)
	}

	got := familyLines(t, composedMetricsBody(t, otel))
	want := strings.Join(got, "\n") + "\n"
	if *updateMetricsNames {
		if err := os.WriteFile(metricsNamesGolden, []byte(metricsNamesHeader+want), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	golden, err := os.ReadFile(metricsNamesGolden)
	if err != nil {
		t.Fatalf("read %s: %v", metricsNamesGolden, err)
	}
	var pinned []string
	for line := range strings.SplitSeq(string(golden), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			pinned = append(pinned, line)
		}
	}
	for _, line := range pinned {
		if !slices.Contains(got, line) {
			t.Errorf("pinned family %q is gone from the metrics listener (an alert or dashboard may read it)", line)
		}
	}
	for _, line := range got {
		if !slices.Contains(pinned, line) {
			t.Errorf("family %q is new on the metrics listener: add it to %s (-update-metrics-names) and to the docs", line, metricsNamesGolden)
		}
	}
}

// The dropped per-project gauge is an instrument in the source and absent
// from the scrape.
func TestPerProjectStorageGaugeIsNotExported(t *testing.T) {
	instruments := scanInstruments(t)
	for _, dropped := range droppedInstruments {
		if !slices.ContainsFunc(instruments, func(i sourceInstrument) bool { return i.name == dropped }) {
			t.Fatalf("dropped instrument %q no longer exists: remove it from droppedInstruments", dropped)
		}
	}
	otel, err := observability.NewLocalMetrics(droppedInstruments)
	if err != nil {
		t.Fatal(err)
	}
	gauge, _ := otel.MeterProvider().Meter("elitea-main").Int64Gauge("artifact.storage.project_bytes_used", metric.WithUnit("By"))
	gauge.Record(context.Background(), 1)
	var text bytes.Buffer
	if err := otel.WriteTextContext(context.Background(), &text); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text.String(), "project_bytes_used") {
		t.Fatalf("the per-project gauge is exported:\n%s", text.String())
	}
}

const metricsNamesHeader = `# Families served on Main's metrics listener (ELITEA_AUDIT_EXPORT_METRICS_ADDR,
# GET /metrics), one "name type" per line: the hand-written families and the
# Prometheus names of every OTel instrument Main creates (ADR-0058 E8.7).
# Alerts and dashboards read these names: a rename is a breaking change.
# Regenerate: go test ./cmd/elitea-main -run TestMetricsListenerNames -update-metrics-names
`
