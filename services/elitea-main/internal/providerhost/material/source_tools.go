package material

// A provider agent calling its SOURCE toolkits' read-only tools back through
// the platform (ADR-0027 P4, Inventory `investigate`).
//
// The engine calls `POST /api/v2/elitea_core/test_tool/prompt_lib/{p}/{t}`
// with the callback bearer minted for its invocation. That route takes
// `models.applications.tool.patch` — an EDIT of the toolkit — so a user who may
// chat but not edit toolkits got 403 on every source call. Owner decision:
// let the invocation's own grant through, and nothing else.
//
// TWO HALVES, and both are needed:
//
//   - the MINT records what the token is for (SourceRewriter.GrantRewriteFor):
//     the provider, the tool, the invoking toolkit and the source toolkits its
//     `sources` list names, in elitea_identity.callback_token_grant. A token's
//     name is no evidence — any user can make a PAT with any name — so the
//     record is the only thing that separates a callback bearer from a PAT;
//
//   - the GATE (SourceToolGate) admits a test_tool call with the chat-time
//     execute permission instead of patch only when the AUTHENTICATING token
//     carries such a record for this project, this caller, this toolkit, is
//     unexpired, and the tool is read-only by the engine's own rule. Every
//     other request — a session, a PAT, a callback token for another tool,
//     project or toolkit, a write tool, a body the gate cannot read — takes
//     the route's ordinary gate unchanged.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// GrantRecorder writes what a callback token was minted for
// (*repos.CallbackTokenGrants).
type GrantRecorder interface {
	Record(ctx context.Context, grant repos.CallbackTokenGrant) error
}

// SourceToolGrants reads it back (*repos.CallbackTokenGrants).
type SourceToolGrants interface {
	AdmitsSourceTool(ctx context.Context, projectID objectids.ProjectID, userID, tokenID int64, toolkitID objectids.ToolkitID, provider, tool string) (bool, error)
}

var (
	_ GrantRecorder    = (*repos.CallbackTokenGrants)(nil)
	_ SourceToolGrants = (*repos.CallbackTokenGrants)(nil)
)

// GrantRewriteFor is the RewriteFor of the grant-only tools: each gets the
// callback block (CallbackOnly), and sourceTool's grant is also RECORDED with
// the invoking toolkit's source toolkits, so its bearer may call their
// read-only tools (SourceToolGate). sourceTool must be one of tools.
func (rw SourceRewriter) GrantRewriteFor(sourceTool string, tools ...string) func(toolkitName, toolName string) Rewriter {
	plain := CallbackOnly(rw.Provider, rw.Minter, rw.Reasoning, rw.CallbackBase, rw.Lifetime)
	recorded := rw.recordedGrant(sourceTool)
	return func(_, toolName string) Rewriter {
		switch {
		case toolName == sourceTool && slices.Contains(tools, toolName):
			return recorded
		case slices.Contains(tools, toolName):
			return plain
		}
		return nil
	}
}

// SourceReadTools read the invoking toolkit's SOURCE files directly (#4008):
// Inventory's `inventory_search` read_file and search_code, which were tools
// inside investigate only (#3974). The engine reads the same field names
// (services/elitea-inventory-engine/src/files.rs).
var SourceReadTools = []string{"read_file", "search_code"}

// ToolRewriteFor is GrantRewriteFor(sourceTool, grantTools...) with the
// source READ tools (ReadRewrite, #4008) beside it: a tool in readTools, or
// in familyReadTools of the invoking toolkit family, gets the expanded
// sources alone. familyReadTools names a tool that reads sources in one
// family only (Inventory's get_entity_content on inventory_search, which the
// `inventory` family serves graph-only).
func (rw SourceRewriter) ToolRewriteFor(sourceTool string, grantTools, readTools []string, familyReadTools map[string][]string) func(toolkitName, toolName string) Rewriter {
	grants := rw.GrantRewriteFor(sourceTool, grantTools...)
	read := rw.ReadRewrite()
	return func(toolkitName, toolName string) Rewriter {
		if slices.Contains(readTools, toolName) || slices.Contains(familyReadTools[toolkitName], toolName) {
			return read
		}
		return grants(toolkitName, toolName)
	}
}

