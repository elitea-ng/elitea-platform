package adminmcp

// plan_onboard_team (ADR-0064 decision 3; story M1.6, issue 3825): a project,
// the people who join it with their project roles, and an optional budget.
//
// Invites and roles grant access, so every plan of this tool is confirmed by
// the person on the plan page of Main, whatever its danger: the member step is
// declared as one that grants access, and the plan store raises the level of
// the plan from that declaration. The tool has no step that assigns an
// administrator role. A role it takes is a project role, the name of one that
// the project has or will have, and the platform administration roles are not
// project roles.
//
// Planning reads the platform's own rows and nothing else. Applying a step goes
// through the routes the console uses (the project create route, the project
// member route) and, for the budget, through the budgets store behind the PUT
// that plan_set_budget uses. Each step's state hash covers what the step needs
// to still be true: the project name is free, each project role exists, and for
// a project that already exists, who is a member of it.
//
// The tool's input:
//
//	project_name             the project to create
//	members                  [{email, role}]: the people and their project role
//	monthly_limit            optional budget of the new project, USD a month
//	also_add_to_project_ids  optional existing projects the same people join too
//
// A person is given one role per entry; the steps are one per role and project,
// so a member route is called with one role and the addresses that have it.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/budgets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/personalproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consolemode"
)

// ToolPlanOnboardTeam is the name of the tool.
const ToolPlanOnboardTeam = "plan_onboard_team"

// The step kinds of the tool.
const (
	KindOnboardProject = "onboard.create_project"
	KindOnboardMembers = "onboard.add_members"
	KindOnboardBudget  = "onboard.set_budget"
)

// The routes of the tool, as the action table lists them.
const (
	createProjectRoute = "/api/v2/projects/project/{mode}"
	projectMemberRoute = "/api/v2/admin/users/administration/{projectID}"
)

const (
	// noProjectCreateOperation: v2.yaml names the default mode of the route only.
	noProjectCreateOperation = "v2.yaml names POST /projects/project/default only, and this is the administration mode"
	// noMemberOperation: the contract spells the path parameter another way.
	noMemberOperation = "v2.yaml writes this path with {project_id}, and the action table with {projectID}"
	maxTeamMembers    = 50
	maxExtraProjects  = 10
	maxProjectName    = 100
)

// OnboardTeamDecl is the declaration of plan_onboard_team: the project create,
// the member step, which grants access, and the budget of the new project.
var OnboardTeamDecl = WriteDecl{
	Tool: ToolPlanOnboardTeam,
	Entries: []EntryDecl{
		{Method: http.MethodPost, Pattern: createProjectRoute, Confirmation: plans.LevelNone, NoOperation: noProjectCreateOperation},
		{Method: http.MethodPost, Pattern: projectMemberRoute, GrantsAccess: true, Confirmation: plans.LevelAccess, NoOperation: noMemberOperation},
		{Method: http.MethodPut, Pattern: projectBudgetRoute, Confirmation: plans.LevelNone, NoOperation: noBudgetOperation},
	},
}

// RoleInfo is a project role as the plan sees it: its name and the permissions it
// holds. The hash of a step covers both, so a role that gained a permission after
// the plan was made is no longer the role the person confirmed.
type RoleInfo struct {
	Name        string
	Permissions []string
}

// administratorRights are the permissions that the action table marks console
// only: assigning an administrator role, editing the role matrix or a role,
// binding a group to an administration role, changing identity trust. A project
// role that holds one is an administrator right in disguise, which this tool
// never gives (ADR-0064: those steps are the console's).
var administratorRights = sync.OnceValue(func() map[string]bool {
	rights := map[string]bool{}
	for _, action := range adminaccess.ActionTable().Entries() {
		if action.ConsoleOnly {
			rights[action.Permission] = true
		}
	}
	return rights
})

// roleRefused reports whether a role may not be given by this tool.
func roleRefused(role RoleInfo) bool {
	rights := administratorRights()
	return slices.ContainsFunc(role.Permissions, func(permission string) bool { return rights[permission] })
}

