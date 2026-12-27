package plans

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// Redaction says how a field of a diff is kept.
type Redaction string

// The redactions. The zero value keeps the field whole.
const (
	// RedactNone: the value is in the open plan's diff and in its record.
	RedactNone Redaction = ""
	// RedactPersonal: the value (an address, a name) is in the open plan's diff,
	// which the person reads before applying, and is gone from the record that
	// outlives the plan.
	RedactPersonal Redaction = "personal"
	// RedactSecret: the value is never stored, not even while the plan is open.
	// The diff says that the field changes, and the fingerprint of the new value
	// stands for it.
	RedactSecret Redaction = "secret"
)

// DiffField is one changed field of a plan, before and after.
type DiffField struct {
	// Step is the index of the step the field belongs to.
	Step  int
	Field string
	// Before and After are JSON values. For RedactSecret they are ignored.
	Before, After json.RawMessage
	Redaction     Redaction
	// Fingerprint is the keyed fingerprint of a RedactSecret field's new value.
	Fingerprint string
}

// StepSpec is one step of a plan to make.
type StepSpec struct {
	// Kind is a registered step kind.
	Kind string
	// Entries are the action-table entries the step may be (more than one only
	// where a classifier splits the route).
	Entries []adminaccess.Action
	// Params are the input of the step. They stay in the plan's payload and are
	// deleted with it.
	Params json.RawMessage
	// Summary is the sentence the server writes for the step. It is stored in the
	// record, so it names no value that a record must not keep.
	Summary string
	// GrantsAccess marks a step that grants a person access (an invite, a role,
	// a member) or adds an outside endpoint (a toolkit, an MCP server, a host, a
	// provider): the plan then needs the person's confirmation on Main's plan
	// page whatever its danger.
	GrantsAccess bool
	// DependsOnEarlier marks a step whose preconditions an earlier step of the
	// plan creates (a parent made by step 1). Its state hash is checked just
	// before it runs, not before the first step.
	DependsOnEarlier bool
	// Slot makes the plan wait until its person entered the secret of this step.
	// The kind of the step has a slot (Kind.Slot).
	Slot bool
}

// NewPlan is a plan to store.
type NewPlan struct {
	// Person is who the plan is for and the credential it was made under: an
	// `mcp` client's token, or the assistant's run token.
	Person steprunner.Person
	// Tool is the plan tool, and Input its canonical arguments: the pair that
	// makes the plan's fingerprint. Input is never stored, but it is hashed into
	// the fingerprint, which is: so it names ids and holds no secret value. A
	// secret goes in the slot of a step (StepSpec.Slot).
	Tool    string
	Input   json.RawMessage
	Summary string
	Steps   []StepSpec
	Diff    []DiffField
	// Target is what the plan changes, by the name its person types to confirm
	// it. A plan of any level but none has a name.
	Target Target
}

