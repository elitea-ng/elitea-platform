package auditexport

// The sink filter (ADR-0058 decisions 2 and 6, story E0.15a, issue 2561):
// the one function that decides whether a platform sink receives an event.
// The sink registry persists a Filter per sink (E4.1b, #2660, shared 0378)
// and every relay calls Admits before it stamps delivery_seq; nothing else
// filters events for a sink.
//
// A floor-type signal (securitysignal.IsFloorType), a chain checkpoint and a
// chain re-anchor link (E4.15a) pass every filter whatever it says: no configuration can keep a
// detection-weakening change, a broken chain or a break-glass activation
// away from a platform sink.

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// EventTypeCheckpoint is the event_type of a signed chain checkpoint
// (ocsf.CheckpointType; that package imports this one, so the filter test
// keeps the two equal).
const EventTypeCheckpoint = "chain.checkpoint"

// Filter narrows what a sink receives. A zero Filter admits every event.
//
// It is persisted per sink in the filter columns of audit_export_sinks
// (shared 0378, E4.1b, issue 2660) and read on every pass (SinkFilters).
// Sources selects whole streams; MinSeverity, Categories, Projects and Types
// apply to the signal stream (Projects also to the events of the other
// streams that carry a tenant project). For the three older sources
// (security_audit, admin_audit, run_step) severity and category do not
// apply: their events are admitted when their source is selected.
type Filter struct {
	// Sources admits only events of these sources; empty is every source.
	Sources []Source
	// MinSeverity admits only signals of this severity or above, compared
	// on the effective severity (after overrides); "" is every severity.
	// Events of other sources have no severity and are not narrowed by it.
	MinSeverity securitysignal.Severity
	// Categories admits only signals of these categories; empty is every
	// category.
	Categories []string
	// Projects admits only events of these tenant projects; empty is every
	// project and the platform partition.
	Projects []objectids.ProjectID
	// Types admits signals of these types whatever MinSeverity and
	// Categories say. A type of OptInSignalTypes reaches the sink only when
	// named here.
	Types []string
	// OptIn applies the OptInSignalTypes rule: a persisted filter has it
	// (FilterOf); the zero Filter, the in-memory form of no filter, does not.
	OptIn bool
	// Project scopes the filter to one tenant project (a project sink,
	// E4.13a): an event of any other tenant, and an event without one, is
	// refused before anything else is read, a checkpoint, a chain link and
	// a floor type included. Scoped turns the scope on and Project is the
	// project; a scope whose Project is not usable admits nothing. Not
	// Scoped is no scope (a platform sink). The relay sets both from the
	// sink record's project_id (ScopedFilter), whatever the stored filter
	// says.
	Project objectids.ProjectID
	Scoped  bool
}

// OptInSignalTypes are signal types a persisted filter admits only when
// its Types name them (ADR-0058 decision 2): frequent and low in value to a
// SIEM, they stay in the ledger and the metrics.
var OptInSignalTypes = []string{"resource.rate_limited", "sandbox.resource_kill"}

// The default filter of a new sink: minimum severity low, no info signal.
const DefaultMinSeverity = securitysignal.SeverityLow

// Admits reports whether a sink with filter f receives e. A floor-type
// signal, a chain checkpoint and a chain link are always admitted: the
// rule reads the event type first and the filter second.
func (f Filter) Admits(e Event) bool {
	if f.Scoped && !e.Tenant.InProject(f.Project) {
		// A project sink receives its own project's events only: the
		// platform partition, another project and an event without a
		// tenant never pass, whatever kind of event it is.
		return false
	}
	if e.EventType == EventTypeCheckpoint || e.EventType == EventTypeChainLink {
		return true
	}
	if e.Source == SourceSecuritySignal && e.Signal != nil && securitysignal.IsFloorType(e.Signal.Type) {
		return true
	}
	if len(f.Sources) > 0 && !slices.Contains(f.Sources, e.Source) {
		return false
	}
	if len(f.Projects) > 0 && (e.Tenant.ProjectID == nil || !slices.Contains(f.Projects, *e.Tenant.ProjectID)) {
		return false
	}
	if e.Signal == nil {
		return true
	}
	named := slices.Contains(f.Types, e.Signal.Type)
	if f.OptIn && slices.Contains(OptInSignalTypes, e.Signal.Type) {
		return named
	}
	if named {
		return true
	}
	if len(f.Categories) > 0 && !slices.Contains(f.Categories, e.Signal.Category) {
		return false
	}
	if f.MinSeverity != "" && securitysignal.Severity(e.Signal.Severity).Rank() < f.MinSeverity.Rank() {
		return false
	}
	return true
}

// FilterOf is the filter of a stored record (OptIn set).
func FilterOf(s StoredFilter) Filter {
	f := Filter{
		MinSeverity: securitysignal.Severity(s.MinSeverity), Categories: s.Categories,
		Projects: s.Projects, Types: s.Types, OptIn: true,
	}
	for _, src := range s.Sources {
		f.Sources = append(f.Sources, Source(src))
	}
	return f
}

// SinkScope is who owns a sink record: its origin and, for a project
// sink, its project (shared 0305: origin project if and only if project_id
// is set). The relay reads it with the filter on every batch.
type SinkScope struct {
	Origin    string
	ProjectID objectids.ProjectID
}