// roleState is what a plan covers of a role: its name, whether it exists and
// what it allows.
func roleState(roles []RoleInfo, name string) string {
	for _, role := range roles {
		if role.Name == name {
			permissions := slices.Clone(role.Permissions)
			slices.Sort(permissions)
			return stateHash("role", name, strings.Join(permissions, ","), strconv.FormatBool(roleRefused(role)))
		}
	}
	return stateHash("role", name, "absent")
}

// roleAllows is what the confirmation shows of a role in short: how many
// permissions it holds and the first of them, as data.
func roleAllows(role RoleInfo) map[string]any {
	permissions := slices.Clone(role.Permissions)
	slices.Sort(permissions)
	shown := permissions
	if len(shown) > 8 {
		shown = shown[:8]
	}
	return map[string]any{"permission_count": len(permissions), "first_permissions": shown}
}

// OnboardFacts is what the tool reads of the platform's own rows.
type OnboardFacts interface {
	// ProjectByName finds a project by its exact name, for the check that a name
	// is free. A step never finds the project it made this way.
	ProjectByName(ctx context.Context, name string) (objectids.ProjectID, bool, error)
	// ProjectName is the name of a project, to show beside its id.
	ProjectName(ctx context.Context, project objectids.ProjectID) (string, bool, error)
	// Roles are the project roles of a project. The zero id is a project that
	// does not exist yet: the roles a new project is given.
	Roles(ctx context.Context, project objectids.ProjectID) ([]RoleInfo, error)
	// Members answers which of the addresses (lower case) are members of the
	// project already.
	Members(ctx context.Context, project objectids.ProjectID, emails []string) ([]string, error)
}

// OnboardDeps are what plan_onboard_team and its step kinds use.
type OnboardDeps struct {
	Runner  *steprunner.Runner
	Plans   PlanMaker
	Facts   OnboardFacts
	Routes  RouteCaller
	Budgets BudgetStore
	// Writes answers whether the deployment's writes are on now.
	Writes func(ctx context.Context) bool
}

const onboardInputSchema = `{"type":"object","properties":{` +
	`"project_name":{"type":"string","minLength":1,"maxLength":100,"description":"The name of the project to create. It must not exist yet."},` +
	`"members":{"type":"array","minItems":1,"maxItems":50,"description":"The people who join the project, each with one project role.","items":{"type":"object",` +
	`"properties":{"email":{"type":"string","maxLength":254,"description":"The e-mail address of the person."},` +
	`"role":{"type":"string","minLength":1,"maxLength":100,"description":"The name of a project role, for example one of those the console offers when a member is added."}},` +
	`"required":["email","role"],"additionalProperties":false}},` +
	`"monthly_limit":{"type":"number","minimum":0,"description":"Optional. The budget of the new project in USD a month, at most two decimals."},` +
	`"also_add_to_project_ids":{"type":"array","maxItems":10,"description":"Optional. The GUIDs of existing projects that the same people join with the same roles.","items":{"type":"string","format":"uuid"}}` +
	`},"required":["project_name","members"],"additionalProperties":false}`

// OnboardTools builds plan_onboard_team.
func OnboardTools(deps OnboardDeps) []Tool {
	decl := OnboardTeamDecl
	return []Tool{{
		Name: ToolPlanOnboardTeam, Title: "Plan the onboarding of a team", Writes: true, AnyScope: true, Declaration: &decl,
		Reaches: decl.Reaches(),
		Description: "Plans a new project and the people who join it: each address with one project role, and an optional " +
			"monthly budget for the project. The same people can join existing projects too. Changes nothing yet: it checks " +
			"that the project name is free and that each role exists, shows the difference and answers a plan id and the " +
			"console link. Invites and roles give access, so the person must always confirm the plan on the plan page of " +
			"the console before it applies; call apply_plan with the plan id and follow the link it answers. " +
			"The plan is stale if the name is taken, an address joins, or a role goes away before it is applied. " +
			"This tool assigns no administrator role.",
		InputSchema: json.RawMessage(onboardInputSchema), OutputSchema: json.RawMessage(planOutputSchema),
		Annotations: &Annotations{Idempotent: true},
		Opens: func(granted []string) bool {
			for _, entry := range decl.Entries {
				row, ok := adminaccess.ActionTable().Lookup(entry.Method, entry.Pattern, entry.Name)
				if ok && adminaccess.AgentScopeOpens(granted, row.Permission, adminaccess.ScopeRead) {
					return true
				}
			}
			return false
		},
		Run: func(ctx context.Context, user auth.User, arguments json.RawMessage) (any, error) {
			return deps.plan(ctx, user, arguments)
		},
	}}
}

