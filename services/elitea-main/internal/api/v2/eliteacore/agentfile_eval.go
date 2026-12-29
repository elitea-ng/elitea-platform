package eliteacore

// The checks of an agent file against the project. The plan route runs them
// in a read-only transaction. The apply route runs the same checks in the
// transaction that writes, after it has taken the lock of the version row, so
// what the apply checked is what it writes over.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentrelease"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/toolrelation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/entitylimits"
)

// errAgentGone is an agent that was deleted between the match and the lock.
var errAgentGone = errors.New("the agent was deleted")

// agentRequest is what the caller asked for besides the file.
type agentRequest struct {
	Adopt            bool
	AllowLive        bool
	Force            bool
	ExpectedRevision *int
	// Apply is true for the apply route: it adds the checks of the write.
	Apply bool
}

// agentInput is everything an evaluation reads from the request.
type agentInput struct {
	schema    string
	projectID string
	project   objectids.ProjectID
	file      *agentFile
	request   agentRequest
	access    foldervisibility.Access
	// lock takes the version row's lock FOR UPDATE (apply).
	lock bool
	// perms are the permissions the caller holds in the project.
	perms map[string]bool
}

// toolLink is a toolkit attached to the version.
type toolLink struct {
	toolID   objectids.ToolkitID
	name     string
	kind     string
	selected any
	// keepReady is "Keep ready" of the link (ADR-0073).
	keepReady bool
}

// agentVariable is one authored variable.
type agentVariable struct{ Name, Value string }

// agentEval is the result of the checks and, when nothing refuses, what the
// write layer needs.
type agentEval struct {
	plan  agentPlan
	built agentEntry

	appID     objectids.ApplicationID
	versionID objectids.ApplicationVersionID
	// create makes the application; newVersion makes a version of an existing one.
	create, newVersion, adopt bool

	// current is the version's snapshot before the write (nil for a new version).
	current map[string]any
	// definition is the snapshot after: the version fields the write sets.
	target     versionTarget
	variables  []agentVariable
	links      []toolLink
	newToolkit []toolkitWish
	// keepLinks are the version's links to agents, kept as they are.
	nameChanged, descriptionChanged bool
	appName, appDescription         string
	head                            repos.RevisionHead
	noop                            bool
	// published is true when the target version is not a draft.
	published bool
	// serverTags are the tags the target version carries.
	serverTags []string
	// linksChanged is true when the toolkits the version has differ from the file's.
	linksChanged bool
	// companionsChanged lists "variables" and "toolkits" when either was
	// changed in the product after the last apply.
	companionsChanged []string
}

// createOnlyIgnored warns for what the file carries and only a creation reads.
func (ev *agentEval) createOnlyIgnored() {
	for _, key := range ev.built.createOnly {
		ev.plan.Warnings = append(ev.plan.Warnings, agentWarning{
			Code: warnCreateOnlyIgnored, Path: key,
			Message: "This is read when an agent is created and not when it exists. The " + key + " of the agent on the server are kept.",
		})
	}
}

// versionTarget is the version row after the write.
type versionTarget struct {
	instructions, welcome         string
	llmJSON, startersJSON, metaJS string
	soulJSON, layoutJSON          any // nil soul: none; layout "{}": none
	// definition is the comparable document of the above.
	definition map[string]any
}

func (e *agentEval) problem(p agentProblem) { e.plan.Problems = append(e.plan.Problems, p) }

