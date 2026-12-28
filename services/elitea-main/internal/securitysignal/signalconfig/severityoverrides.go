package signalconfig

// Severity overrides (ADR-0058 decision 2, "Severity per event", and
// decision 8; story E0.10a, issue 2337).
//
// A registry type's default severity is a table of rows keyed by the
// disposition and, for a few types, one named attribute. An override names
// the type and either one row or all rows:
//
//	access.authz_denied=high                                 all rows
//	access.escalation_refused:rejected=high                  the AnyValue row of rejected
//	access.escalation_refused:rejected:role_self_escalation=critical   one exact row
//
// The row key is the disposition for a type without an attribute and for
// the AnyValue row of a type with one, and "disposition:value" for a row of
// one value. A one-row override wins over an all-rows override of the same
// type.
//
// The layers: the registry value, then the platform override, then the
// project override. The platform can raise or lower a row, except that a
// floor type's row never goes below its registry value. A project can only
// raise: its row is refused at write time below the platform's effective
// value, and at read time the effective value is the higher of the two, so a
// later platform raise above it wins and a project never ends up lower than
// the platform.

import (
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// SeverityOverride is one override: a type, a row key ("" for all rows)
// and the severity.
type SeverityOverride struct {
	Type     string
	RowKey   string
	Severity securitysignal.Severity
}

// String is the entry form of the section.
func (o SeverityOverride) String() string {
	if o.RowKey == "" {
		return o.Type + "=" + string(o.Severity)
	}
	return o.Type + ":" + o.RowKey + "=" + string(o.Severity)
}

// ProjectSeverityOverride is one row of the project override store
// (elitea_runtime.security_signal_project_settings).
type ProjectSeverityOverride struct {
	ProjectID objectids.ProjectID
	SeverityOverride
	UpdatedBy string
	UpdatedAt time.Time
}

// ErrInvalidSeverityOverride refuses an override.
var ErrInvalidSeverityOverride = errors.New("invalid severity override")

// ParseSeverityOverride reads one entry "type[:disposition[:value]]=severity".
// Errors name the part that is wrong, never the whole entry.
func ParseSeverityOverride(entry string) (SeverityOverride, error) {
	if len(entry) > maxSeverityOverrideEntryBytes {
		return SeverityOverride{}, fmt.Errorf("is longer than %d bytes", maxSeverityOverrideEntryBytes)
	}
	target, severity, ok := strings.Cut(strings.TrimSpace(entry), "=")
	if !ok {
		return SeverityOverride{}, errors.New(`needs the form "type[:disposition[:value]]=severity"`)
	}
	o := SeverityOverride{Severity: securitysignal.Severity(strings.TrimSpace(severity))}
	if !o.Severity.Valid() {
		return SeverityOverride{}, errors.New("has a severity that is not info, low, medium, high or critical")
	}
	parts := strings.Split(strings.TrimSpace(target), ":")
	if len(parts) > 3 {
		return SeverityOverride{}, errors.New(`has more than "type:disposition:value" before "="`)
	}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
		if parts[i] == "" {
			return SeverityOverride{}, errors.New(`has an empty part before "="`)
		}
	}
	o.Type, o.RowKey = parts[0], strings.Join(parts[1:], ":")
	return o, nil
}

// severityRowKey is the key of one registry row.
func severityRowKey(row securitysignal.SeverityRow) string {
	if row.Value == securitysignal.AnyValue {
		return string(row.Disposition)
	}
	return string(row.Disposition) + ":" + row.Value
}

// SeverityRowKeys are a type's row keys, in registry order.
func SeverityRowKeys(t securitysignal.Type) []string {
	out := make([]string, 0, len(t.Severity))
	for _, row := range t.Severity {
		out = append(out, severityRowKey(row))
	}
	return out
}

// eventRowKey is the row one event of the type falls in: the exact value
// row, else the AnyValue row of its disposition.
func eventRowKey(t securitysignal.Type, disposition securitysignal.Disposition, value string) string {
	if t.Attribute != nil && value != securitysignal.AnyValue {
		for _, row := range t.Severity {
			if row.Disposition == disposition && row.Value == value {
				return severityRowKey(row)
			}
		}
	}
	return string(disposition)
}

// affectedRows are the rows an override changes.
func affectedRows(reg *securitysignal.Registry, o SeverityOverride) (securitysignal.Type, []securitysignal.SeverityRow, error) {
	t, ok := reg.Lookup(o.Type)
	if !ok {
		return t, nil, fmt.Errorf("%w: type %q is not registered", ErrInvalidSeverityOverride, o.Type)
	}
	if o.RowKey == "" {
		return t, t.Severity, nil
	}
	for _, row := range t.Severity {
		if severityRowKey(row) == o.RowKey {
			return t, []securitysignal.SeverityRow{row}, nil
		}
	}
	return t, nil, fmt.Errorf("%w: %s has no row %q; its rows are %s", ErrInvalidSeverityOverride,
		o.Type, o.RowKey, strings.Join(SeverityRowKeys(t), ", "))
}

// ValidatePlatformOverrides checks a platform list: every type and row is
// registered, no type and row repeats, and no floor-type row goes below its
// registry value. It returns the index of the first refused entry.
func ValidatePlatformOverrides(reg *securitysignal.Registry, overrides []SeverityOverride) (int, error) {
	seen := map[overrideKey]bool{}
	for i, o := range overrides {
		_, rows, err := affectedRows(reg, o)
		if err != nil {
			return i, err
		}
		key := overrideKey{o.Type, o.RowKey}
		if seen[key] {
			return i, fmt.Errorf("%w: %s repeats an earlier entry", ErrInvalidSeverityOverride, key)
		}
		seen[key] = true
		if securitysignal.IsFloorType(o.Type) {
			for _, row := range rows {
				if o.Severity.Rank() < row.Severity.Rank() {
					return i, fmt.Errorf("%w: %s is a floor type: row %q cannot go below its default %s",
						ErrInvalidSeverityOverride, o.Type, severityRowKey(row), row.Severity)
				}
			}
		}
	}
	return 0, nil
}