// teamMember is one person of the input, in the form the member route reads it.
type teamMember struct {
	Email string `json:"email"`
	Role  string `json:"role"`
}

type onboardInput struct {
	ProjectName  string                `json:"project_name"`
	Members      []teamMember          `json:"members"`
	MonthlyLimit json.RawMessage       `json:"monthly_limit"`
	Also         []objectids.ProjectID `json:"also_add_to_project_ids"`
}

// parseOnboardInput reads and checks the arguments. The error names the
// argument that is refused, from a closed set, never a value.
func parseOnboardInput(arguments json.RawMessage) (onboardInput, error) {
	var in onboardInput
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		var probe struct {
			Also json.RawMessage `json:"also_add_to_project_ids"`
		}
		if json.Unmarshal(arguments, &probe) == nil && len(probe.Also) > 0 && json.Unmarshal(probe.Also, &in.Also) != nil {
			return in, &ArgumentError{Argument: "also_add_to_project_ids"}
		}
		return in, &ArgumentError{}
	}
	in.ProjectName = strings.TrimSpace(in.ProjectName)
	switch {
	case in.ProjectName == "" || utf8.RuneCountInString(in.ProjectName) > maxProjectName ||
		personalproject.ReservedName(in.ProjectName):
		return in, &ArgumentError{Argument: "project_name"}
	case len(in.Members) == 0 || len(in.Members) > maxTeamMembers:
		return in, &ArgumentError{Argument: "members"}
	case len(in.Also) > maxExtraProjects:
		return in, &ArgumentError{Argument: "also_add_to_project_ids"}
	}
	seen := map[string]bool{}
	for i, member := range in.Members {
		address, ok := eliteacore.InviteAddress(member.Email)
		role := strings.TrimSpace(member.Role)
		if !ok || role == "" || utf8.RuneCountInString(role) > maxProjectName || seen[address] {
			return in, &ArgumentError{Argument: "members"}
		}
		seen[address] = true
		in.Members[i] = teamMember{Email: address, Role: role}
	}
	for i, id := range in.Also {
		if !id.Valid() || slices.Contains(in.Also[:i], id) {
			return in, &ArgumentError{Argument: "also_add_to_project_ids"}
		}
	}
	if in.MonthlyLimit != nil {
		text := string(bytes.TrimSpace(in.MonthlyLimit))
		if text == "null" || !limitPattern.MatchString(text) {
			return in, &ArgumentError{Argument: "monthly_limit"}
		}
	}
	return in, nil
}

func (d OnboardDeps) writes(ctx context.Context) bool { return d.Writes != nil && d.Writes(ctx) }

func (d OnboardDeps) plan(ctx context.Context, user auth.User, arguments json.RawMessage) (any, error) {
	person, err := steprunner.PersonOf(user)
	if err != nil {
		return nil, err
	}
	in, invalid := parseOnboardInput(arguments)
	entries := onboardEntries(in)
	if invalid != nil {
		return d.Runner.Run(ctx, person, steprunner.Step{
			Tool: ToolPlanOnboardTeam, View: "arguments", Route: createProjectRoute, Method: http.MethodPost, Plan: true,
			Entries: entries[:1], Arguments: arguments,
		}, func(context.Context, steprunner.Facts) (steprunner.Outcome, error) {
			return steprunner.Outcome{}, invalid
		})
	}
	ref := &steprunner.PlanRef{Op: steprunner.OpCreate}
	return d.Runner.Run(ctx, person, steprunner.Step{
		Tool: ToolPlanOnboardTeam, View: "plan", Route: entries[0].Pattern, Method: entries[0].Method, Plan: true,
		Entries: entries[:1], Arguments: arguments, Ref: ref,
	}, func(ctx context.Context, facts steprunner.Facts) (steprunner.Outcome, error) {
		if !d.writes(ctx) {
			return steprunner.Outcome{}, writesOff()
		}
		for _, entry := range entries[1:] {
			if refusal := admitPlanEntry(ctx, facts, entry); refusal != nil {
				return steprunner.Outcome{}, refusal
			}
		}
		plan, err := d.makePlan(ctx, person, in, arguments)
		if err != nil {
			return steprunner.Outcome{}, err
		}
		ref.ID = plan.ID
		return steprunner.Outcome{Value: viewOf(plan, ""), Count: 1}, nil
	})
}