// evaluateAgentFile runs every check. It reads only; the apply route calls it
// inside its own transaction.
func (h *Handler) evaluateAgentFile(ctx context.Context, q relationQuerier, in agentInput) (*agentEval, error) {
	file := in.file
	built := buildAgentEntry(file)
	ev := &agentEval{built: built}
	ev.plan = agentPlan{
		Action: actionNoop, Key: file.Key, Name: file.Name, Version: file.Version, AgentType: "agent",
		Changes: []agentChange{}, Problems: []agentProblem{}, Warnings: append([]agentWarning{}, built.warnings...),
		Bindings: []agentBinding{}, DependsOn: built.dependsOn, FileDigest: file.Digest, RiskTier: "low",
		AllowLive: agentOverride{Requested: in.request.AllowLive},
	}
	if built.isPipeline {
		ev.plan.AgentType = "pipeline"
	}
	if ev.plan.DependsOn == nil {
		ev.plan.DependsOn = []agentDependency{}
	}

	// 1. The faults of the file itself.
	switch {
	case file.Key == "":
		ev.problem(agentProblem{Code: problemKeyMissing, Path: "key", Message: "The file has no key. The key is the stable name of the agent in this project."})
	case !agentKeyPattern.MatchString(file.Key):
		ev.problem(agentProblem{Code: problemKeyInvalid, Path: "key", Message: "The key must be 1 to 64 characters: lower-case letters, digits, \"-\" and \"_\"."})
	}
	if file.Name == "" {
		ev.problem(agentProblem{Code: problemNameMissing, Path: "name", Message: "The file has no name."})
	}
	checkFileLimits(file, ev)
	failure, err := h.validateAgentEntry(context.WithValue(ctx, deferRunCapTier{}, true), in.project, "file", built.entry)
	if err != nil {
		return nil, fmt.Errorf("validate the agent file: %w", err)
	}
	if failure != nil {
		ev.problem(agentProblem{
			Code: problemImportInvalid, Path: strings.TrimPrefix(strings.TrimPrefix(failure.field, "file."), "versions[0]."),
			Message: failure.Error(), Rule: failure.rule,
		})
	} else if err := importedVersionsRefusal([]any{built.version}); err != nil {
		ev.problem(agentProblem{Code: problemImportInvalid, Path: "version", Message: err.Error()})
	}
	for _, path := range built.secretPaths {
		ev.problem(agentProblem{
			Code: problemSecretInFile, Path: path, Names: []string{path},
			Message: "The file carries a value that looks like a credential. A file never carries one: remove it and enter it in the product.",
		})
	}
	if len(ev.plan.Problems) > 0 {
		// Nothing below can be judged for a file that cannot be read as an agent.
		return ev, nil
	}

	// 2. Which agent.
	if err := h.matchAgent(ctx, q, in, ev); err != nil {
		return nil, err
	}
	if hasProblem(ev.plan.Problems, problemAdoptNeeded, problemAdoptAmbiguous, problemKeyConflict) {
		return ev, nil
	}
	if ev.plan.RiskTier == "" {
		ev.plan.RiskTier = "low"
	}
	if !ev.create {
		ev.plan.RiskTier = registryTier(ctx, q, in.project, ev.appID)
		appID := ev.appID.String()
		ev.plan.ApplicationID = &appID
		ev.createOnlyIgnored()
	}
	if err := h.checkTierLimits(ctx, in, ev); err != nil {
		return nil, err
	}

	// 3. Which version.
	existing := false
	if !ev.create {
		if existing, err = h.readTargetVersion(ctx, q, in, ev); err != nil {
			return nil, err
		}
	}
	ev.newVersion = !ev.create && !existing
	ev.plan.CreatesVersion = ev.newVersion
	if hasProblem(ev.plan.Problems, problemAgentTypeChanged) {
		return ev, nil
	}

	// 4. The toolkits.
	if err := h.resolveToolkits(ctx, q, in, ev); err != nil {
		return nil, err
	}
	if err := h.checkCycle(ctx, q, in, ev); err != nil {
		return nil, err
	}

	// 5. The definition, and what changes.
	if err := h.buildTarget(ctx, q, in, ev); err != nil {
		return nil, err
	}
	// 6. Tags.
	if err := h.checkTags(ctx, q, in, ev, existing); err != nil {
		return nil, err
	}

	// 7. The gates of a write.
	changed := ev.create || ev.newVersion || ev.adopt || ev.nameChanged || ev.descriptionChanged || len(ev.plan.Changes) > 0
	if hasProblem(ev.plan.Problems, problemReferenceMissing, problemReferenceAmbiguous, problemImportInvalid, problemPipelineReferences) {
		return ev, nil
	}
	if changed {
		if err := h.checkDefinition(ctx, q, in, ev); err != nil {
			return nil, err
		}
		if hasProblem(ev.plan.Problems, problemImportInvalid, problemInstalledAgent) {
			return ev, nil
		}
		checkWritePermissions(in, ev, ev.linksChanged)
	}
	if existing && changed {
		if err := h.checkWriteGates(ctx, q, in, ev); err != nil {
			return nil, err
		}
	} else if existing {
		ev.plan.AllowLive.Permitted = ev.plan.RiskTier == "low"
	}
	switch {
	case ev.create:
		ev.plan.Action = actionCreate
	case changed:
		ev.plan.Action = actionUpdate
	default:
		ev.plan.Action = actionNoop
	}
	ev.noop = ev.plan.Action == actionNoop
	return ev, nil
}