func (rw SourceRewriter) recordedGrant(tool string) Rewriter {
	return func(ctx context.Context, body io.Reader, projectID objectids.ProjectID, userID int64) ([]byte, Grant, error) {
		envelope, err := Read(body)
		if err != nil {
			return nil, Grant{}, err
		}
		project, projectOK := NarrowRowID(projectID.Int64())
		user, userOK := NarrowRowID(userID)
		if !projectOK || !userOK {
			return nil, Grant{}, fmt.Errorf("%w: project %d user %d is out of range",
				ErrSourceRefused, projectID, userID)
		}
		// The model first: a refused model opens no vault.
		model, err := SettleModel(ctx, envelope, availabilityFor(rw.Reasoning, rw.Minter), projectID)
		if err != nil {
			return nil, Grant{}, err
		}
		owner, sources, rows, err := rw.grantSources(ctx, envelope, project)
		if err != nil {
			return nil, Grant{}, err
		}
		if err := rw.expandForReads(ctx, envelope, project, user, sources, rows); err != nil {
			return nil, Grant{}, err
		}
		// The token after the reads, as everywhere: a refused read leaves no
		// bearer behind.
		rewritten, grant, err := settleAs(ctx, envelope, rw.Minter, rw.Reasoning,
			rw.Provider, rw.CallbackBase, rw.Lifetime, projectID, userID, model)
		if err != nil || owner == 0 {
			// No invoking toolkit named: the bearer reaches the model and
			// nothing else; source calls take the route's ordinary gate.
			return rewritten, grant, err
		}
		if rw.Grants == nil {
			return nil, grant, fmt.Errorf("%w: no grant recorder", ErrSourceUnavailable)
		}
		if err := rw.Grants.Record(ctx, repos.CallbackTokenGrant{
			TokenUUID: grant.UUID, OwnerID: userID, ProjectID: projectID,
			Provider: rw.Provider, Tool: tool,
			OwnerToolkitID: objectids.ToolkitIDFromInt64(int64(owner)), SourceToolkitIDs: toolkitIDsOf(sources),
		}); err != nil {
			// Returned WITH the grant, so the handler revokes the bearer.
			return nil, grant, fmt.Errorf("%w: %s", ErrSourceUnavailable, err)
		}
		return rewritten, grant, nil
	}
}

// ExpandedSourcesField is where the recorded tool's sources (Inventory's
// investigate; GrantRewriteFor) arrive, expanded, for the engine's own file
// reads (#3974). The engine reads the same name
// (services/elitea-inventory-engine/src/files.rs, EXPANDED_SOURCES).
const ExpandedSourcesField = "expanded_sources"

// expandForReads writes ExpandedSourcesField for one invocation (#3974):
// every source the grant names, expanded exactly as run_ingestion's sources
// are (type allowed, egress, then decrypt; Decorate applied), or an empty
// list. It expands the rows grantSources already read, so a grant costs no
// toolkit read beyond the cap; each expanded source costs its two settings
// resolutions, as a run's does. It lives in memory for this call only. Only
// the facade writes it: a caller's copy in the tool's arguments is dropped,
// and the configuration's is overwritten. A source that cannot be expanded
// is listed with the reason (never the underlying error, which may name a
// configuration detail), so the engine can say why it cannot read it; one
// refused source does not refuse the question. The caller checks the model
// first, so a refused model opens no vault.
func (rw SourceRewriter) expandForReads(
	ctx context.Context, envelope *Envelope, project, user int32, sources []int32, rows grantRows,
) error {
	if err := envelope.DropToolParameter(ExpandedSourcesField); err != nil {
		return err
	}
	expanded := []map[string]any{}
	for _, id := range sources {
		row := rows.sources[id]
		source, err := rw.Expander.expandRow(ctx, project, user, id, row)
		if err != nil {
			expanded = append(expanded, refusedSource(id, row, err))
			continue
		}
		if rw.Decorate != nil {
			rw.Decorate(source, rows.owner, nil, id)
		}
		expanded = append(expanded, source)
	}
	return envelope.Set(ExpandedSourcesField, expanded)
}

// refusedSource is a source the engine is told it cannot read, and why.
func refusedSource(id int32, row repos.CurrentToolkit, err error) map[string]any {
	entry := map[string]any{"toolkit_id": id, "type": row.Type, "error": expandRefusal(err)}
	if row.Name != nil {
		entry["name"] = *row.Name
	}
	return entry
}