// onboardEntries are the entries the input's steps will be: the project create
// first, then the member route, then the budget when the input has one.
func onboardEntries(in onboardInput) []adminaccess.Action {
	table := adminaccess.ActionTable()
	var entries []adminaccess.Action
	for _, entry := range OnboardTeamDecl.Entries {
		if entry.Pattern == projectBudgetRoute && in.MonthlyLimit == nil {
			continue
		}
		if row, ok := table.Lookup(entry.Method, entry.Pattern, entry.Name); ok {
			entries = append(entries, row)
		}
	}
	return entries
}

// onboardParams is what a step keeps while its plan is open. It holds addresses
// (personal data, deleted with the payload when the plan ends) and no secret.
type onboardParams struct {
	// NewProject marks a step of the project that this plan creates: it finds the
	// project by the id that the receipt of step FromStep holds. ProjectID is set
	// for an existing project instead.
	NewProject  bool                `json:"new_project,omitempty"`
	FromStep    int                 `json:"from_step,omitempty"`
	ProjectName string              `json:"project_name,omitempty"`
	ProjectID   objectids.ProjectID `json:"project_id,omitzero"`
	Role        string              `json:"role,omitempty"`
	Emails      []string            `json:"emails,omitempty"`
	Body        json.RawMessage     `json:"body,omitempty"`
	// Base is the state hash of what the plan was built from.
	Base string `json:"base,omitempty"`
}