func hasProblem(problems []agentProblem, codes ...string) bool {
	for _, problem := range problems {
		for _, code := range codes {
			if problem.Code == code {
				return true
			}
		}
	}
	return false
}

// matchAgent finds the agent by its key, or the one agent of the same name
// that has no key when the caller asked to adopt it.
func (h *Handler) matchAgent(ctx context.Context, q relationQuerier, in agentInput, ev *agentEval) error {
	file := in.file
	var (
		id   objectids.ApplicationID
		name string
		desc string
	)
	err := q.QueryRow(ctx, fmt.Sprintf(`
		SELECT a.id, a.name, COALESCE(a.description, '') FROM %s.applications a
		WHERE a."key" = $1 AND %s`, in.schema, repos.NotSystemApplicationSQL("a")), file.Key).Scan(&id, &name, &desc)
	found := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read the agent by key: %w", err)
	}
	candidates, err := h.unkeyedAgentsNamed(ctx, q, in.schema, file.Name)
	if err != nil {
		return err
	}
	switch {
	case found && in.request.Adopt && len(candidates) > 0:
		ev.problem(agentProblem{
			Code: problemKeyConflict, Path: "key",
			Message: "The key already belongs to another agent of the project, so another agent of the same name cannot be bound to it.",
		})
	case found && file.KeyDerived && name != file.Name:
		ev.problem(agentProblem{
			Code: problemKeyConflict, Path: "key",
			Message: fmt.Sprintf("The file's key was made from a name when it was exported, and it now belongs to the agent %q, not %q. Remove key_derived from the file to apply it to that agent, or give the file another key.", name, file.Name),
		})
	case found:
		ev.appID, ev.appName, ev.appDescription = id, name, desc
	case len(candidates) > 0 && !in.request.Adopt:
		ev.problem(agentProblem{
			Code: problemAdoptNeeded, Path: "key",
			Message: fmt.Sprintf("No agent has this key, but %d agent(s) of the same name have none. Send adopt to bind the file to that agent.", len(candidates)),
		})
	case in.request.Adopt && len(candidates) != 1:
		message := "No agent without a key has this name, so there is nothing to adopt."
		if len(candidates) > 1 {
			message = fmt.Sprintf("%d agents without a key have this name. Give one of them the key first.", len(candidates))
		}
		ev.problem(agentProblem{Code: problemAdoptAmbiguous, Path: "key", Message: message})
	case in.request.Adopt:
		ev.adopt, ev.plan.Adopt = true, true
		ev.appID = candidates[0].id
		ev.appName, ev.appDescription = candidates[0].name, candidates[0].description
	default:
		ev.create = true
	}
	return nil
}

type namedAgent struct {
	id                objectids.ApplicationID
	name, description string
}

func (h *Handler) unkeyedAgentsNamed(ctx context.Context, q relationQuerier, schema, name string) ([]namedAgent, error) {
	rows, err := q.Query(ctx, fmt.Sprintf(`
		SELECT a.id, a.name, COALESCE(a.description, '') FROM %s.applications a
		WHERE a.name = $1 AND a."key" IS NULL AND %s ORDER BY a.id`, schema, repos.NotSystemApplicationSQL("a")), name)
	if err != nil {
		return nil, fmt.Errorf("read the agents of this name: %w", err)
	}
	defer rows.Close()
	var found []namedAgent
	for rows.Next() {
		var agent namedAgent
		if err := rows.Scan(&agent.id, &agent.name, &agent.description); err != nil {
			return nil, fmt.Errorf("read the agents of this name: %w", err)
		}
		found = append(found, agent)
	}
	return found, rows.Err()
}