// expandRefusal names a refused expansion without its error text.
func expandRefusal(err error) string {
	switch {
	case errors.Is(err, ErrEgressRefused):
		return "this deployment may not reach that repository host (the Git host allowlist refuses it)"
	case errors.Is(err, ErrSourceNotAdmitted):
		return "it is not one of this Inventory toolkit's sources"
	case errors.Is(err, ErrSourceRefused):
		return "this deployment does not allow this source type to be read"
	default:
		return "its credentials could not be resolved"
	}
}

// grantSources reads the invoking toolkit (OwnerField, where the host reads
// it: configuration first, then the tool's and the toolkit's parameters) and
// the source toolkits its own list names whose type this facade could ever
// have ingested. 0 means the body names no invoking toolkit.
func (rw SourceRewriter) grantSources(
	ctx context.Context, envelope *Envelope, project int32,
) (int32, []int32, grantRows, error) {
	rows := grantRows{sources: map[int32]repos.CurrentToolkit{}}
	tool, err := envelope.ToolParameters()
	if err != nil {
		return 0, nil, rows, err
	}
	encoded := firstPresent(envelope.Configuration()[rw.OwnerField], tool[rw.OwnerField],
		envelope.Parameters()[rw.OwnerField])
	if encoded == nil {
		return 0, nil, rows, nil
	}
	owner, err := RowID(encoded, rw.OwnerField)
	if err != nil {
		return 0, nil, rows, err
	}
	toolkits := rw.Expander.Toolkits
	if toolkits == nil {
		return 0, nil, rows, ErrSourceUnavailable
	}
	row, err := toolkits.Get(ctx, objectids.ProjectIDFromInt64(int64(project)), objectids.ToolkitIDFromInt64(int64(owner)))
	if err != nil {
		return 0, nil, rows, toolkitError(err, objectids.ToolkitIDFromInt64(int64(owner)))
	}
	if key, references := rw.OwnerReferences[strings.ToLower(row.Type)]; references {
		// The invoking toolkit names the one whose sources it reads (#4008):
		// one hop, never a chain, and a reference that names nothing usable
		// expands no source rather than the referencing row's own settings.
		referenced, ok := referencedRowID(ObjectOf(row.Settings)[key])
		if !ok || referenced == owner {
			return 0, []int32{}, rows, nil
		}
		row, err = toolkits.Get(ctx, objectids.ProjectIDFromInt64(int64(project)), objectids.ToolkitIDFromInt64(int64(referenced)))
		if err != nil {
			return 0, nil, rows, toolkitError(err, objectids.ToolkitIDFromInt64(int64(referenced)))
		}
		// The referenced row must be a toolkit that owns sources of this
		// provider (OwnerReferenceTypes): any other row's `sources` list is
		// not one the toolkit owner attached to the provider.
		if _, chained := rw.OwnerReferences[strings.ToLower(row.Type)]; chained ||
			!slices.Contains(rw.OwnerReferenceTypes, strings.ToLower(row.Type)) {
			return 0, []int32{}, rows, nil
		}
		owner = referenced
	}
	rows.owner = ObjectOf(row.Settings)
	list, _ := rows.owner[rw.Expander.SourcesField].([]any)
	sources := []int32{}
	lookups := 0
	for _, entry := range list {
		id, ok := RowIDOf(entry)
		if !ok || id == owner || slices.Contains(sources, id) {
			continue
		}
		// One read per listed source (the reader has no by-ids read), so the
		// list is bounded: a sources list past the cap is cut, not looked up
		// without limit on the request path.
		if lookups++; lookups > maxGrantSourceLookups {
			break
		}
		source, err := toolkits.Get(ctx, objectids.ProjectIDFromInt64(int64(project)), objectids.ToolkitIDFromInt64(int64(id)))
		if err != nil {
			if isToolkitAbsent(err) {
				continue
			}
			return 0, nil, rows, toolkitError(err, objectids.ToolkitIDFromInt64(int64(id)))
		}
		if _, known := rw.Expander.Kinds[strings.ToLower(source.Type)]; known &&
			allowed(rw.Expander.Allowed, source.Type) {
			sources = append(sources, id)
			rows.sources[id] = source
		}
	}
	return owner, sources, rows, nil
}

// referencedRowID reads a toolkit reference setting: an id, or the object a
// facade expanded it to (`{"id": …}`).
func referencedRowID(value any) (int32, bool) {
	if object, ok := value.(map[string]any); ok {
		return RowIDOf(object["id"])
	}
	return RowIDOf(value)
}

