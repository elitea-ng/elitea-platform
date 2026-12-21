package admin

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

// agenticAdministrationSection is the switchboard of agentic administration
// (ADR-0064 section 9, issue 3809). Everything is off on a new install and on
// an upgrade: the endpoint, the assistant panel and every apply read this
// section on each call (agenticadmin.Settings), so a switch takes effect at
// the next call.
//
// It is the global administrator's: required_permission and both halves of the
// pair are admin.auth.users.super_admin, which is seeded-only, so it is never
// a token scope and no admin MCP tool can change these settings. It has no
// list of clients (ADR-0064 Amendment 1): which MCP clients may sign in is the
// set of enabled `mcp`-kind native clients. Every save is one config.changed
// security audit event; a save that turns a switch on or raises a limit raises
// platform.control_disabled with the change kind agentic_admin_widened, at
// the severity of the registry, in the same transaction.
func agenticAdministrationSection() map[string]any {
	const section = agenticadmin.Section
	fields := []map[string]any{
		boolField(section, agenticadmin.KeyEnabled, "Enable agentic administration",
			"Off: the administration endpoint answers 404 and the assistant panel is hidden. Turning it on is a "+
				"dangerous change and is recorded as a widening."),
		boolField(section, agenticadmin.KeyWritesEnabled, "Allow plans (writes)",
			"Off: only read tools exist. On: clients can prepare plans that a person then applies. Turning it on "+
				"is a critical change."),
		boolField(section, agenticadmin.KeyAssistantEnabled, "Enable the assistant panel",
			"The administration assistant in the console. It needs agentic administration to be enabled."),
		boolField(section, agenticadmin.KeyCriticalInClient, "Apply critical plans from a client",
			"Off: critical plans are applied in the console only. Steps that are console-only are never "+
				"affected. It needs plans (writes) to be allowed. Turning it on is a critical change."),
		boolField(section, agenticadmin.KeyPersonalDataExternal, "Personal data for external models and clients",
			"Allow external clients, and the assistant when its model is external, to call reads that return "+
				"personal data."),
		{
			"key":   agenticadmin.KeyAssistantModel,
			"type":  "string",
			"title": "Assistant model",
			"description": "The model the assistant uses. Empty uses the deployment's default model. The platform " +
				"never decides whether a model is internal: say so with the next setting.",
			"section": section,
			"default": "",
		},
		boolField(section, agenticadmin.KeyAssistantModelInternal, "The assistant model is internal",
			"Mark the model above as running inside this deployment. It is never detected automatically; "+
				"marking an external model internal sends personal data outside, so turning it on is a dangerous "+
				"change."),
	}
	descriptions := map[string]string{
		agenticadmin.KeyPlansPerHour:   "The most plans one person's client may prepare in an hour.",
		agenticadmin.KeyAppliesPerHour: "The most plans one person may apply in an hour.",
		agenticadmin.KeyReadsPerHour:   "The most read calls one person's client may make in an hour.",
		agenticadmin.KeyPendingPerPerson: "The most plans one person may have waiting at once. It can be " +
			"lowered, never raised past the default.",
		agenticadmin.KeyPendingPerDeployment: "The most plans this deployment may have waiting at once. It can " +
			"be lowered, never raised past the default.",
	}
	for _, limit := range agenticadmin.Limits {
		fields = append(fields, map[string]any{
			"key":   limit.Key,
			"type":  "integer",
			"title": limit.Title,
			"description": fmt.Sprintf("%s From %d to %d; the default is %d. Lowering a limit is always allowed; "+
				"raising one is a dangerous change; a value above %d is refused.",
				descriptions[limit.Key], limit.Floor, limit.Ceiling, limit.Default, limit.Ceiling),
			"section": section,
			"default": limit.Default,
			"minimum": limit.Floor,
			"maximum": limit.Ceiling,
		})
	}
	return map[string]any{
		"id":     section,
		"access": singleAccess(adminaccess.AreaPlatform, agenticadmin.Permission),
		"title":  "Agentic Administration",
		"description": "The one switchboard for administering this deployment through an MCP client or the " +
			"assistant. Everything is off until a global administrator turns it on, and every change that widens " +
			"access is recorded as a security signal. An environment flag (" + agenticadmin.ForceOffEnv +
			") can force the whole surface off whatever this section says. Only global administrators can change " +
			"this section, and no administration tool can.",
		"order":               20,
		"icon":                "admin_panel_settings",
		"always_visible":      true,
		"required_permission": agenticadmin.Permission,
		"fields":              fields,
	}
}

func boolField(section, key, title, description string) map[string]any {
	return map[string]any{
		"key":         key,
		"type":        "boolean",
		"title":       title,
		"description": description,
		"section":     section,
		"default":     false,
	}
}

// validateAgenticAdministrationValues applies the ceilings of the limits and
// the model name's bounds.
func validateAgenticAdministrationValues(section string, values map[string]any) string {
	if section != agenticadmin.Section {
		return ""
	}
	return agenticadmin.ValidateValues(values)
}

// readAgenticAdministrationPriorTx reads the section as stored before a save,
// under a transaction lock. nil for every other section.
func readAgenticAdministrationPriorTx(ctx context.Context, tx pgx.Tx, section string) (platformconfig.Values, error) {
	if section != agenticadmin.Section {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('centry.platform_config:agentic_administration'))`); err != nil {
		return nil, err
	}
	return platformconfig.LoadVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		return tx.Query(ctx, sql, args...)
	}, section)
}

// recordAgenticAdministrationTx appends the save's config.changed event, which
// is marked agentic_admin_widened when the save widens anything.
func recordAgenticAdministrationTx(ctx context.Context, tx pgx.Tx, section string, prior platformconfig.Values, values map[string]any, author string) error {
	if section != agenticadmin.Section {
		return nil
	}
	return signalconfig.RecordAgenticAdministrationConfigChangeTx(ctx, tx, prior, values, markdownImagesPrincipal(ctx, author))
}

// errAgenticReasonRequired refuses a save that widens the section and carries
// no reason code.
var errAgenticReasonRequired = errors.New("a save that widens agentic administration needs a reason_code")

// requireAgenticReason is the handler half of the reason check of this
// section (adminaccess.ReasonInHandler): the outcome is the classifier's, from
// the stored row and the save, and the dangerous and critical outcomes ask
// for the reason code the middleware read. A save that only narrows or keeps
// the settings asks for none.
func requireAgenticReason(ctx context.Context, section string, prior platformconfig.Values, values map[string]any) error {
	if section != agenticadmin.Section {
		return nil
	}
	widening := agenticadmin.WideningOfSave(prior, values)
	outcome := adminaccess.AgenticAdministrationAction(widening.Widened(), widening.Critical)
	if outcome != adminaccess.OutcomeNarrow && audit.ReasonCodeFromContext(ctx) == "" {
		return errAgenticReasonRequired
	}
	return nil
}