func (in NewPlan) validate(kinds *Kinds) error {
	switch {
	case in.Tool == "" || len(in.Tool) > 128:
		return fmt.Errorf("%w: no tool", ErrInvalid)
	case in.Person.Kind != auth.CredentialKindMCP && in.Person.Kind != auth.CredentialKindRun:
		return fmt.Errorf("%w: a plan is made under an mcp or a run credential", ErrInvalid)
	case in.Person.TokenID == "":
		return fmt.Errorf("%w: a plan names its grant", ErrInvalid)
	case in.Person.ClientID == "" && !assistantTurn(in.Person):
		// Only the assistant's turn has a grant with no client: its grant is
		// its own row (assistantgrant), not a device session.
		return fmt.Errorf("%w: a plan names its grant and its client", ErrInvalid)
	case len(in.Steps) == 0 || len(in.Steps) > MaxSteps:
		return fmt.Errorf("%w: a plan has 1 to %d steps", ErrInvalid, MaxSteps)
	case len([]rune(in.Target.Name)) > maxTargetLen || strings.TrimSpace(in.Target.Name) != in.Target.Name:
		return fmt.Errorf("%w: the name of the target is too long or has outer spaces", ErrInvalid)
	case assistantTurn(in.Person) && in.Target.Name == "":
		// The person confirms in the console what the plan is about, so the plan
		// of the assistant always names it.
		return fmt.Errorf("%w: a plan of the assistant names its target", ErrInvalid)
	case len(in.Summary) > maxSummaryLen || len(in.Diff) > maxDiffEntries:
		return fmt.Errorf("%w: the summary or the diff is too long", ErrInvalid)
	}
	for i, step := range in.Steps {
		kind, ok := kinds.lookup(step.Kind)
		if !ok {
			return fmt.Errorf("%w: step %d has no registered kind", ErrInvalid, i)
		}
		if step.Slot && kind.Slot == nil {
			return fmt.Errorf("%w: step %d waits for a secret its kind does not take", ErrInvalid, i)
		}
		if len(step.Entries) == 0 || step.Summary == "" || len(step.Summary) > 500 || !json.Valid(step.Params) {
			return fmt.Errorf("%w: step %d lacks entries, a summary or valid input", ErrInvalid, i)
		}
		for _, entry := range step.Entries {
			if _, ok := adminaccess.ActionTable().Lookup(entry.Method, entry.Pattern, entry.Name); !ok {
				return fmt.Errorf("%w: step %d names an action that is not in the action table", ErrInvalid, i)
			}
		}
	}
	for _, field := range in.Diff {
		if field.Step < 0 || field.Step >= len(in.Steps) || field.Field == "" || len(field.Field) > 200 {
			return fmt.Errorf("%w: a diff field names no step or no field", ErrInvalid)
		}
	}
	return nil
}

// stepInfo is the record of a step, and the plan's level from all of them.
func stepInfo(i int, step StepSpec) StepInfo {
	info := StepInfo{Index: i, Kind: step.Kind, Summary: step.Summary, GrantsAccess: step.GrantsAccess}
	for _, entry := range step.Entries {
		info.Entries = append(info.Entries, EntryRef{Method: entry.Method, Pattern: entry.Pattern, Name: entry.Name})
		if entry.Permission != "" && !slices.Contains(info.Permissions, entry.Permission) {
			info.Permissions = append(info.Permissions, entry.Permission)
		}
		// An agent's token never runs a `token: never` entry, so a plan with one
		// would fail at its apply: only the person applies it, in the console.
		info.ConsoleOnly = info.ConsoleOnly || entry.ConsoleOnly ||
			entry.Token == adminaccess.TokenNever && entry.Danger != adminaccess.DangerCritical
		if rank(entry.Danger) > rank(info.Danger) {
			info.Danger = entry.Danger
		}
	}
	slices.Sort(info.Permissions)
	return info
}

func rank(d adminaccess.Danger) int {
	switch d {
	case adminaccess.DangerCritical:
		return 2
	case adminaccess.DangerDangerous:
		return 1
	}
	return 0
}

// levelOf is the highest danger of the steps, raised by the access and
// outside-endpoint rule: a plan that grants access or adds an outside endpoint
// is confirmed on Main's plan page whatever its danger, unless it is critical.
func levelOf(steps []StepInfo) (Level, bool) {
	level, consoleOnly, grants := LevelNone, false, false
	for _, step := range steps {
		consoleOnly = consoleOnly || step.ConsoleOnly
		grants = grants || step.GrantsAccess
		switch step.Danger {
		case adminaccess.DangerCritical:
			level = LevelCritical
		case adminaccess.DangerDangerous:
			if level != LevelCritical {
				level = LevelDangerous
			}
		}
	}
	if grants && level != LevelCritical {
		level = LevelAccess
	}
	return level, consoleOnly
}