// readTargetVersion reads the version the file names. It takes the row lock
// when the input says so, and answers whether the version exists.
func (h *Handler) readTargetVersion(ctx context.Context, q relationQuerier, in agentInput, ev *agentEval) (bool, error) {
	if in.lock {
		// The application row first, then its version: the order of a delete,
		// which is what keeps the two from waiting on each other.
		var locked objectids.ApplicationID
		err := q.QueryRow(ctx, fmt.Sprintf(`SELECT a.id FROM %s.applications a WHERE a.id = $1 AND %s FOR UPDATE OF a`,
			in.schema, repos.NotSystemApplicationSQL("a")), ev.appID).Scan(&locked)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, errAgentGone
		}
		if err != nil {
			return false, fmt.Errorf("lock the agent: %w", err)
		}
	}
	query := fmt.Sprintf(`SELECT v.id, v.status FROM %s.application_versions v WHERE v.application_id = $1 AND v.name = $2`, in.schema)
	if in.lock {
		query += ` FOR UPDATE`
	}
	var status string
	err := q.QueryRow(ctx, query, ev.appID, in.file.Version).Scan(&ev.versionID, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, h.checkAgentKind(ctx, q, in, ev)
	}
	if err != nil {
		return false, fmt.Errorf("read the version: %w", err)
	}
	versionID := ev.versionID.String()
	ev.plan.VersionID = &versionID
	state, err := repos.ReadVersionState(ctx, q, in.schema, ev.appID, ev.versionID, false)
	if err != nil {
		return false, fmt.Errorf("read the version state: %w", err)
	}
	ev.current = state
	head, err := repos.ReadRevisionHead(ctx, q, in.project, ev.versionID)
	if err != nil {
		return false, err
	}
	ev.head = head
	revision := head.Revision
	ev.plan.CurrentRevision = &revision
	if head.AppliedRevision > 0 {
		digest := head.AppliedDigest
		ev.plan.LastAppliedDigest = &digest
	}
	ev.plan.ChangedOutsideGit = head.AppliedRevision > 0 && head.LatestOrigin != "apply"
	if head.AppliedRevision > 0 && (head.AppliedVariables != "" || head.AppliedToolkits != "") {
		variables, err := readVariables(ctx, q, in.schema, ev.versionID)
		if err != nil {
			return false, err
		}
		links, err := readToolLinks(ctx, q, in.schema, ev.versionID)
		if err != nil {
			return false, err
		}
		variablesDigest, toolkitsDigest := companionDigests(variables, links)
		if head.AppliedVariables != "" && head.AppliedVariables != variablesDigest {
			ev.companionsChanged = append(ev.companionsChanged, "variables")
		}
		if head.AppliedToolkits != "" && head.AppliedToolkits != toolkitsDigest {
			ev.companionsChanged = append(ev.companionsChanged, "toolkits")
		}
		if len(ev.companionsChanged) > 0 {
			ev.plan.ChangedOutsideGit = true
		}
	}
	if kindOf(state["agent_type"]) != ev.plan.AgentType {
		ev.problem(agentProblem{
			Code: problemAgentTypeChanged, Path: "agent_type",
			Message: "An agent cannot become a pipeline, or a pipeline an agent, by a file. Apply it under another key.",
		})
	}
	if status != "draft" {
		ev.published = true
	}
	return true, nil
}

// kindOf maps a stored agent_type to the two kinds a file has.
func kindOf(stored any) string {
	text, _ := stored.(string)
	if text == "pipeline" {
		return "pipeline"
	}
	return "agent"
}

// checkAgentKind compares the kind with the agent's other versions, for a
// version the apply would add.
func (h *Handler) checkAgentKind(ctx context.Context, q relationQuerier, in agentInput, ev *agentEval) error {
	var stored string
	err := q.QueryRow(ctx, fmt.Sprintf(`
		SELECT COALESCE(agent_type, '') FROM %s.application_versions WHERE application_id = $1 ORDER BY id LIMIT 1`, in.schema), ev.appID).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the kind of the agent: %w", err)
	}
	if kindOf(stored) != ev.plan.AgentType {
		ev.problem(agentProblem{
			Code: problemAgentTypeChanged, Path: "agent_type",
			Message: "An agent cannot become a pipeline, or a pipeline an agent, by a file. Apply it under another key.",
		})
	}
	return nil
}