type overrideKey struct{ typ, row string }

func (k overrideKey) String() string {
	if k.row == "" {
		return k.typ
	}
	return k.typ + ":" + k.row
}

// SeverityOverrideSet is the platform overrides and every project's, read
// once (SeverityOverrideCache) and applied to each signal in memory.
type SeverityOverrideSet struct {
	registry *securitysignal.Registry
	platform map[overrideKey]securitysignal.Severity
	projects map[objectids.ProjectID]map[overrideKey]securitysignal.Severity
	// recording is what ingest applies of the section besides the
	// severities (the cache sets it from the same read).
	recording securitysignal.RecordingSettings
}

// NewSeverityOverrideSet builds the set. Entries the registry does not know
// (a type a later release retired, a hand-written row) are skipped, as is a
// floor-type row below its default: they never change a severity.
func NewSeverityOverrideSet(reg *securitysignal.Registry, platform []SeverityOverride, projects []ProjectSeverityOverride) *SeverityOverrideSet {
	if reg == nil {
		reg = securitysignal.Builtin()
	}
	s := &SeverityOverrideSet{
		registry: reg,
		platform: map[overrideKey]securitysignal.Severity{},
		projects: map[objectids.ProjectID]map[overrideKey]securitysignal.Severity{},
	}
	for _, o := range platform {
		if _, err := ValidatePlatformOverrides(reg, []SeverityOverride{o}); err == nil {
			s.platform[overrideKey{o.Type, o.RowKey}] = o.Severity
		}
	}
	for _, p := range projects {
		if _, _, err := affectedRows(reg, p.SeverityOverride); err != nil || !p.ProjectID.Valid() || !p.Severity.Valid() {
			continue
		}
		rows := s.projects[p.ProjectID]
		if rows == nil {
			rows = map[overrideKey]securitysignal.Severity{}
			s.projects[p.ProjectID] = rows
		}
		rows[overrideKey{p.Type, p.RowKey}] = p.Severity
	}
	return s
}

func lookupLayer(layer map[overrideKey]securitysignal.Severity, typ, row string) (securitysignal.Severity, bool) {
	if sev, ok := layer[overrideKey{typ, row}]; ok {
		return sev, true
	}
	sev, ok := layer[overrideKey{typ, ""}]
	return sev, ok
}

// PlatformSeverity is the registry value of one event's row and the value
// after the platform override.
func (s *SeverityOverrideSet) PlatformSeverity(signalType string, disposition securitysignal.Disposition, value string) (def, effective securitysignal.Severity, err error) {
	t, ok := s.registry.Lookup(signalType)
	if !ok {
		return "", "", fmt.Errorf("%w: %s", securitysignal.ErrUnknownType, signalType)
	}
	def, err = t.DefaultSeverity(disposition, value)
	if err != nil {
		return "", "", err
	}
	effective = def
	if sev, ok := lookupLayer(s.platform, signalType, eventRowKey(t, disposition, value)); ok {
		if !securitysignal.IsFloorType(signalType) || sev.Rank() >= def.Rank() {
			effective = sev
		}
	}
	return def, effective, nil
}

// EffectiveSeverity is the severity of one event: the registry value, then
// the platform override, then the project override where it is higher.
// the zero project id is the platform partition, which has no project overrides.
func (s *SeverityOverrideSet) EffectiveSeverity(signalType string, disposition securitysignal.Disposition, value string, projectID objectids.ProjectID) (securitysignal.Severity, error) {
	t, ok := s.registry.Lookup(signalType)
	if !ok {
		return "", fmt.Errorf("%w: %s", securitysignal.ErrUnknownType, signalType)
	}
	_, effective, err := s.PlatformSeverity(signalType, disposition, value)
	if err != nil {
		return "", err
	}
	if projectID.Valid() {
		if sev, ok := lookupLayer(s.projects[projectID], signalType, eventRowKey(t, disposition, value)); ok && sev.Rank() > effective.Rank() {
			effective = sev
		}
	}
	return effective, nil
}

// CheckProjectOverride refuses a project override of an unknown type or
// row, or one below the platform's effective value of any row it changes.
func (s *SeverityOverrideSet) CheckProjectOverride(o SeverityOverride) error {
	if !o.Severity.Valid() {
		return fmt.Errorf("%w: severity %q is not info, low, medium, high or critical", ErrInvalidSeverityOverride, o.Severity)
	}
	_, rows, err := affectedRows(s.registry, o)
	if err != nil {
		return err
	}
	for _, row := range rows {
		_, platform, err := s.PlatformSeverity(o.Type, row.Disposition, row.Value)
		if err != nil {
			return err
		}
		if o.Severity.Rank() < platform.Rank() {
			return fmt.Errorf("%w: a project can only raise a severity: %s row %q is %s on the platform",
				ErrInvalidSeverityOverride, o.Type, severityRowKey(row), platform)
		}
	}
	return nil
}

// ProjectOverrideCount is the number of rows a project holds.
func (s *SeverityOverrideSet) ProjectOverrideCount(projectID objectids.ProjectID) int {
	return len(s.projects[projectID])
}

// HasProjectOverride reports whether the project already holds the row.
func (s *SeverityOverrideSet) HasProjectOverride(projectID objectids.ProjectID, o SeverityOverride) bool {
	_, ok := s.projects[projectID][overrideKey{o.Type, o.RowKey}]
	return ok
}