// diffs builds the two forms of a diff: what the open plan shows its person,
// and what the record keeps.
func diffs(fields []DiffField) (open, record json.RawMessage, err error) {
	type entry struct {
		Step        int             `json:"step"`
		Field       string          `json:"field"`
		Before      json.RawMessage `json:"before,omitempty"`
		After       json.RawMessage `json:"after,omitempty"`
		Redacted    string          `json:"redacted,omitempty"`
		Fingerprint string          `json:"fingerprint,omitempty"`
	}
	opened, recorded := []entry{}, []entry{}
	for _, field := range fields {
		e := entry{Step: field.Step, Field: field.Field, Before: field.Before, After: field.After}
		for _, raw := range []*json.RawMessage{&e.Before, &e.After} {
			if len(*raw) > 0 && !json.Valid(*raw) {
				return nil, nil, fmt.Errorf("%w: a diff value is not JSON", ErrInvalid)
			}
		}
		switch field.Redaction {
		case RedactSecret:
			e.Before, e.After, e.Redacted, e.Fingerprint = nil, nil, string(RedactSecret), field.Fingerprint
			opened, recorded = append(opened, e), append(recorded, e)
		case RedactPersonal:
			opened = append(opened, e)
			e.Before, e.After, e.Redacted = nil, nil, string(RedactPersonal)
			recorded = append(recorded, e)
		default:
			opened, recorded = append(opened, e), append(recorded, e)
		}
	}
	if open, err = json.Marshal(opened); err != nil {
		return nil, nil, err
	}
	record, err = json.Marshal(recorded)
	return open, record, err
}

// canonical is the JSON of v with sorted keys and no spacing.
func canonical(raw json.RawMessage) string {
	var value any
	if len(bytes.TrimSpace(raw)) == 0 || json.Unmarshal(raw, &value) != nil {
		return string(raw)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return string(raw)
	}
	return string(encoded)
}

// AssistantClientID is the client a plan of the console assistant is stored
// under: the plan table names a client for every plan, and the assistant's
// grant is not a registered client.
const AssistantClientID = "console_assistant"

// assistantTurn says whether a person is the assistant's turn: a run credential
// that names its grant (ADR-0064 section 4).
func assistantTurn(person steprunner.Person) bool {
	return person.Kind == auth.CredentialKindRun && person.AssistantGrant != ""
}

// personOf is the person a stored plan was made for, as the resolver sees it.
// A plan made by the assistant is stored with the grant row's id as its token.
func (p Plan) personOf() steprunner.Person {
	person := steprunner.Person{
		UserID: p.PersonID, Kind: auth.CredentialKind(p.CredentialKind), TokenID: p.TokenID, ClientID: p.ClientID, Scopes: p.Scopes,
	}
	if person.Kind == auth.CredentialKindRun {
		person.AssistantGrant = p.TokenID
	}
	return person
}

// standing is the hash of the person's standing set now. A person with no
// administration access (suspended, removed, every role taken) hashes as none;
// a resolver that cannot answer is an error, never a match.
func (s *Service) standing(ctx context.Context, person steprunner.Person) (string, error) {
	user, err := person.User()
	if err != nil {
		return "", err
	}
	resolution, err := auth.ResolveStandingAdministration(ctx, s.cfg.Resolver, user)
	switch {
	case err == nil:
		return StandingHash(resolution), nil
	case errors.Is(err, auth.ErrPermissionDenied):
		return noStandingHash, nil
	}
	return "", fmt.Errorf("resolve the standing set of the person: %w", err)
}

func (s *Service) grant(ctx context.Context, person steprunner.Person) (string, error) {
	return s.cfg.Grants.Hash(ctx, GrantRef{
		PersonID: person.UserID, ClientID: person.ClientID, TokenID: person.TokenID, Assistant: assistantTurn(person),
	})
}

