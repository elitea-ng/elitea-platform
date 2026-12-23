package admin

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/codingmeta"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

// codingClientsSection is the switchboard of the project MCP server and the
// model endpoint as resources of an `mcp` sign-in (ADR-0064 Amendment 2, A2.11,
// issue 4275). Everything is off on a new install and on an upgrade, and both
// resources read the section on every call (codingclients.Settings), so a
// switch takes effect at the next call on every replica.
//
// It is the global administrator's, like agentic_administration:
// required_permission and both halves of the pair are
// admin.auth.users.super_admin, which is seeded-only, so it is never a token
// scope and no admin MCP tool can change these settings. Every save is one
// config.changed security audit event; a save that turns a switch on, changes
// the issuer or lengthens a lifetime raises platform.control_disabled with the
// change kind agentic_admin_widened, in the same transaction. Turning a
// resource off revokes the sessions of that resource only.
func codingClientsSection() map[string]any {
	const section = codingclients.Section
	fields := []map[string]any{
		boolField(section, codingclients.KeyProjectMCPEnabled, "Project MCP server sign-in",
			"On: a coding client can sign in to a project's MCP server with an MCP sign-in. Off: no sign-in is issued "+
				"and the sessions it issued are revoked at once; turning it on again does not bring them back. Turning it "+
				"on is a dangerous change and is recorded as a widening."),
		boolField(section, codingclients.KeyModelEnabled, "Model endpoint sign-in",
			"On: a coding client can sign in to the model endpoint, billed to the project the person picks. Off: no "+
				"sign-in is issued and the sessions it issued are revoked at once; turning it on again does not bring "+
				"them back. Turning it on is a dangerous change and is recorded as a widening."),
		{
			"key":   codingclients.KeyProjectMCPIssuer,
			"type":  "string",
			"title": "Project MCP issuer",
			"description": "Whose sign-in the project MCP server accepts: this deployment's own (native) or the external " +
				"issuer of governed inbound MCP (governed_inbound, only on a deployment that has one). Changing it is a " +
				"dangerous change. Governed inbound MCP does not depend on any other setting here.",
			"section": section,
			"enum":    []string{string(codingmeta.IssuerNative), string(codingmeta.IssuerGovernedInbound)},
			"default": string(codingclients.BootState().Issuer),
		},
		boolField(section, codingclients.KeyDynamicRegistration, "Dynamic client registration",
			"Whether clients may register themselves. The setting is stored; the registration endpoint itself is not "+
				"available yet, so turning it on changes nothing today. Turning it on is a dangerous change and is "+
				"recorded as a widening."),
	}
	descriptions := map[string]string{
		codingclients.KeyConsentMaxAge: "How recently a person must have signed in to the browser to approve a client of " +
			"either endpoint. The administration endpoint keeps its 15 minutes.",
		codingclients.KeyProjectMCPIdleDays:    "Days without use after which a project MCP sign-in ends.",
		codingclients.KeyProjectMCPSessionDays: "The longest a project MCP sign-in lasts, whatever its use; after it the person signs in again.",
		codingclients.KeyModelIdleDays:         "Days without use after which a model endpoint sign-in ends.",
		codingclients.KeyModelSessionDays:      "The longest a model endpoint sign-in lasts, whatever its use; after it the person signs in again.",
	}
	// The console shows what is in force when nothing is saved: the boot flag's
	// default for the two switches, the boot value for the consent window. The
	// form compares its edit with these to ask a reason of exactly the saves
	// the server counts as widening.
	boot := codingclients.BootState()
	for _, field := range fields {
		switch field["key"] {
		case codingclients.KeyProjectMCPEnabled, codingclients.KeyModelEnabled:
			field["default"] = boot.DefaultOn && !boot.ForceOff
		}
	}
	for _, limit := range codingclients.Limits {
		def := limit.Default
		if limit.Key == codingclients.KeyConsentMaxAge {
			def = boot.ConsentMinutes()
		}
		fields = append(fields, map[string]any{
			"key":   limit.Key,
			"type":  "integer",
			"title": limit.Title,
			"description": fmt.Sprintf("%s From %d to %d %s; the default is %d. A sign-in already made keeps the lifetimes "+
				"it was made with. Lowering is always allowed; raising is a dangerous change; a value above %d is refused. "+
				"A time without use may not be longer than the longest a sign-in lasts.",
				descriptions[limit.Key], limit.Floor, limit.Ceiling, limit.Unit, def, limit.Ceiling),
			"section": section,
			"default": def,
			"minimum": limit.Floor,
			"maximum": limit.Ceiling,
		})
	}
	return map[string]any{
		"id":     section,
		"access": singleAccess(adminaccess.AreaPlatform, codingclients.Permission),
		"title":  "Coding clients",
		"description": "The one switchboard for coding clients that sign in to a project's MCP server or to the model " +
			"endpoint. Everything is off until a global administrator turns it on, and every change that widens access " +
			"is recorded as a security signal. Turning an endpoint off ends its sign-ins at once; the administration " +
			"endpoint and the other endpoint are not touched. Only global administrators can change this section, and " +
			"no administration tool can.",
		"order":               21,
		"icon":                "terminal",
		"always_visible":      true,
		"required_permission": codingclients.Permission,
		"fields":              fields,
	}
}