// checkTags compares the tags of the file with the tags of the version. Apply
// never writes a tag.
func (h *Handler) checkTags(ctx context.Context, q relationQuerier, in agentInput, ev *agentEval, existing bool) error {
	fileTags := map[string]bool{}
	for _, raw := range ev.built.version["tags"].([]any) {
		if tag, ok := raw.(map[string]any); ok {
			if name, _ := tag["name"].(string); name != "" {
				fileTags[name] = true
			}
		}
	}
	serverTags := map[string]bool{}
	if existing {
		rows, err := q.Query(ctx, fmt.Sprintf(`
			SELECT t.name FROM %s.application_version_tag_association a JOIN %s.tags t ON t.id = a.tag_id
			WHERE a.version_id = $1 ORDER BY t.name`, in.schema, in.schema), ev.versionID)
		if err != nil {
			return fmt.Errorf("read the tags of the version: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return fmt.Errorf("read the tags of the version: %w", err)
			}
			serverTags[name] = true
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the tags of the version: %w", err)
		}
	}
	if !sameSet(fileTags, serverTags) {
		ev.problem(agentProblem{
			Code: problemTagsDiffer, Path: "tags", Names: sortedUnion(fileTags, serverTags),
			Message: "The tags of the file and of the version differ. An apply writes no tag: change the tags in the product, or make the file match.",
		})
	}
	ev.serverTags = sortedKeys(serverTags)
	return nil
}

func sameSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for key := range a {
		if !b[key] {
			return false
		}
	}
	return true
}

func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortedUnion(a, b map[string]bool) []string {
	union := map[string]bool{}
	for key := range a {
		union[key] = true
	}
	for key := range b {
		union[key] = true
	}
	return sortedKeys(union)
}

// checkWriteGates are the refusals of a write over an existing version: it is
// a draft, nothing was saved outside Git (or force), nothing runs it
// unattended (or allow_live at the low tier), and it carries no tag.
func (h *Handler) checkWriteGates(ctx context.Context, q relationQuerier, in agentInput, ev *agentEval) error {
	if ev.published {
		ev.problem(agentProblem{
			Code: problemPublishedVersion, Path: "version",
			Message: "This version is published. A published version is never changed by a file: apply it under another version name.",
		})
		return nil
	}
	head := ev.head
	// Drift.
	if !in.request.Force {
		switch {
		case ev.plan.ChangedOutsideGit:
			paths, err := h.changedPaths(ctx, q, in, ev, head.AppliedRevision)
			if err != nil {
				return err
			}
			ev.problem(agentProblem{
				Code: problemDrift, Path: "version", Paths: paths,
				Message: "The version was saved in the product after the last apply. Review those changes, then apply again with force, or bring them into the file.",
			})
		case in.request.Apply && in.request.ExpectedRevision != nil && *in.request.ExpectedRevision != head.Revision:
			paths, err := h.changedPaths(ctx, q, in, ev, *in.request.ExpectedRevision)
			if err != nil {
				return err
			}
			ev.problem(agentProblem{
				Code: problemDrift, Path: "version", Paths: paths,
				Message: "The version changed since the plan was made. Plan again.",
			})
		case in.request.Apply && in.request.ExpectedRevision == nil:
			ev.problem(agentProblem{
				Code: problemExpectedRevisionMissing, Path: "expected_revision",
				Message: "Send expected_revision (the current_revision of the plan), or force.",
			})
		}
	}

	// Live bindings.
	bindings, err := h.readAgentBindings(ctx, q, in.schema, ev.appID, ev.versionID)
	if err != nil {
		return err
	}
	if bindings == nil {
		bindings = []agentBinding{}
	}
	ev.plan.Bindings = bindings
	permitted := ev.plan.RiskTier == "low" && !anyGrant(bindings)
	ev.plan.AllowLive.Permitted = permitted
	if len(bindings) > 0 && (!in.request.AllowLive || !permitted) {
		problem, _ := liveBindingProblem(bindings, ev.plan.RiskTier)
		ev.problem(problem)
	}

	// Tags.
	if len(ev.serverTags) > 0 {
		ev.problem(agentProblem{
			Code: problemTaggedVersion, Path: "tags", Names: ev.serverTags,
			Message: "This version carries a tag. A tagged version is not changed by a file.",
		})
	}
	return nil
}

