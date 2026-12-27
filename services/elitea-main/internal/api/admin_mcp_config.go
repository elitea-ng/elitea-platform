package api

// The Configuration facts of plan_update_configuration_section: the schema of a
// section, the stored values and the checks of a save are the route's own
// (internal/api/v2/admin), asked through their exported forms, so the plan and
// the page never hold two copies of a rule.

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type configFacts struct{ pool *pgxpool.Pool }

func newConfigFacts(pool *pgxpool.Pool) configFacts { return configFacts{pool: pool} }

func (configFacts) Section(id string) (adminmcp.ConfigSectionInfo, bool) {
	section, ok := admin.PlannedSection(id)
	if !ok {
		return adminmcp.ConfigSectionInfo{}, false
	}
	info := adminmcp.ConfigSectionInfo{ID: section.ID, Elsewhere: section.Elsewhere}
	for _, field := range section.Fields {
		info.Fields = append(info.Fields, adminmcp.ConfigField{Key: field.Key, Credential: field.Credential, Unavailable: field.Unavailable})
	}
	return info, true
}

func (f configFacts) Stored(ctx context.Context, id string) (map[string]any, error) {
	values, err := platformconfig.Load(ctx, f.pool, id)
	return map[string]any(values), err
}

func (configFacts) Merged(id string, stored map[string]any) map[string]any {
	return admin.MergedSection(id, stored)
}

func (configFacts) Check(id string, values, stored map[string]any) (int, string) {
	return admin.CheckSectionValues(id, values, stored)
}
