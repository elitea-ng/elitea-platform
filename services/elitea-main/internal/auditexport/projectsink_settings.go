package auditexport

// The platform settings of project sinks (ADR-0058 section 6 and decision
// 7, story E4.13a, issue 2400): the security_signals keys
// project_sinks_enabled, project_sink_identity_ceiling and
// project_sink_content_ceiling, read by the export on every pass and by the
// project sink service on every write.
//
// Each read is the saved value, else the chart's boot default, else the
// code default (off, pseudonymous, metadata). A value the save path would
// refuse reads as the default. A database without the configuration table
// reads the default; any other error fails the read, so a setting is never
// read wider than it is by accident.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

// ProjectSinkSettings are the platform settings of project sinks.
type ProjectSinkSettings struct {
	// Enabled lets project administrators add sinks, and lets the export
	// deliver to them.
	Enabled bool
	// IdentityCeiling is the most identified mode a project sink may have.
	IdentityCeiling string
	// ContentCeiling is the highest content level a project sink may have.
	ContentCeiling string
}

// projectSinkSettingsSQL reads the three keys ($1 section, $2 keys).
const projectSinkSettingsSQL = `SELECT key, value FROM centry.platform_config WHERE section = $1 AND key = ANY($2::text[])`

// ReadProjectSinkSettings reads the settings through db.
func ReadProjectSinkSettings(ctx context.Context, db RowsQuerier) (ProjectSinkSettings, error) {
	values := platformconfig.Values{}
	rows, err := db.Query(ctx, projectSinkSettingsSQL, signalconfig.SectionSecuritySignals, []string{
		signalconfig.KeySecuritySignalsProjectSinksEnabled,
		signalconfig.KeySecuritySignalsProjectSinkIdentityCeiling,
		signalconfig.KeySecuritySignalsProjectSinkContentCeiling,
	})
	switch {
	case platformconfig.UndefinedTable(err):
	case err != nil:
		return ProjectSinkSettings{}, fmt.Errorf("read the project sink settings: %w", err)
	default:
		for rows.Next() {
			var (
				key string
				raw []byte
			)
			if err := rows.Scan(&key, &raw); err != nil {
				rows.Close()
				return ProjectSinkSettings{}, fmt.Errorf("read the project sink settings: %w", err)
			}
			var decoded any
			if json.Unmarshal(raw, &decoded) == nil {
				values[key] = decoded
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil && !platformconfig.UndefinedTable(err) {
			return ProjectSinkSettings{}, fmt.Errorf("read the project sink settings: %w", err)
		}
	}
	s := signalconfig.SecuritySignalSettingsFromValues(values)
	return ProjectSinkSettings{
		Enabled: s.ProjectSinksEnabled, IdentityCeiling: s.ProjectSinkIdentityCeiling, ContentCeiling: s.ProjectSinkContentCeiling,
	}, nil
}

// projectSinkContentCeiling is the content ceiling of project sinks, read
// through a single-row querier (the relay's database).
func projectSinkContentCeiling(ctx context.Context, db RowQuerier) (string, error) {
	values := platformconfig.Values{}
	var raw []byte
	err := db.QueryRow(ctx, signalSettingSQL, signalconfig.SectionSecuritySignals, signalconfig.KeySecuritySignalsProjectSinkContentCeiling).Scan(&raw)
	switch {
	case errors.Is(err, pgx.ErrNoRows), platformconfig.UndefinedTable(err):
	case err != nil:
		return "", fmt.Errorf("read the project sink content ceiling: %w", err)
	default:
		var decoded any
		if json.Unmarshal(raw, &decoded) == nil {
			values[signalconfig.KeySecuritySignalsProjectSinkContentCeiling] = decoded
		}
	}
	return signalconfig.SecuritySignalSettingsFromValues(values).ProjectSinkContentCeiling, nil
}

// projectSinkIdentityCeiling is the identity ceiling of project sinks,
// read through a single-row querier.
func projectSinkIdentityCeiling(ctx context.Context, db RowQuerier) (string, error) {
	values := platformconfig.Values{}
	var raw []byte
	err := db.QueryRow(ctx, signalSettingSQL, signalconfig.SectionSecuritySignals, signalconfig.KeySecuritySignalsProjectSinkIdentityCeiling).Scan(&raw)
	switch {
	case errors.Is(err, pgx.ErrNoRows), platformconfig.UndefinedTable(err):
	case err != nil:
		return "", fmt.Errorf("read the project sink identity ceiling: %w", err)
	default:
		var decoded any
		if json.Unmarshal(raw, &decoded) == nil {
			values[signalconfig.KeySecuritySignalsProjectSinkIdentityCeiling] = decoded
		}
	}
	return signalconfig.SecuritySignalSettingsFromValues(values).ProjectSinkIdentityCeiling, nil
}

// lowerContentLevel is the lower of two content levels; an unknown level
// reads as metadata.
func lowerContentLevel(a, b string) string {
	ra, okA := contentLevelRank[a]
	rb, okB := contentLevelRank[b]
	if !okA || !okB {
		return ContentLevelMetadata
	}
	if rb < ra {
		return b
	}
	return a
}