// changedPaths lists the version fields that differ between a stored revision
// and the version as it is now.
func (h *Handler) changedPaths(ctx context.Context, q relationQuerier, in agentInput, ev *agentEval, revision int) ([]string, error) {
	snapshot, found, err := repos.ReadRevisionSnapshot(ctx, q, in.project, ev.versionID, revision)
	if err != nil {
		return nil, err
	}
	paths := []string{}
	if !found {
		return paths, nil
	}
	for _, change := range agentrelease.Diff(snapshot, ev.current) {
		paths = append(paths, change.Path)
	}
	return append(paths, ev.companionsChanged...), nil
}

// checkCycle reports a file that attaches an agent which attaches this agent.
func (h *Handler) checkCycle(ctx context.Context, q relationQuerier, in agentInput, ev *agentEval) error {
	names := map[string]bool{}
	for _, dependency := range ev.built.dependsOn {
		if dependency.Name == in.file.Name {
			ev.problem(agentProblem{
				Code: problemDependencyCycle, Path: "nested_agents", Names: []string{dependency.Name},
				Message: "The file attaches the agent it describes.",
			})
			return nil
		}
		names[dependency.Name] = true
	}
	if ev.create || len(names) == 0 {
		return nil
	}
	var frontier []objectids.ApplicationID
	for name := range names {
		rows, err := q.Query(ctx, fmt.Sprintf(`
			SELECT a.id FROM %s.applications a WHERE a.name = $1 AND %s`, in.schema, repos.NotSystemApplicationSQL("a")), name)
		if err != nil {
			return fmt.Errorf("read an attached agent: %w", err)
		}
		for rows.Next() {
			var id objectids.ApplicationID
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return fmt.Errorf("read an attached agent: %w", err)
			}
			frontier = append(frontier, id)
		}
		rows.Close()
	}
	seen := map[objectids.ApplicationID]bool{}
	for len(frontier) > 0 && len(seen) < 500 {
		next := frontier[0]
		frontier = frontier[1:]
		if next == ev.appID {
			ev.problem(agentProblem{
				Code: problemDependencyCycle, Path: "nested_agents", Names: sortedKeys(names),
				Message: "An agent the file attaches already attaches this agent, so the attachments would run in a circle.",
			})
			return nil
		}
		if seen[next] {
			continue
		}
		seen[next] = true
		rows, err := q.Query(ctx, fmt.Sprintf(`
			SELECT DISTINCT t.settings::jsonb ->> 'application_id'
			FROM %[1]s.entity_tool_mapping etm
			JOIN %[1]s.elitea_tools t ON t.id = etm.tool_id
			JOIN %[1]s.application_versions v ON v.id = etm.entity_version_id
			WHERE v.application_id = $1 AND t.type = 'application'`, in.schema), next)
		if err != nil {
			return fmt.Errorf("read the attachments of an agent: %w", err)
		}
		for rows.Next() {
			var text *string
			if err := rows.Scan(&text); err != nil {
				rows.Close()
				return fmt.Errorf("read the attachments of an agent: %w", err)
			}
			if text == nil {
				continue
			}
			if child, ok := objectids.Param[objectids.ApplicationID](*text); ok {
				frontier = append(frontier, child)
			}
		}
		rows.Close()
	}
	return nil
}

