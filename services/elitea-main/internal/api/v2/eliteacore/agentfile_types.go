package eliteacore

// The agent file routes (ADR-0070, issues 4562 to 4565): the plan route reads
// one `elitea.agent/v1` file with the server's own import rules and says what
// an apply would do; the apply route writes it as a draft. This file holds the
// wire types and the codes. The reader is agentfile_parse.go, the checks are
// agentfile_eval.go, the write is agentfile_write.go and the handlers are
// agentfile_handler.go.

import "sort"

// The limits of a file are the import limits of the web reader
// (apps/elitea-web/src/features/agent-lifecycle/lib/parseAgentMarkdown.ts and
// importZip.ts): one Markdown file is at most 1 MiB, a zip has at most 50
// entries and at most 10 MiB unpacked, an avatar file at most 2 MiB. The depth
// bound is the server's own: a front matter is a list of settings, and no
// real one nests deeper.
const (
	agentFileMaxBytes       = 1 << 20
	agentFileMaxZipEntries  = 50
	agentFileMaxZipTotal    = 10 << 20
	agentFileMaxAvatarBytes = 2 << 20
	agentFileMaxDepth       = 32
	agentFileMaxNodes       = 200000
	// agentFileMaxBody is the base64 text of the largest zip, and the cap of
	// the request body.
	agentFileMaxBase64 = 14000000
	agentFileMaxBody   = agentFileMaxBase64 + 4096
	// agentFileMaxKnownNames bounds the toolkit names a refusal lists.
	agentFileMaxKnownNames = 200
	// agentFileMaxValueText is the length a changed value is cut at in the
	// answer.
	agentFileMaxValueText = 4096
)

// The codes of a refusal (AgentFileProblemCode in v2.yaml).
const (
	problemFileUnreadable          = "file_unreadable"
	problemFileTooLarge            = "file_too_large"
	problemSchemaUnsupported       = "schema_unsupported"
	problemKeyMissing              = "key_missing"
	problemKeyInvalid              = "key_invalid"
	problemNameMissing             = "name_missing"
	problemImportInvalid           = "import_invalid"
	problemAgentTypeChanged        = "agent_type_changed"
	problemReferenceMissing        = "reference_missing"
	problemReferenceAmbiguous      = "reference_ambiguous"
	problemSecretInFile            = "secret_in_file"
	problemTagsDiffer              = "tags_differ"
	problemPipelineReferences      = "pipeline_references"
	problemAdoptNeeded             = "adopt_needed"
	problemAdoptAmbiguous          = "adopt_ambiguous"
	problemDependencyCycle         = "dependency_cycle"
	problemKeyConflict             = "key_conflict"
	problemPublishedVersion        = "published_version"
	problemDrift                   = "drift"
	problemLiveBinding             = "live_binding"
	problemTaggedVersion           = "tagged_version"
	problemExpectedRevisionMissing = "expected_revision_required"
	problemTokenProjectMismatch    = "token_project_mismatch"
	problemInvalidRequest          = "invalid_request"
	problemPermissionMissing       = "permission_missing"
	problemInstalledAgent          = "installed_agent"
)

// The codes of a warning (AgentFileWarning).
const (
	warnSkillsNotApplied    = "skills_not_applied"
	warnNestedNotApplied    = "nested_not_applied"
	warnAvatarNotApplied    = "avatar_not_applied"
	warnCreateOnlyIgnored   = "create_only_ignored"
	warnToolkitSettings     = "toolkit_settings_ignored"
	warnToolkitWillCreate   = "toolkit_will_be_created"
	warnGrantLapses         = "grant_lapses"
	warnKeyDerived          = "key_derived"
	warnFieldNotRead        = "field_not_read"
	reasonTierNotLow        = "tier_not_low"
	reasonActiveGrant       = "active_grant"
	bindingKindWebhook      = "webhook"
	bindingKindSchedule     = "schedule"
	bindingKindTrigger      = "trigger"
	actionCreate            = "create"
	actionUpdate            = "update"
	actionNoop              = "noop"
	appliedCreated          = "created"
	appliedUpdated          = "updated"
	appliedNoop             = "noop"
	agentFileSchema         = AgentFileSchema
	agentFileVersionDefault = "base"
)

