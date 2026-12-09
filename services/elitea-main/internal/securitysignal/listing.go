package securitysignal

import (
	"encoding/json"
	"fmt"
)

// ListingPath is the published listing of the registry, relative to the
// repository root. It sits next to the envelope schema so a SIEM team reads
// both from one place; the registry test keeps it equal to the registry.
const ListingPath = "libs/jsonschema/audit/v1/signal-taxonomy.json"

// Listing is the published, machine-readable form of the registry.
type Listing struct {
	TaxonomyVersion string            `json:"taxonomy_version"`
	DefaultWindowS  int64             `json:"default_window_seconds"`
	Types           []ListingType     `json:"types"`
	Detectors       []ListingDetector `json:"detectors"`
}

// ListingType is one type of the listing.
type ListingType struct {
	Type         string               `json:"type"`
	Category     string               `json:"category"`
	Title        string               `json:"title"`
	Dispositions []Disposition        `json:"dispositions"`
	Attribute    string               `json:"severity_attribute,omitempty"`
	Values       []string             `json:"severity_attribute_values,omitempty"`
	Severity     []ListingSeverityRow `json:"default_severity"`
	Floor        bool                 `json:"floor"`
	// WindowS and WindowKey are 0 and "" for a type that never coalesces.
	WindowS    int64     `json:"window_seconds"`
	WindowKey  WindowKey `json:"window_key,omitempty"`
	NoCoalesce bool      `json:"no_coalesce,omitempty"`
	// DedupLabels are the label prefixes in the type's dedup key (taxonomy
	// 1.14.0).
	DedupLabels []string `json:"dedup_labels,omitempty"`
	Retired     bool     `json:"retired,omitempty"`
	// Uncounted is true for a type no detection rule counts (taxonomy
	// 1.13.0).
	Uncounted bool `json:"uncounted,omitempty"`
}

// ListingSeverityRow is one severity row; an absent value is every value
// without a row of its own.
type ListingSeverityRow struct {
	Disposition Disposition `json:"disposition"`
	Value       string      `json:"value,omitempty"`
	Severity    Severity    `json:"severity"`
}

// ListingDetector is one declared detector.
type ListingDetector struct {
	Component  string     `json:"component"`
	Name       string     `json:"name"`
	Confidence Confidence `json:"confidence"`
}

// Listing builds the published listing.
func (r *Registry) Listing() Listing {
	out := Listing{
		TaxonomyVersion: TaxonomyVersion,
		DefaultWindowS:  int64(DefaultWindow.Seconds()),
		Types:           []ListingType{},
		Detectors:       []ListingDetector{},
	}
	for _, t := range r.Types() {
		lt := ListingType{
			Type: t.Name, Category: t.Category(), Title: t.Title,
			Dispositions: t.Dispositions, Floor: IsFloorType(t.Name),
			WindowS: int64(t.EffectiveWindow().Seconds()), WindowKey: t.EffectiveKey(),
			Retired: t.Retired, NoCoalesce: t.NoCoalesce, Uncounted: t.Uncounted,
			DedupLabels: t.DedupLabels,
		}
		if t.NoCoalesce {
			lt.WindowS, lt.WindowKey = 0, ""
		}
		if t.Attribute != nil {
			lt.Attribute, lt.Values = t.Attribute.Name, t.Attribute.Values
		}
		for _, row := range t.Severity {
			lt.Severity = append(lt.Severity, ListingSeverityRow(row))
		}
		out.Types = append(out.Types, lt)
	}
	for _, d := range r.Detectors() {
		out.Detectors = append(out.Detectors, ListingDetector(d))
	}
	return out
}

// ListingJSON is the listing as the published file holds it: indented, with
// a final newline.
func (r *Registry) ListingJSON() ([]byte, error) {
	raw, err := json.MarshalIndent(r.Listing(), "", "  ")
	if err != nil {
		return nil, fmt.Errorf("security signal listing: %w", err)
	}
	return append(raw, '\n'), nil
}