func (d OnboardDeps) makePlan(ctx context.Context, person steprunner.Person, in onboardInput, arguments json.RawMessage) (plans.Plan, error) {
	if _, taken, err := d.Facts.ProjectByName(ctx, in.ProjectName); err != nil {
		return plans.Plan{}, err
	} else if taken {
		return plans.Plan{}, &ArgumentError{Argument: "project_name"}
	}
	byRole := map[string][]string{}
	for _, member := range in.Members {
		byRole[member.Role] = append(byRole[member.Role], member.Email)
	}
	roles := make([]string, 0, len(byRole))
	for role := range byRole {
		roles = append(roles, role)
	}
	slices.Sort(roles)

	var (
		steps   []plans.StepSpec
		diff    []plans.DiffField
		summary []string
	)
	add := func(step plans.StepSpec, fields ...plans.DiffField) {
		for i := range fields {
			fields[i].Step = len(steps)
		}
		steps, diff = append(steps, step), append(diff, fields...)
		summary = append(summary, step.Summary)
	}
	null := json.RawMessage("null")
	sentence := fmt.Sprintf("Create the project %q.", in.ProjectName)
	step, err := OnboardTeamDecl.Spec(KindOnboardProject, OnboardTeamDecl.entry2(http.MethodPost, createProjectRoute),
		jsonOf(onboardParams{ProjectName: in.ProjectName, Base: projectNameHash(in.ProjectName, true)}), sentence)
	if err != nil {
		return plans.Plan{}, err
	}
	add(step, plans.DiffField{Field: "project.name", Before: null, After: jsonOf(in.ProjectName)})

	central, err := d.Facts.Roles(ctx, objectids.ProjectID{})
	if err != nil {
		return plans.Plan{}, err
	}
	for _, role := range roles {
		info, found := roleNamed(central, role)
		if !found || roleRefused(info) {
			return plans.Plan{}, &ArgumentError{Argument: "members"}
		}
		emails := byRole[role]
		slices.Sort(emails)
		params := onboardParams{NewProject: true, ProjectName: in.ProjectName, Role: role, Emails: emails, Base: membersHash(roleState(central, role), nil)}
		sentence := fmt.Sprintf("Add %d %s to the new project as %q.", len(emails), peopleWord(len(emails)), role)
		step, err := OnboardTeamDecl.Spec(KindOnboardMembers, OnboardTeamDecl.entry2(http.MethodPost, projectMemberRoute), jsonOf(params), sentence)
		if err != nil {
			return plans.Plan{}, err
		}
		step.DependsOnEarlier = true
		add(step,
			plans.DiffField{Field: "members." + role, Before: json.RawMessage("[]"), After: jsonOf(emails), Redaction: plans.RedactPersonal},
			plans.DiffField{Field: "role." + role + ".allows", Before: null, After: jsonOf(roleAllows(info))})
	}
	for _, project := range in.Also {
		name, exists, err := d.Facts.ProjectName(ctx, project)
		if err != nil {
			return plans.Plan{}, err
		}
		if !exists {
			return plans.Plan{}, &ArgumentError{Argument: "also_add_to_project_ids"}
		}
		projectRoles, err := d.Facts.Roles(ctx, project)
		if err != nil {
			return plans.Plan{}, err
		}
		for i, role := range roles {
			emails := byRole[role]
			joined, err := d.Facts.Members(ctx, project, emails)
			if err != nil {
				return plans.Plan{}, err
			}
			info, found := roleNamed(projectRoles, role)
			if !found || roleRefused(info) || len(joined) > 0 {
				return plans.Plan{}, &ArgumentError{Argument: "also_add_to_project_ids"}
			}
			params := onboardParams{ProjectID: project, Role: role, Emails: emails, Base: membersHash(roleState(projectRoles, role), joined)}
			sentence := fmt.Sprintf("Add %d %s to project %s as %q.", len(emails), peopleWord(len(emails)), project, role)
			step, err := OnboardTeamDecl.Spec(KindOnboardMembers, OnboardTeamDecl.entry2(http.MethodPost, projectMemberRoute), jsonOf(params), sentence)
			if err != nil {
				return plans.Plan{}, err
			}
			fields := []plans.DiffField{{
				Field: "project." + project.String() + ".members." + role, Before: json.RawMessage("[]"), After: jsonOf(emails),
				Redaction: plans.RedactPersonal,
			}, {Field: "project." + project.String() + ".role." + role + ".allows", Before: null, After: jsonOf(roleAllows(info))}}
			if i == 0 {
				// The name beside the id, once per project.
				fields = append(fields, plans.DiffField{Field: "project." + project.String() + ".name", Before: null, After: jsonOf(name)})
			}
			add(step, fields...)
		}
	}
	if in.MonthlyLimit != nil {
		limit := normalLimit(string(bytes.TrimSpace(in.MonthlyLimit)))
		body := jsonOf(mergedBody{MonthlyLimit: json.RawMessage(limit), Enabled: true})
		if _, err := budgets.ParseWrite(bytes.NewReader(body)); err != nil {
			return plans.Plan{}, &ArgumentError{Argument: "monthly_limit"}
		}
		sentence := "Set the monthly limit of the new project to " + limit + " USD."
		step, err := OnboardTeamDecl.Spec(KindOnboardBudget, OnboardTeamDecl.entry2(http.MethodPut, projectBudgetRoute),
			jsonOf(onboardParams{NewProject: true, ProjectName: in.ProjectName, Body: body, Base: budgetHash(in.ProjectName, body)}), sentence)
		if err != nil {
			return plans.Plan{}, err
		}
		step.DependsOnEarlier = true
		add(step, plans.DiffField{Field: "project.monthly_limit", Before: null, After: json.RawMessage(limit)})
	}
	people, projectCount := len(in.Members), 1+len(in.Also)
	plan, _, err := d.Plans.Create(pinned(ctx), plans.NewPlan{
		Person: person, Tool: ToolPlanOnboardTeam, Input: canonicalJSON(arguments),
		Summary: strings.Join(summary, " "), Steps: steps, Diff: diff,
		Target: plans.Target{Name: in.ProjectName, People: &people, Projects: &projectCount},
	})
	if err != nil {
		return plans.Plan{}, planFailureOf(err)
	}
	return plan, nil
}