// ReadRewrite is the rewrite of the source READ tools (#4008: Inventory's
// `read_file` and `search_code`): the invoking toolkit's sources, expanded
// into ExpandedSourcesField exactly as for `investigate` (admitted toolkit,
// allowed type, egress allowlist, then decrypt; a caller's copy dropped),
// for this invocation only, and nothing else. They call no model, so no
// callback bearer is minted and no grant is recorded: the engine reads the
// files itself with each source's own credential and stores nothing.
func (rw SourceRewriter) ReadRewrite() Rewriter {
	return func(ctx context.Context, body io.Reader, projectID objectids.ProjectID, userID int64) ([]byte, Grant, error) {
		envelope, err := Read(body)
		if err != nil {
			return nil, Grant{}, err
		}
		project, projectOK := NarrowRowID(projectID.Int64())
		user, userOK := NarrowRowID(userID)
		if !projectOK || !userOK {
			return nil, Grant{}, fmt.Errorf("%w: project %d user %d is out of range",
				ErrSourceRefused, projectID, userID)
		}
		_, sources, rows, err := rw.grantSources(ctx, envelope, project)
		if err != nil {
			return nil, Grant{}, err
		}
		if err := rw.expandForReads(ctx, envelope, project, user, sources, rows); err != nil {
			return nil, Grant{}, err
		}
		rewritten, err := envelope.Encode()
		return rewritten, Grant{}, err
	}
}

// grantRows are the rows grantSources read: the invoking toolkit's settings
// and each granted source's row, for expandForReads.
type grantRows struct {
	owner   map[string]any
	sources map[int32]repos.CurrentToolkit
}

// maxGrantSourceLookups bounds the source toolkits one grant considers. An
// Inventory toolkit lists a handful of sources; the cap is far above any real
// list and only stops an unbounded one from costing one query each.
const maxGrantSourceLookups = 64

// isToolkitAbsent is toolkitError's refusal half: a listed source that no
// longer exists is skipped, not a failure.
func isToolkitAbsent(err error) bool {
	return errors.Is(err, repos.ErrCurrentToolkitNotFound) ||
		errors.Is(err, repos.ErrInvalidCurrentToolkitRequest)
}

// sourceToolBodyLimit bounds what the gate reads to decide. test_tool's own
// bound (toolkitrun.MaxRequestBodyBytes, restated so this package does not
// import the route): a larger body is refused by the handler anyway.
const sourceToolBodyLimit = 1 << 20

// sourceToolGrantTimeout bounds the grant lookup on the request path.
const sourceToolGrantTimeout = 2 * time.Second

// SourceToolGate wraps one test_tool route. A request the provider's grant
// admits (sourceToolAdmitted) passes through `execute`; every other request
// through `standard`, exactly as before. Both are the route's permission
// middlewares; this gate only CHOOSES between them, it never skips one.
func SourceToolGate(
	grants SourceToolGrants,
	provider, tool string,
	readOnly func(string) bool,
	standard, execute func(http.Handler) http.Handler,
	logger *slog.Logger,
) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		viaStandard, viaExecute := standard(next), execute(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if grants == nil || readOnly == nil || r.Method != http.MethodPost {
				viaStandard.ServeHTTP(w, r)
				return
			}
			if sourceToolAdmitted(r, grants, provider, tool, readOnly, logger) {
				viaExecute.ServeHTTP(w, r)
				return
			}
			viaStandard.ServeHTTP(w, r)
		})
	}
}

// sourceToolAdmitted decides, restoring the body it read whatever it decides.
func sourceToolAdmitted(
	r *http.Request, grants SourceToolGrants, provider, tool string,
	readOnly func(string) bool, logger *slog.Logger,
) bool {
	user, ok := auth.UserFromContext(r.Context())
	// The AUTHENTICATING token, and only a plain token principal: a native
	// client credential carries its anchor's id here, and a session none.
	if !ok || user.TokenID == "" || user.NativeClientID != "" {
		return false
	}
	userID, ok := user.OwningUserID()
	if !ok {
		return false
	}
	tokenID, tokenErr := strconv.ParseInt(user.TokenID, 10, 64)
	projectID, projectErr := strconv.ParseInt(chi.URLParam(r, "projectID"), 10, 64)
	toolkitID, toolkitErr := strconv.ParseInt(chi.URLParam(r, "toolID"), 10, 64)
	if tokenErr != nil || projectErr != nil || toolkitErr != nil {
		return false
	}
	if user.TokenProjectID != nil && *user.TokenProjectID != objectids.ProjectIDFromInt64(projectID) {
		return false
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, sourceToolBodyLimit+1))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), r.Body), r.Body}
	if err != nil || len(raw) > sourceToolBodyLimit {
		return false
	}
	name, ok := engineSourceToolName(raw)
	if !ok {
		return false
	}
	if name == "" || !readOnly(name) {
		return false
	}

	ctx, cancel := context.WithTimeout(r.Context(), sourceToolGrantTimeout)
	defer cancel()
	admitted, err := grants.AdmitsSourceTool(ctx, objectids.ProjectIDFromInt64(projectID), userID, tokenID, objectids.ToolkitIDFromInt64(toolkitID), provider, tool)
	if err != nil {
		logger.Warn("source tool grant lookup failed; the ordinary gate applies",
			"provider", provider, "project", projectID, "error", err)
		return false
	}
	return admitted
}

