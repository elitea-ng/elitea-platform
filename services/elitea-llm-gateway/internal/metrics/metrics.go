// Package metrics holds the gateway's labelled counters and histograms
// (ADR-0058 section 4 and decision 9 "Prometheus", story E1.10a, issue
// #2351), served on the existing GET /metrics route after the plain
// allowlist.
//
// Cardinality is bounded by construction: every family declares its label
// names and, for each label, the closed set of values it may take. A value
// outside its set is counted as "other", never as the raw string, so no
// request, route path, error text or identity can become a series. No
// family has a user, project, agent, application, tenant or execution
// label, ever (labels_test.go enforces it).
//
// Counts live per replica; Prometheus sums. There is no metrics library:
// the families render the Prometheus text exposition format themselves.
package metrics

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Other is the label value of anything outside its closed set.
const Other = "other"

// Label is one label of a family and its closed set of values ("other" is
// admitted as well unless the label is Exhaustive).
type Label struct {
	Name   string
	Values []string
	// Exhaustive marks a label whose value is computed by code from a closed
	// table that has no other value (the stream of a signal type): no
	// "other" series exists for it. A value outside the set is still counted
	// as "other" rather than as the raw string; the family's caller makes
	// that unreachable.
	Exhaustive bool
	// Admit, when set, admits a value outside Values: a set bounded by
	// configuration rather than by code (the model catalogue of
	// gateway_models, ADR-0058 E8.22). Admit must answer from a bounded set;
	// anything it refuses is counted as "other". Values admitted this way
	// are not seeded at zero.
	Admit func(value string) bool
}

// admits reports whether v is a value of l's closed set.
func (l Label) admits(v string) bool {
	return slices.Contains(l.Values, v) || (l.Admit != nil && v != "" && v != Other && l.Admit(v))
}

// Family is one metric family: a counter or a histogram.
type Family struct {
	Name string
	Help string
	// Kind is "counter" or "histogram".
	Kind   string
	Labels []Label
	// Buckets are a histogram's upper bounds, ascending.
	Buckets []float64
	// Seeded, when set, picks the label combinations served at zero before
	// they are first counted (one value per label, in order); nil seeds every
	// combination. A combination it leaves out is still counted when
	// incremented.
	Seeded func(values []string) bool

	mu     sync.Mutex
	counts map[string]uint64
	hists  map[string]*histogram
}

type histogram struct {
	buckets []uint64
	count   uint64
	sum     float64
}

// key maps values onto the closed sets and joins them.
func (f *Family) key(values []string) string {
	if len(values) != len(f.Labels) {
		panic(fmt.Sprintf("metrics: %s takes %d label values, got %d", f.Name, len(f.Labels), len(values)))
	}
	parts := make([]string, len(values))
	for n, l := range f.Labels {
		parts[n] = Other
		if l.admits(values[n]) {
			parts[n] = values[n]
		}
	}
	return strings.Join(parts, "\x00")
}

// Inc adds one to a counter's series; an unknown value is counted as other.
func (f *Family) Inc(values ...string) { f.Add(1, values...) }

// Add adds n to a counter's series.
func (f *Family) Add(n uint64, values ...string) {
	k := f.key(values)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.counts == nil {
		f.counts = map[string]uint64{}
	}
	f.counts[k] += n
}

// Observe records one value in a histogram's series.
func (f *Family) Observe(v float64, values ...string) {
	if math.IsNaN(v) {
		return
	}
	k := f.key(values)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hists == nil {
		f.hists = map[string]*histogram{}
	}
	h := f.hists[k]
	if h == nil {
		h = &histogram{buckets: make([]uint64, len(f.Buckets))}
		f.hists[k] = h
	}
	for n, le := range f.Buckets {
		if v <= le {
			h.buckets[n]++
		}
	}
	h.count++
	h.sum += v
}

// Value is a counter series' value (tests and the health checks).
func (f *Family) Value(values ...string) uint64 {
	k := f.key(values)
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[k]
}

// Count is a histogram series' number of observations.
func (f *Family) Count(values ...string) uint64 {
	k := f.key(values)
	f.mu.Lock()
	defer f.mu.Unlock()
	if h := f.hists[k]; h != nil {
		return h.count
	}
	return 0
}

// newFamily builds a family with every series of its closed sets at zero,
// "other" included, so increase() sees the first event.
func newFamily(f *Family) *Family {
	f.counts, f.hists = map[string]uint64{}, map[string]*histogram{}
	combos := [][]string{nil}
	for _, l := range f.Labels {
		var next [][]string
		for _, c := range combos {
			values := l.Values
			if !l.Exhaustive && !slices.Contains(values, Other) {
				values = append(slices.Clone(values), Other)
			}
			for _, v := range values {
				next = append(next, append(slices.Clone(c), v))
			}
		}
		combos = next
	}
	for _, c := range combos {
		if f.Seeded != nil && !f.Seeded(c) {
			continue
		}
		k := strings.Join(c, "\x00")
		if f.Kind == "histogram" {
			f.hists[k] = &histogram{buckets: make([]uint64, len(f.Buckets))}
		} else {
			f.counts[k] = 0
		}
	}
	return f
}

// labelText renders a key as `a="x",b="y"`.
func (f *Family) labelText(key string) string {
	values := strings.Split(key, "\x00")
	parts := make([]string, len(values))
	for n, l := range f.Labels {
		parts[n] = l.Name + "=" + strconv.Quote(values[n])
	}
	return strings.Join(parts, ",")
}

// Write appends the family in the Prometheus text format: HELP, TYPE and
// one line per series that was counted (a family with no labels always
// writes its zero line).
func (f *Family) Write(b *strings.Builder) {
	b.WriteString("# HELP " + f.Name + " " + f.Help + "\n")
	b.WriteString("# TYPE " + f.Name + " " + f.Kind + "\n")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Kind == "histogram" {
		keys := sortedKeys(f.hists)
		for _, k := range keys {
			h := f.hists[k]
			labels := f.labelText(k)
			for n, le := range f.Buckets {
				fmt.Fprintf(b, "%s_bucket{%s,le=%q} %d\n", f.Name, labels, formatFloat(le), h.buckets[n])
			}
			fmt.Fprintf(b, "%s_bucket{%s,le=\"+Inf\"} %d\n", f.Name, labels, h.count)
			fmt.Fprintf(b, "%s_sum{%s} %s\n", f.Name, labels, formatFloat(h.sum))
			fmt.Fprintf(b, "%s_count{%s} %d\n", f.Name, labels, h.count)
		}
		return
	}
	if len(f.Labels) == 0 {
		fmt.Fprintf(b, "%s %d\n", f.Name, f.counts[""])
		return
	}
	for _, k := range sortedKeys(f.counts) {
		fmt.Fprintf(b, "%s{%s} %d\n", f.Name, f.labelText(k), f.counts[k])
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func formatFloat(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