func roleNamed(roles []RoleInfo, name string) (RoleInfo, bool) {
	for _, role := range roles {
		if role.Name == name {
			return role, true
		}
	}
	return RoleInfo{}, false
}

func peopleWord(n int) string {
	if n == 1 {
		return "person"
	}
	return "people"
}

// entry2 finds a declared entry of a method and a pattern.
func (d WriteDecl) entry2(method, pattern string) EntryDecl {
	entry, _ := d.Entry(method, pattern, "")
	return entry
}

/* ── the state hashes ───────────────────────────────────────────────────── */

// projectNameHash covers the precondition of the project step: the name is
// still free (taken false) or not.
func projectNameHash(name string, free bool) string {
	return stateHash(KindOnboardProject, name, strconv.FormatBool(free))
}

// membersHash covers the preconditions of a member step: the role, with what it
// allows, and who of the addresses is a member of the project already. A project
// that the plan creates has none.
func membersHash(role string, joined []string) string {
	joined = slices.Clone(joined)
	slices.Sort(joined)
	return stateHash(KindOnboardMembers, role, strings.Join(joined, ","))
}

// budgetHash covers the limit the step sets, read out of its body: the store of
// the plan keeps the body as jsonb, which spells it differently (spaces, the
// order of keys), so the text of the body is not what is compared.
func budgetHash(name string, body json.RawMessage) string {
	var set struct {
		MonthlyLimit json.Number `json:"monthly_limit"`
		Enabled      bool        `json:"enabled"`
	}
	_ = json.Unmarshal(body, &set)
	return stateHash(KindOnboardBudget, name, set.MonthlyLimit.String(), strconv.FormatBool(set.Enabled))
}

/* ── the step kinds ─────────────────────────────────────────────────────── */

// OnboardKinds are the step kinds of plan_onboard_team.
func OnboardKinds(deps OnboardDeps) []plans.Kind {
	return []plans.Kind{
		{Name: KindOnboardProject, State: deps.projectState, Run: deps.runProject},
		{Name: KindOnboardMembers, State: deps.membersState, Run: deps.runMembers, Project: onboardProjectOf},
		{Name: KindOnboardBudget, State: deps.budgetState, Run: deps.runBudget},
	}
}

func readOnboard(raw json.RawMessage) (onboardParams, error) {
	var params onboardParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return params, fmt.Errorf("the input of an onboarding step is not valid: %w", err)
	}
	return params, nil
}

func onboardProjectOf(raw json.RawMessage) objectids.ProjectID {
	params, err := readOnboard(raw)
	if err != nil {
		return objectids.ProjectID{}
	}
	return params.ProjectID
}

func (d OnboardDeps) projectState(ctx context.Context, raw json.RawMessage) (string, error) {
	params, err := readOnboard(raw)
	if err != nil {
		return "", err
	}
	if building(ctx) {
		return params.Base, nil
	}
	_, taken, err := d.Facts.ProjectByName(ctx, params.ProjectName)
	if err != nil {
		return "", err
	}
	return projectNameHash(params.ProjectName, !taken), nil
}

func (d OnboardDeps) membersState(ctx context.Context, raw json.RawMessage) (string, error) {
	params, err := readOnboard(raw)
	if err != nil {
		return "", err
	}
	if building(ctx) {
		return params.Base, nil
	}
	// The roles of the project, or the roles a new project is given, and for an
	// existing project who has joined.
	project := params.ProjectID
	roles, err := d.Facts.Roles(ctx, project)
	if err != nil {
		return "", err
	}
	var joined []string
	if !params.NewProject {
		if joined, err = d.Facts.Members(ctx, project, params.Emails); err != nil {
			return "", err
		}
	}
	return membersHash(roleState(roles, params.Role), joined), nil
}