// engineSourceKeys are the top-level keys the Inventory engine sends to
// test_tool (services/elitea-inventory-engine/src/native.rs source_caller):
// an ALLOW-list, not a deny-list of toolkitrun.Body's fields. Any other
// key — llm_model, llm_settings, llm_configuration, mcp_tokens,
// mcp_authorization_reference, a field toolkitrun.Body gains later, or a
// case variant encoding/json would fold onto one of them — carries a choice
// (a model, a credential, an authorization) that must not ride on a
// borrowed permission, so the grant does not apply.
var engineSourceKeys = map[string]bool{
	"request_id": true, "tool_name": true, "tool_params": true, "toolkit_config": true,
}

// engineSourceToolName is the trimmed tool name of a body in exactly the
// engine's shape, or false: top-level keys within engineSourceKeys, matched
// exactly (no case folding), and toolkit_config, when present, an object
// holding at most toolkit_id. test_tool decodes the same bytes with
// encoding/json (last key wins, as here), so the name checked is the name
// that runs.
func engineSourceToolName(raw []byte) (string, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return "", false
	}
	for key := range fields {
		if !engineSourceKeys[key] {
			return "", false
		}
	}
	if config, present := fields["toolkit_config"]; present && !IsNull(config) {
		var inner map[string]json.RawMessage
		if json.Unmarshal(config, &inner) != nil || inner == nil {
			return "", false
		}
		for key := range inner {
			if key != "toolkit_id" {
				return "", false
			}
		}
	}
	var name string
	if json.Unmarshal(fields["tool_name"], &name) != nil {
		return "", false
	}
	return strings.TrimSpace(name), true
}

// The Inventory engine's read-only rule for a source tool (Python
// `_filter_read_only_tools`; the Rust engine's investigate::read_only over
// READ_ONLY_PREFIXES / WRITE_OPERATION_PATTERNS in
// libs/rust/inventory-core/assets/python_inventory.json). Restated
// here so the platform enforces what the engine only offers;
// TestReadOnlyRulesMatchTheEngineAsset pins the two together.
var (
	ReadOnlyToolPrefixes = []string{
		"get_", "list_", "search_", "read_", "fetch_", "find_", "query_", "describe_",
		"show_", "view_", "retrieve_", "check_", "verify_", "validate_", "lookup_", "browse_",
	}
	WriteOperationPatterns = []string{
		"create", "update", "delete", "write", "post", "put", "remove", "add_", "set_",
		"modify", "edit", "insert", "patch", "upload", "send_", "submit", "publish",
		"assign", "unassign", "approve", "reject", "close_", "open_", "merge", "fork",
		"clone", "push", "commit", "branch", "tag",
	}
)

// ReadOnlySourceTool applies that rule: a read prefix, and no write pattern
// anywhere in the name.
func ReadOnlySourceTool(name string) bool {
	lowered := strings.ToLower(name)
	return slices.ContainsFunc(ReadOnlyToolPrefixes, func(p string) bool {
		return strings.HasPrefix(lowered, p)
	}) && !slices.ContainsFunc(WriteOperationPatterns, func(w string) bool {
		return strings.Contains(lowered, w)
	})
}

// toolkitIDsOf types the toolkit rows this package keeps as 32-bit numbers.
func toolkitIDsOf(ids []int32) []objectids.ToolkitID {
	out := make([]objectids.ToolkitID, len(ids))
	for i, id := range ids {
		out[i] = objectids.ToolkitIDFromInt64(int64(id))
	}
	return out
}