// Create stores a plan. The plan tools call it after they validated the input
// and read the state. It answers the plan, and false when the same input on the
// same state by the same grant had a plan already (the plan id is the
// idempotency key), which counts against no cap and no limit.
//
// It checks that every step's permission is in the person's standing set cut to
// the grant's scopes, records the hashes of that set, of the grant and of each
// step's state, and then, under one transaction lock shared by every server,
// counts the open plans and the plans of the hour and inserts: two plan calls
// cannot both pass the count.
func (s *Service) Create(ctx context.Context, in NewPlan) (Plan, bool, error) {
	if err := in.validate(s.cfg.Kinds); err != nil {
		return Plan{}, false, err
	}
	settings := s.cfg.Settings(ctx)
	if !settings.WritesEnabled {
		return Plan{}, false, ErrWritesDisabled
	}
	user, err := in.Person.User()
	if err != nil {
		return Plan{}, false, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	resolution, err := auth.ResolveStandingAdministration(ctx, s.cfg.Resolver, user)
	if errors.Is(err, auth.ErrPermissionDenied) {
		return Plan{}, false, ErrNoAccess
	}
	if err != nil {
		return Plan{}, false, fmt.Errorf("resolve the standing set of the person: %w", err)
	}
	infos := make([]StepInfo, len(in.Steps))
	state := StateReady
	for i, step := range in.Steps {
		infos[i] = stepInfo(i, step)
		if step.Slot {
			if s.cfg.Slots == nil {
				return Plan{}, false, ErrSlotsUnavailable
			}
			kind, _ := s.cfg.Kinds.lookup(step.Kind)
			infos[i].Slot = &SlotInfo{Sealer: kind.Slot.Sealer, Label: kind.Slot.Label, TakesReference: kind.Slot.Reference != nil}
			state = StatePendingSlots
		}
		// The permission a step is planned under: for an identity trust step, the
		// settings permission, since no scope opens the trust permission itself
		// (adminaccess.PlanPermission). The console apply asks for the entry's own.
		if !adminaccess.HoldsEntryPermission(resolution.Permissions, adminaccess.PlannedAs(step.Entries)) {
			return Plan{}, false, ErrNoAccess
		}
	}
	grantHash, err := s.grant(ctx, in.Person)
	if err != nil {
		return Plan{}, false, err
	}
	if grantHash == goneHash {
		return Plan{}, false, ErrStale
	}
	standing := StandingHash(resolution)
	payloads := make([]payload, len(in.Steps))
	stateHashes := make([]string, len(in.Steps))
	for i, step := range in.Steps {
		kind, _ := s.cfg.Kinds.lookup(step.Kind)
		hash, err := kind.State(ctx, step.Params)
		if err != nil {
			return Plan{}, false, fmt.Errorf("read the state of step %d: %w", i, err)
		}
		stateHashes[i] = hash
		payloads[i] = payload{Index: i, Params: step.Params, StateHash: hash, DependsOnEarlier: step.DependsOnEarlier}
	}
	openDiff, recordDiff, err := diffs(in.Diff)
	if err != nil {
		return Plan{}, false, err
	}
	fingerprint := keyedDigest(s.cfg.FingerprintKey, "plan", fmt.Sprint(in.Person.UserID), in.Person.ClientID, in.Person.TokenID, in.Tool,
		canonical(in.Input), standing, grantHash, strings.Join(stateHashes, ","))
	level, consoleOnly := levelOf(infos)
	if (level != LevelNone || consoleOnly) && in.Target.Name == "" {
		return Plan{}, false, fmt.Errorf("%w: a plan that needs a confirmation names its target", ErrInvalid)
	}
	id, err := newPlanID()
	if err != nil {
		return Plan{}, false, err
	}
	stepsJSON, _ := json.Marshal(infos)
	payloadJSON, _ := json.Marshal(payloads)

	tx, err := s.cfg.Pool.Begin(ctx)
	if err != nil {
		return Plan{}, false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := lockTx(ctx, tx, lockCreate); err != nil {
		return Plan{}, false, err
	}
	if _, err := CloseDue(ctx, tx, 200); err != nil {
		return Plan{}, false, err
	}
	var existing string
	err = tx.QueryRow(ctx, `
		SELECT id FROM elitea_auth.admin_plans
		 WHERE person_id = $1 AND client_id = $2 AND fingerprint = $3 AND state IN ('pending_slots', 'ready', 'applying')`,
		in.Person.UserID, clientOf(in.Person), fingerprint).Scan(&existing)
	if err == nil {
		plan, err := load(ctx, tx, existing, in.Person.UserID)
		if err != nil {
			return Plan{}, false, err
		}
		return s.finish(plan), false, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Plan{}, false, err
	}
	var own, all int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE person_id = $1), count(*)
		  FROM elitea_auth.admin_plans WHERE state IN ('pending_slots', 'ready', 'applying')`, in.Person.UserID).Scan(&own, &all); err != nil {
		return Plan{}, false, err
	}
	if own >= settings.PendingPerPerson {
		return Plan{}, false, &CapError{Limit: settings.PendingPerPerson}
	}
	if all >= settings.PendingPerDeployment {
		return Plan{}, false, &CapError{Deployment: true, Limit: settings.PendingPerDeployment}
	}
	if err := s.checkRate(ctx, tx, in.Person.UserID, clientOf(in.Person), settings.RateLimits.PlansPerHour, LimitPlans); err != nil {
		return Plan{}, false, err
	}
	clientID := in.Person.ClientID
	if clientID == "" {
		clientID = AssistantClientID
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO elitea_auth.admin_plans
		    (id, person_id, client_id, token_id, scopes, credential_kind, tool, fingerprint, state, level, console_only, summary,
		     steps, redacted_diff, standing_hash, grant_hash, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, now() + make_interval(secs => $17))`,
		id, in.Person.UserID, clientID, in.Person.TokenID, nonNilSlice(in.Person.Scopes), string(in.Person.Kind), in.Tool,
		fingerprint, string(state), string(level), consoleOnly, in.Summary, stepsJSON, recordDiff, standing, grantHash,
		TTL.Seconds()); err != nil {
		return Plan{}, false, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO elitea_auth.admin_plan_payloads (plan_id, steps, diff, target_name, people_reached, projects_reached)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		id, payloadJSON, openDiff, in.Target.Name, in.Target.People, in.Target.Projects); err != nil {
		return Plan{}, false, err
	}
	plan, err := load(ctx, tx, id, in.Person.UserID)
	if err != nil {
		return Plan{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Plan{}, false, err
	}
	// The answer to the client carries the open form of the diff (names and
	// addresses) only when the client may be shown personal data, by the decision
	// the read tools use; otherwise it carries the recorded form. The page of the
	// plan reads the open form from its payload.
	plan.Target = in.Target
	if adminaccess.DecidePersonalData(in.Person.Scopes, settings.PersonalDataExternal) == adminaccess.PersonalDataShown {
		plan.Diff = openDiff
	}
	if plan.Slots, err = slotStates(ctx, s.cfg.Pool, plan); err != nil {
		return Plan{}, false, err
	}
	return s.finish(plan), true, nil
}

// The two counts of the hour. The window is the last hour on the database's
// clock, and the limit-th most recent event decides when the next slot opens.
const (
	plansOfTheHourSQL = `
		SELECT (SELECT created_at FROM elitea_auth.admin_plans
		         WHERE person_id = $1 AND client_id = $2 AND created_at > now() - interval '1 hour'
		         ORDER BY created_at DESC OFFSET $3 LIMIT 1), now()`
	appliesOfTheHourSQL = `
		SELECT (SELECT apply_started_at FROM elitea_auth.admin_plans
		         WHERE person_id = $1 AND client_id = $2 AND apply_started_at > now() - interval '1 hour'
		         ORDER BY apply_started_at DESC OFFSET $3 LIMIT 1), now()`
)

// checkRate refuses when the person and client already made as many plans (or
// applies) in the last hour as the limit allows, and raises
// resource.rate_limited. The caller holds a transaction lock that serialises
// the count with the write that follows.
func (s *Service) checkRate(ctx context.Context, tx pgx.Tx, person objectids.UserID, client string, limit int, name string) error {
	if limit <= 0 {
		return &RateError{Limit: name, RetryAfter: time.Hour}
	}
	query := plansOfTheHourSQL
	if name == LimitApplies {
		query = appliesOfTheHourSQL
	}
	var at *time.Time
	var now time.Time
	if err := tx.QueryRow(ctx, query, person, client, limit-1).Scan(&at, &now); err != nil {
		return err
	}
	if at == nil {
		return nil
	}
	s.cfg.Signal(ctx, accesssignal.Refusal{
		Kind: accesssignal.KindResourceRateLimited, Reason: name, UserGUID: person,
		EntityKind: accesssignal.EntityMCPClient, EntityID: client,
	})
	return &RateError{Limit: name, RetryAfter: retryAfter(*at, now)}
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// clientOf is the client a person's plans are counted under.
func clientOf(person steprunner.Person) string {
	if person.ClientID == "" {
		return AssistantClientID
	}
	return person.ClientID
}