// resolveToolkits decides, for each toolkit block, whether it binds an
// existing toolkit or asks for a new one.
func (h *Handler) resolveToolkits(ctx context.Context, q relationQuerier, in agentInput, ev *agentEval) error {
	var existingLinks []toolLink
	if ev.current != nil {
		var err error
		if existingLinks, err = readToolLinks(ctx, q, in.schema, ev.versionID); err != nil {
			return err
		}
	}
	typeCheck := h.toolkitTypeChecker()
	used := map[objectids.ToolkitID]bool{}
	for _, wish := range ev.built.wishes {
		matches, err := toolkitsNamed(ctx, q, in.schema, in.access, wish.name, wish.kind)
		if err != nil {
			return err
		}
		switch {
		case len(matches) > 1:
			ev.problem(agentProblem{
				Code: problemReferenceAmbiguous, Path: wish.path(refField(wish)), Names: []string{wish.name},
				Message: fmt.Sprintf("%d toolkits of this project have the name %q. Rename one of them so that the name is unique.", len(matches), wish.name),
			})
		case len(matches) == 1:
			match := matches[0]
			if used[match.id] {
				continue
			}
			used[match.id] = true
			selected := any(wish.selected)
			if wish.selected == nil {
				selected = keptSelection(existingLinks, match.id)
			}
			ev.links = append(ev.links, toolLink{toolID: match.id, name: match.name, kind: match.toolkitType, selected: selected, keepReady: wish.keepReady})
			if differing := differingSettingKeys(wish.settings, match.settings); len(differing) > 0 && !wish.ref {
				ev.plan.Warnings = append(ev.plan.Warnings, agentWarning{
					Code: warnToolkitSettings, Path: wish.path("settings"), Names: differing,
					Message: "The toolkit exists and is not changed by a file. These settings of the file differ from it.",
				})
			}
		case wish.ref:
			names, err := visibleToolkitNames(ctx, q, in.schema, in.access)
			if err != nil {
				return err
			}
			ev.problem(agentProblem{
				Code: problemReferenceMissing, Path: wish.path("ref"), Names: names,
				Message: fmt.Sprintf("No toolkit named %q exists in this project. Create it in the product, or fix the name.", wish.name),
			})
		default:
			if wish.name == "" {
				ev.problem(agentProblem{Code: problemImportInvalid, Path: wish.path("toolkit"), Message: "A toolkit block needs a name (`toolkit`) or a reference (`ref`)."})
				continue
			}
			if refusal := importToolkitTypeRefusal(typeCheck(ctx, wish.kind), wish.kind); refusal != "" {
				ev.problem(agentProblem{Code: problemImportInvalid, Path: wish.path("type"), Message: refusal})
				continue
			}
			if err := h.toolkitTargetScopeRefusal(ctx, wish.kind, wish.settings); err != nil {
				ev.problem(agentProblem{Code: problemImportInvalid, Path: wish.path("settings"), Names: []string{wish.name},
					Message: fmt.Sprintf("The toolkit %q cannot be created: %s. Add `allowed_targets` to its settings.", wish.name, err.Error())})
				continue
			}
			if twin, duplicate := newToolkitNamed(ev.newToolkit, wish.name); duplicate {
				if sameToolkitWish(twin, wish) {
					continue
				}
				ev.problem(agentProblem{
					Code: problemImportInvalid, Path: wish.path("toolkit"), Names: []string{wish.name},
					Message: fmt.Sprintf("Two toolkit blocks of the file would create a toolkit named %q, and they differ. Give them different names, or make them the same.", wish.name),
				})
				continue
			}
			ev.newToolkit = append(ev.newToolkit, wish)
			ev.plan.Warnings = append(ev.plan.Warnings, agentWarning{
				Code: warnToolkitWillCreate, Path: wish.path("toolkit"), Names: []string{wish.name},
				Message: "No such toolkit exists. An apply creates it without a credential; connect it in the product.",
			})
		}
	}
	// Links to agents the version has stay as they are.
	return nil
}

func newToolkitNamed(wishes []toolkitWish, name string) (toolkitWish, bool) {
	for _, wish := range wishes {
		if wish.name == name {
			return wish, true
		}
	}
	return toolkitWish{}, false
}

// sameToolkitWish reports whether two blocks would make the same toolkit.
func sameToolkitWish(left, right toolkitWish) bool {
	return left.kind == right.kind && left.keepReady == right.keepReady &&
		jsonEqual(canonicalValue(left.settings), canonicalValue(right.settings)) &&
		jsonEqual(canonicalValue(left.selected), canonicalValue(right.selected))
}