func (d OnboardDeps) budgetState(_ context.Context, raw json.RawMessage) (string, error) {
	params, err := readOnboard(raw)
	if err != nil {
		return "", err
	}
	// The budget of a project that does not exist yet has nothing stored to
	// compare: the hash is what the plan was made for.
	return budgetHash(params.ProjectName, params.Body), nil
}

func (d OnboardDeps) runProject(ctx context.Context, facts steprunner.Facts, raw json.RawMessage) (plans.StepResult, error) {
	params, err := readOnboard(raw)
	if err != nil {
		return plans.StepResult{}, err
	}
	reply, err := callRoute(ctx, d.Routes, RouteCall{
		User: facts.User, Method: http.MethodPost, Route: createProjectRoute, Path: map[string]string{"mode": consolemode.URLModeAdministration},
		Body: jsonOf(map[string]string{"name": params.ProjectName}), Reason: facts.Reason, SignedInRecently: facts.SignedInRecently,
	})
	if err != nil {
		return plans.StepResult{}, err
	}
	created := createdID(reply)
	if _, err := objectids.ParseProjectID(created); err != nil {
		// The project exists but its id is not known: the steps after it cannot
		// be tied to it, so the plan stops here and says so.
		return plans.StepResult{}, faults.New(faults.AdminMcpPlanStepFailed, errors.New("the project route answered no id"))
	}
	return plans.StepResult{ID: createdProjectPrefix + created}, nil
}

// createdProjectPrefix marks the receipt id of the project step.
const createdProjectPrefix = "project:"

// projectOfStep is the project a member or budget step is for: the one that
// exists, or the one the plan created, by the id that the receipt of the project
// step holds. A project is never found again by its name.
func (d OnboardDeps) projectOfStep(ctx context.Context, params onboardParams) (objectids.ProjectID, error) {
	if !params.NewProject {
		return params.ProjectID, nil
	}
	receipt, ok := plans.EarlierResult(ctx, params.FromStep)
	if !ok || !strings.HasPrefix(receipt, createdProjectPrefix) {
		return objectids.ProjectID{}, gone()
	}
	id, err := objectids.ParseProjectID(strings.TrimPrefix(receipt, createdProjectPrefix))
	if err != nil {
		return objectids.ProjectID{}, gone()
	}
	return id, nil
}

func (d OnboardDeps) runMembers(ctx context.Context, facts steprunner.Facts, raw json.RawMessage) (plans.StepResult, error) {
	params, err := readOnboard(raw)
	if err != nil {
		return plans.StepResult{}, err
	}
	project, err := d.projectOfStep(ctx, params)
	if err != nil {
		return plans.StepResult{}, err
	}
	if _, err := callRoute(ctx, d.Routes, RouteCall{
		User: facts.User, Method: http.MethodPost, Route: projectMemberRoute, Path: map[string]string{"projectID": project.String()},
		Body: jsonOf(map[string]any{"emails": params.Emails, "roles": []string{params.Role}}), Reason: facts.Reason,
		SignedInRecently: facts.SignedInRecently,
	}); err != nil {
		return plans.StepResult{}, err
	}
	return plans.StepResult{ID: fmt.Sprintf("members:%s:%s", project, params.Role)}, nil
}

func (d OnboardDeps) runBudget(ctx context.Context, _ steprunner.Facts, raw json.RawMessage) (plans.StepResult, error) {
	params, err := readOnboard(raw)
	if err != nil {
		return plans.StepResult{}, err
	}
	project, err := d.projectOfStep(ctx, params)
	if err != nil {
		return plans.StepResult{}, err
	}
	write, err := budgets.ParseWrite(bytes.NewReader(params.Body))
	if err != nil {
		return plans.StepResult{}, err
	}
	// The project was made by the step before: it has no budget row to change.
	if err := d.Budgets.SaveProjectIf(ctx, project, write, func(budgets.Authored) bool { return true }); err != nil {
		return plans.StepResult{}, changedMeanwhile(err)
	}
	return plans.StepResult{ID: createdProjectPrefix + project.String()}, nil
}