// codingClientsNotice says what the boot flag does on this deployment, above
// the form. "" when the flag has no opinion.
func codingClientsNotice() string {
	boot := codingclients.BootState()
	switch {
	case boot.ForceOff:
		return "The start-up setting " + codingmeta.EnabledEnv + " is false on this deployment, so the project MCP " +
			"server and the model endpoint stay closed whatever is saved here."
	case boot.DefaultOn:
		return "The start-up setting " + codingmeta.EnabledEnv + " is true on this deployment: the two sign-in switches " +
			"read as on until a value is saved here."
	}
	return ""
}

// codingClientsInvalid is a save the section refuses, with the sentence the
// administrator is shown. It is judged inside the save, against the stored
// section, because the idle-time rule compares two keys.
type codingClientsInvalid struct{ reason string }

func (e *codingClientsInvalid) Error() string { return e.reason }

// validateCodingClientsValues applies the ranges, the issuer choices and the
// idle-time rule. prior is the stored section.
func validateCodingClientsValues(section string, prior platformconfig.Values, values map[string]any) error {
	if section != codingclients.Section {
		return nil
	}
	if reason := codingclients.ValidateSave(prior, values, codingclients.BootState()); reason != "" {
		return &codingClientsInvalid{reason: reason}
	}
	return nil
}

// readCodingClientsPriorTx reads the section as stored before a save, under a
// transaction lock. nil for every other section.
func readCodingClientsPriorTx(ctx context.Context, tx pgx.Tx, section string) (platformconfig.Values, error) {
	if section != codingclients.Section {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('centry.platform_config:coding_clients'))`); err != nil {
		return nil, err
	}
	return platformconfig.LoadVia(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		return tx.Query(ctx, sql, args...)
	}, section)
}

// recordCodingClientsTx appends the save's config.changed event, which is
// marked agentic_admin_widened when the save widens anything.
func recordCodingClientsTx(ctx context.Context, tx pgx.Tx, section string, prior platformconfig.Values, values map[string]any, author string) error {
	if section != codingclients.Section {
		return nil
	}
	return signalconfig.RecordCodingClientsConfigChangeTx(ctx, tx, prior, values, codingclients.BootState(),
		markdownImagesPrincipal(ctx, author))
}

// errCodingClientsReasonRequired refuses a save that widens the section and
// carries no reason code.
var errCodingClientsReasonRequired = errors.New("a save that widens coding clients needs a reason_code")

// requireCodingClientsReason is the handler half of the reason check of this
// section (adminaccess.ReasonInHandler): the outcome is the classifier's, from
// the stored row and the save. A save that only narrows or keeps the settings
// asks for none.
func requireCodingClientsReason(ctx context.Context, section string, prior platformconfig.Values, values map[string]any) error {
	if section != codingclients.Section {
		return nil
	}
	widening := codingclients.WideningOfSave(prior, values, codingclients.BootState())
	outcome := adminaccess.CodingClientsAction(widening.Widened())
	if outcome != adminaccess.OutcomeNarrow && audit.ReasonCodeFromContext(ctx) == "" {
		return errCodingClientsReasonRequired
	}
	return nil
}