func refField(wish toolkitWish) string {
	if wish.ref {
		return "ref"
	}
	return "toolkit"
}

func keptSelection(links []toolLink, id objectids.ToolkitID) any {
	for _, link := range links {
		if link.toolID == id {
			return link.selected
		}
	}
	return []any{}
}

// readToolLinks reads the toolkits attached to a version, not the agents.
func readToolLinks(ctx context.Context, q relationQuerier, schema string, version objectids.ApplicationVersionID) ([]toolLink, error) {
	rows, err := q.Query(ctx, fmt.Sprintf(`
		SELECT etm.tool_id, t.name, t.type, COALESCE(etm.selected_tools::text, '[]'), etm.keep_ready
		FROM %[1]s.entity_tool_mapping etm JOIN %[1]s.elitea_tools t ON t.id = etm.tool_id
		WHERE etm.entity_version_id = $1 AND etm.entity_type = $2 AND t.type <> 'application' ORDER BY etm.id`, schema),
		version, toolrelation.EntityType)
	if err != nil {
		return nil, fmt.Errorf("read the toolkits of the version: %w", err)
	}
	defer rows.Close()
	var links []toolLink
	for rows.Next() {
		var link toolLink
		var selected string
		if err := rows.Scan(&link.toolID, &link.name, &link.kind, &selected, &link.keepReady); err != nil {
			return nil, fmt.Errorf("read the toolkits of the version: %w", err)
		}
		if err := json.Unmarshal([]byte(selected), &link.selected); err != nil {
			return nil, fmt.Errorf("read the toolkits of the version: %w", err)
		}
		links = append(links, link)
	}
	return links, rows.Err()
}

// toolkitsNamed reads the toolkits of the project with this name (and this
// type, when given) that the caller may see, oldest first. A toolkit of type
// `application` is a link to an agent and never matches.
func toolkitsNamed(ctx context.Context, q relationQuerier, schema string, access foldervisibility.Access, name, kind string) ([]toolkitMatch, error) {
	name = entitylimits.Truncate(name, entitylimits.MaxNameLength)
	if name == "" || kind == "application" {
		return nil, nil
	}
	query := fmt.Sprintf(`
		SELECT t.id, t.name, t.type, t.created_at, COALESCE(t.settings::jsonb, '{}'::jsonb)
		FROM %s.elitea_tools t WHERE t.type <> 'application' AND t.name = $1`, schema)
	args := []any{name}
	if kind != "" {
		query += " AND t.type = $2"
		args = append(args, kind)
	}
	if access.FolderRestrictions {
		query += " AND " + foldervisibility.ExclusionSQL(schema, "t.id", fmt.Sprintf("$%d", len(args)+1), fmt.Sprintf("$%d", len(args)+2))
		args = append(args, []string{"toolkit", "mcp"}, access.ActorID)
	}
	query += " ORDER BY t.created_at, t.id"
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the toolkits named %q: %w", name, err)
	}
	defer rows.Close()
	var matches []toolkitMatch
	for rows.Next() {
		var match toolkitMatch
		if err := rows.Scan(&match.id, &match.name, &match.toolkitType, &match.createdAt, &match.settings); err != nil {
			return nil, fmt.Errorf("read the toolkits named %q: %w", name, err)
		}
		matches = append(matches, match)
	}
	return matches, rows.Err()
}

// visibleToolkitNames lists the names a `ref` may use.
func visibleToolkitNames(ctx context.Context, q relationQuerier, schema string, access foldervisibility.Access) ([]string, error) {
	query := fmt.Sprintf(`SELECT DISTINCT t.name FROM %s.elitea_tools t WHERE t.type <> 'application'`, schema)
	var args []any
	if access.FolderRestrictions {
		query += " AND " + foldervisibility.ExclusionSQL(schema, "t.id", "$1", "$2")
		args = append(args, []string{"toolkit", "mcp"}, access.ActorID)
	}
	query += fmt.Sprintf(" ORDER BY t.name LIMIT %d", agentFileMaxKnownNames)
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the toolkit names: %w", err)
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("read the toolkit names: %w", err)
		}
		names = append(names, name)
	}
	return names, rows.Err()
}