// conflictProblems are the codes that answer 409: the state of the server.
var conflictProblems = map[string]bool{
	problemAdoptNeeded: true, problemAdoptAmbiguous: true, problemKeyConflict: true,
	problemPublishedVersion: true, problemDrift: true, problemLiveBinding: true, problemTaggedVersion: true,
	problemInstalledAgent: true,
}

// agentBinding is one thing that runs a version without a person.
type agentBinding struct {
	Kind  string  `json:"kind"`
	ID    *string `json:"id"`
	Name  string  `json:"name"`
	State string  `json:"state"`
	Grant bool    `json:"grant"`
	// Via names the agent that attaches the version when the binding is its.
	Via string `json:"via,omitempty"`
}

// agentProblem is one refusal.
type agentProblem struct {
	Code     string         `json:"code"`
	Path     string         `json:"path"`
	Message  string         `json:"message"`
	Rule     string         `json:"rule,omitempty"`
	Names    []string       `json:"names,omitempty"`
	Paths    []string       `json:"paths,omitempty"`
	Bindings []agentBinding `json:"bindings,omitempty"`
	Reason   string         `json:"reason,omitempty"`
}

// agentWarning is something worth knowing that refuses nothing.
type agentWarning struct {
	Code    string   `json:"code"`
	Path    string   `json:"path"`
	Message string   `json:"message"`
	Names   []string `json:"names,omitempty"`
}

// agentChange is one path of the definition that an apply would change.
type agentChange struct {
	Path   string `json:"path"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

type agentOverride struct {
	Requested bool `json:"requested"`
	Permitted bool `json:"permitted"`
}

// agentPlan is the answer of the plan route (AgentFilePlan).
type agentPlan struct {
	Action            string            `json:"action"`
	Key               string            `json:"key"`
	Name              string            `json:"name"`
	Version           string            `json:"version"`
	AgentType         string            `json:"agent_type"`
	ApplicationID     *string           `json:"application_id"`
	VersionID         *string           `json:"version_id"`
	CreatesVersion    bool              `json:"creates_version"`
	Adopt             bool              `json:"adopt"`
	RiskTier          string            `json:"risk_tier"`
	Changes           []agentChange     `json:"changes"`
	Problems          []agentProblem    `json:"problems"`
	Warnings          []agentWarning    `json:"warnings"`
	Bindings          []agentBinding    `json:"bindings"`
	DependsOn         []agentDependency `json:"depends_on"`
	CurrentRevision   *int              `json:"current_revision"`
	LastAppliedDigest *string           `json:"last_applied_digest"`
	ChangedOutsideGit bool              `json:"changed_outside_git"`
	FileDigest        string            `json:"file_digest"`
	AllowLive         agentOverride     `json:"allow_live"`
}

// agentApplied is the answer of the apply route (AgentFileApplied).
type agentApplied struct {
	Action        string         `json:"action"`
	Key           string         `json:"key"`
	ApplicationID string         `json:"application_id"`
	VersionID     string         `json:"version_id"`
	Version       string         `json:"version"`
	Revision      int            `json:"revision"`
	FileDigest    string         `json:"file_digest"`
	Changes       []agentChange  `json:"changes"`
	Warnings      []agentWarning `json:"warnings"`
}

// agentRefusal is the body of a refused request (AgentFileRefusal).
type agentRefusal struct {
	Error    string         `json:"error"`
	Code     string         `json:"code"`
	Problems []agentProblem `json:"problems"`
}

// newAgentRefusal orders the problems, the faults of the file before the
// state of the server, and names the first.
func newAgentRefusal(problems []agentProblem) agentRefusal {
	ordered := append([]agentProblem(nil), problems...)
	sort.SliceStable(ordered, func(i, j int) bool {
		return !conflictProblems[ordered[i].Code] && conflictProblems[ordered[j].Code]
	})
	refusal := agentRefusal{Problems: ordered}
	if len(ordered) > 0 {
		refusal.Error, refusal.Code = ordered[0].Message, ordered[0].Code
	}
	return refusal
}

// status is the HTTP status of a refusal: 422 when any problem is a fault of
// the file, else 409 when any is the state of the server, else 400.
func (r agentRefusal) status() int {
	status := 400
	for _, problem := range r.Problems {
		switch {
		case problem.Code == problemPermissionMissing:
			status = 403
		case problem.Code == problemExpectedRevisionMissing || problem.Code == problemInvalidRequest:
		case conflictProblems[problem.Code]:
			if status != 403 {
				status = 409
			}
		default:
			return 422
		}
	}
	return status
}