// ownPartitionSQL is true for a position (alias c) a sink record (alias k)
// may hold on a partitioned stream: any for a platform sink; for a project
// sink only the start row (the empty key) and its own project's partition.
// It is in every statement that makes, lists, checkpoints or reads the
// links of positions, so a position written by hand for another partition
// is never served (E4.13a).
const ownPartitionSQL = `(k.origin <> 'project' OR c.partition_key = '' OR c.partition_key = k.project_id::text)`

// sinkScopeColumns read a sink record's scope (alias k), in the order of
// SinkScope.
const sinkScopeColumns = `k.origin, coalesce(k.project_id, '00000000-0000-0000-0000-000000000000'::uuid)`

// Scoped reports whether the sink is a project sink. A record of origin
// project without a usable project id is scoped to a project no event
// carries: it receives nothing.
func (s SinkScope) Scoped() bool { return s.Origin == SinkOriginProject }

// Project is the project a sink is scoped to, the zero id for a platform sink
// and for a project record without a usable project id.
func (s SinkScope) Project() objectids.ProjectID {
	if !s.Scoped() || !s.ProjectID.Valid() {
		return objectids.ProjectID{}
	}
	return s.ProjectID
}

// ScopedFilter is the filter the relay applies to a stored record: its
// stored filter, with a project sink forced to its own project. The
// stored projects list of a project sink is ignored: the scope is the
// sink's project, whatever a row written by hand says.
func ScopedFilter(stored StoredFilter, scope SinkScope) Filter {
	f := FilterOf(stored)
	if scope.Scoped() {
		f.Project, f.Scoped = scope.Project(), true
		f.Projects = nil
	}
	return f
}

// StoredFilter is the filter columns of a sink record, as stored.
type StoredFilter struct {
	Sources      []string
	MinSeverity  string
	Categories   []string
	Projects     []objectids.ProjectID
	Types        []string
	ContentLevel string
}

// The content levels of a sink (ADR-0058 decision 7): metadata, reference
// (E7.1a, signal_reference.go) and excerpt (E7.2c, signal_excerpt.go).
const (
	ContentLevelMetadata  = "metadata"
	ContentLevelReference = "reference"
	ContentLevelExcerpt   = "excerpt"
)

// contentLevelRank orders the content levels; a raised level is a widening.
var contentLevelRank = map[string]int{ContentLevelMetadata: 0, ContentLevelReference: 1, ContentLevelExcerpt: 2}

// servedContentLevels are the levels a record accepts.
var servedContentLevels = []string{ContentLevelMetadata, ContentLevelReference, ContentLevelExcerpt}

// FilterSources are the sources a filter may name.
var FilterSources = []string{string(SourceSecurityAudit), string(SourceAdminAudit), string(SourceRunStep), string(SourceSecuritySignal)}

// filterNameRe is a signal type or category name.
var filterNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)

// DefaultStoredFilter is the filter of a new sink.
func DefaultStoredFilter() StoredFilter {
	return StoredFilter{MinSeverity: string(DefaultMinSeverity), ContentLevel: ContentLevelMetadata}
}

// CheckFilter validates a stored filter and fills the defaults (minimum
// severity low, content level metadata). Its texts name the field, never a
// value it refuses.
func CheckFilter(s *StoredFilter) error {
	if s.MinSeverity == "" {
		s.MinSeverity = string(DefaultMinSeverity)
	}
	if !securitysignal.Severity(s.MinSeverity).Valid() {
		return definitionError("filter.minSeverity must be one of info, low, medium, high, critical")
	}
	if s.ContentLevel == "" {
		s.ContentLevel = ContentLevelMetadata
	}
	if !slices.Contains(servedContentLevels, s.ContentLevel) {
		return definitionError("contentLevel must be one of %s", strings.Join(servedContentLevels, ", "))
	}
	if len(s.Sources) > 16 || len(s.Categories) > 64 || len(s.Projects) > 1000 || len(s.Types) > 256 {
		return definitionError("filter lists more values than a filter takes (16 sources, 64 categories, 1000 projects, 256 types)")
	}
	for _, src := range s.Sources {
		if !slices.Contains(FilterSources, src) {
			return definitionError("filter.sources must name %s", strings.Join(FilterSources, ", "))
		}
	}
	for _, c := range s.Categories {
		if !filterNameRe.MatchString(c) || len(c) > 64 {
			return definitionError("filter.categories must be signal category names")
		}
	}
	for _, typ := range s.Types {
		if !filterNameRe.MatchString(typ) || len(typ) > 128 {
			return definitionError("filter.types must be signal type names")
		}
	}
	for _, p := range s.Projects {
		if !p.Valid() {
			return definitionError("filter.projects must be project ids")
		}
	}
	s.Sources = sortedUnique(s.Sources)
	s.Categories = sortedUnique(s.Categories)
	s.Types = sortedUnique(s.Types)
	s.Projects = sortedUniqueProjects(s.Projects)
	return nil
}

// sortedUniqueProjects is sortedUnique for project ids: by GUID bytes (the order
// of a PostgreSQL uuid), nothing a person reads.
func sortedUniqueProjects(in []objectids.ProjectID) []objectids.ProjectID {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	slices.SortFunc(out, objectids.Compare[objectids.ProjectID])
	return slices.Compact(out)
}

func sortedUnique[T cmp.Ordered](in []T) []T {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}
