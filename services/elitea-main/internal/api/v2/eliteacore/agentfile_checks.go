package eliteacore

// The checks of an agent file that the editor's own writes make and the plan
// and apply routes repeat: the tier limits, the limits of the names, the
// definition of the version, what the caller may write, and what a change
// shows of a stored value.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workerruncaps"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentmemory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/marketplace"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/entitylimits"
)

// The permissions of the editor's routes, one for each kind of write an apply
// makes. The plan names the ones the caller lacks.
const (
	permissionVersionDetails = "models.applications.version.details"
	permissionAppDetails     = "models.applications.application.details"
	permissionAppCreate      = "models.applications.applications.create"
	permissionAppUpdate      = "models.applications.application.update"
	permissionVersionCreate  = "models.applications.versions.create"
	permissionVersionUpdate  = "models.applications.version.update"
	permissionToolkitCreate  = "models.applications.tools.create"
	// Attaching and detaching a toolkit is the toolkit patch (toolkitAttachPermission).
)

// MemoryAutoGate limits meta.memory.write auto to the agent's risk tier, as the
// version save of the editor does (applications.MemoryAutoGate).
type MemoryAutoGate interface {
	// MaxTier is the configured limit.
	MaxTier(ctx context.Context) (agentlifecycle.Tier, error)
	// AgentTier is the agent's registry tier. No registry row is low.
	AgentTier(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (agentlifecycle.Tier, error)
}

// WithMemoryAutoGate makes the plan and apply routes refuse meta.memory.write
// auto above the limit for the tier of the agent. Nil checks nothing more.
func WithMemoryAutoGate(gate MemoryAutoGate) Option {
	return func(handler *Handler) { handler.memoryAuto = gate }
}

// deferRunCapTier tells validateImportedRunCaps to check the shape of the caps
// and leave the tier to the caller, which knows the agent.
type deferRunCapTier struct{}

// checkTierLimits runs the run-cap and memory-write checks of the editor's
// version save with the tier the agent really has. A new agent is low.
func (h *Handler) checkTierLimits(ctx context.Context, in agentInput, ev *agentEval) error {
	meta, _ := ev.built.version["meta"].(map[string]any)
	if len(meta) == 0 {
		return nil
	}
	if _, present := meta[workerruncaps.MetaKey]; present && h.runCaps != nil {
		err := h.runCaps.Check(ctx, in.project, ev.appID, meta)
		var refusal *workerruncaps.CapRaiseError
		switch {
		case err == nil:
		case errors.As(err, &refusal):
			ev.problem(agentProblem{
				Code: problemImportInvalid, Path: runCapField("meta.run_caps", refusal.Cap), Rule: refusal.Code,
				Message: fmt.Sprintf("%g is above the %s tier's cap of %g", refusal.Requested, refusal.Tier, refusal.TierCap),
			})
		default:
			return fmt.Errorf("check the run caps: %w", err)
		}
	}
	if h.memoryAuto == nil {
		return nil
	}
	settings, err := agentmemory.Parse(meta[agentmemory.MetaKey])
	if err != nil || settings.Write != agentmemory.WriteAuto {
		return nil
	}
	limit, err := h.memoryAuto.MaxTier(ctx)
	if err != nil {
		return fmt.Errorf("read the memory write limit: %w", err)
	}
	tier := agentlifecycle.TierLow
	if !ev.create {
		if tier, err = h.memoryAuto.AgentTier(ctx, in.project, ev.appID); err != nil {
			return fmt.Errorf("read the tier of the agent: %w", err)
		}
	}
	if tier.Above(limit) {
		ev.problem(agentProblem{
			Code: problemImportInvalid, Path: "meta.memory.write", Rule: "memory_auto_above_tier",
			Message: "meta.memory.write auto is not allowed for a " + string(tier) + " tier agent (the limit is " +
				string(limit) + "): use auto_attended or review",
		})
	}
	return nil
}

// checkFileLimits applies the limits of the editor to the names of the file.
func checkFileLimits(file *agentFile, ev *agentEval) {
	for _, check := range []struct {
		path string
		err  error
	}{
		{"name", entitylimits.CheckName("name", file.Name)},
		{"description", entitylimits.CheckDescription("description", file.Description)},
		{"version", entitylimits.CheckName("version", file.Version)},
	} {
		if check.err != nil {
			ev.problem(agentProblem{Code: problemImportInvalid, Path: check.path, Rule: "too_long", Message: check.err.Error()})
		}
	}
}

// checkDefinition calls the checks the editor's version save makes on the
// definition it writes: the bounds of a pipeline, the http and db action
// references, the composition through the ancestors. It also refuses a write
// to an agent installed from the Marketplace, whose definition is read-only.
func (h *Handler) checkDefinition(ctx context.Context, q relationQuerier, in agentInput, ev *agentEval) error {
	if !ev.create && marketplace.IsInstalledApplication(ctx, q, in.schema, ev.appID) {
		ev.problem(agentProblem{Code: problemInstalledAgent, Path: "key", Message: marketplace.ReadOnlyMessage})
		return nil
	}
	versionID := ""
	if !ev.create && !ev.newVersion {
		versionID = ev.versionID.String()
	}
	err := repos.CheckVersionDefinition(ctx, q, in.schema, ev.appID.String(), versionID, storedAgentTypeOf(ev), ev.target.instructions)
	var refusal *apierr.APIError
	switch {
	case err == nil:
	case errors.As(err, &refusal) && refusal.Status < 500:
		ev.problem(agentProblem{Code: problemImportInvalid, Path: "nodes", Rule: "definition", Message: refusal.Message})
	default:
		return fmt.Errorf("check the definition: %w", err)
	}
	return nil
}

func storedAgentTypeOf(ev *agentEval) string {
	if ev.built.isPipeline {
		return "pipeline"
	}
	return "openai"
}

// callerPermissions reads the permissions the caller holds in the project,
// once. A set that cannot be read is empty, and an empty set refuses.
func (h *Handler) callerPermissions(ctx context.Context, projectID string) map[string]bool {
	held := map[string]bool{}
	if h.permissionResolver == nil {
		return held
	}
	principal, ok := auth.UserFromContext(ctx)
	if !ok {
		return held
	}
	resolution, err := h.permissionResolver.ResolvePermissions(ctx, principal, auth.PermissionModeDefault, projectID)
	if err != nil {
		slog.WarnContext(ctx, "agent file: the caller's permissions could not be read; the answer is withheld",
			"project_id", projectID, "error", err)
		return held
	}
	for _, permission := range resolution.Permissions {
		held[permission] = true
	}
	return held
}

// writePermissions lists what the caller needs to make this write by the
// routes of the editor.
func writePermissions(ev *agentEval, linksChanged bool) []string {
	var need []string
	add := func(permission string) {
		for _, held := range need {
			if held == permission {
				return
			}
		}
		need = append(need, permission)
	}
	if ev.create {
		add(permissionAppCreate)
	}
	if ev.adopt || ev.nameChanged || ev.descriptionChanged {
		add(permissionAppUpdate)
	}
	if ev.newVersion {
		add(permissionVersionCreate)
	}
	if !ev.create && !ev.newVersion && len(ev.plan.Changes) > 0 {
		add(permissionVersionUpdate)
	}
	if len(ev.newToolkit) > 0 {
		add(permissionToolkitCreate)
	}
	if linksChanged || len(ev.links) > 0 && (ev.create || ev.newVersion) {
		add(toolkitAttachPermission)
	}
	return need
}

// checkWritePermissions adds a problem naming the permissions the write needs
// and the caller lacks.
func checkWritePermissions(in agentInput, ev *agentEval, linksChanged bool) {
	var missing []string
	for _, permission := range writePermissions(ev, linksChanged) {
		if !in.perms[permission] {
			missing = append(missing, permission)
		}
	}
	if len(missing) > 0 {
		ev.problem(agentProblem{
			Code: problemPermissionMissing, Path: "permissions", Names: missing,
			Message: "The caller lacks the permissions this apply needs: " + strings.Join(missing, ", ") + ".",
		})
	}
}

// companionDigests are digests of the two things a version has that its row
// does not hold: the variables and the toolkit links. The apply records them,
// so that the next plan can tell a change made in the product.
func companionDigests(variables []agentVariable, links []toolLink) (string, string) {
	return digestOf(variableValueDocuments(variables)), digestOf(linkDocuments(links, nil))
}

func variableValueDocuments(variables []agentVariable) []any {
	documents := make([]any, 0, len(variables))
	for _, variable := range variables {
		documents = append(documents, []string{variable.Name, variable.Value})
	}
	return documents
}

func digestOf(value any) string {
	encoded, err := json.Marshal(canonicalValue(value))
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// hiddenValue stands for a stored value an answer does not show.
const (
	hiddenSecret   = "(hidden: looks like a credential)"
	hiddenVariable = "(value not shown)"
	changedValue   = "(changed)"
)

// maskSecretValue replaces every text that holds a secret, in a value of any
// shape, so that no before or after of an answer carries one.
func maskSecretValue(value any) any {
	switch typed := value.(type) {
	case string:
		if textHoldsSecret(typed) {
			return hiddenSecret
		}
		return typed
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, inner := range typed {
			out[key] = maskSecretValue(inner)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for position, inner := range typed {
			out[position] = maskSecretValue(inner)
		}
		return out
	default:
		return value
	}
}
