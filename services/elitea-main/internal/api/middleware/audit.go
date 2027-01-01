package middleware

// The audit-trail EMITTER for `centry.audit_events` (see internal/audit for the
// table, the reader contract and the vocabulary).
//
// ── DECISION 1: WHERE the emission happens ────────────────────────────────
//
// Middleware, with a per-request annotation escape hatch for domain meaning.
//
// The trade-off is real: middleware catches everything cheaply but records HTTP
// shape rather than what the request MEANT, while explicit call sites record
// meaning and are forgotten on every new route. What settles it here is what
// the READERS display.
//
// The Audit Trail page's own columns are timestamp, user, event type, action,
// METHOD, ROUTE, STATUS and DURATION. Its heatmap axes are time and duration
// band. Its "user" tab filters `event_type = api`, which in the legacy
// implementation was produced by exactly this level: a Flask middleware span,
// extracted by `_extract_api` in
// legacy/plugins/tracing/utils/audit_processor.py, whose `action` is the span
// name `"METHOD /route"`. So HTTP shape is not an approximation of what this UI
// wants — for `event_type = api` it IS what this UI wants, and a set of
// hand-placed domain calls would have to reconstruct method, route, status and
// duration at every site to fill the same columns.
//
// What middleware cannot know is the entity: which user was suspended, which
// secret was written. That is what `audit.Annotate` is for. A handler adds
// entity type/id/name (and may override the action or event type); a handler
// that does not degrades its row from "PUT …/user_suspend/{mode}/{userID} on
// user 42" to "PUT …/user_suspend/{mode}/{userID}". It never degrades to NO
// ROW, which is the failure mode this whole change exists to remove and the one
// a call-site-only design reintroduces on every route somebody forgets.
//
// ── DECISION 2: WHAT is audited ───────────────────────────────────────────
//
// THE RULE: a request is audited when it is directed at an ADMINISTRATIVE or
// SECURITY-RELEVANT surface (auditedSurfaces below) AND it either changes state
// (POST/PUT/PATCH/DELETE) or is REFUSED for lack of authority (401/403).
//
// Both halves are load-bearing. Auditing everything makes a table that grows
// without bound and a page nobody can read — the reference implementation
// skipped GETs by default for the same reason (`audit_all_methods = False`).
// Auditing only mutations would drop the security question an audit trail is
// most often opened to answer: who tried to reach something they could not.
//
// The surface list is a PATH PREFIX list, checked before routing, so a new
// route under an already-audited prefix (a new /api/v2/console/… endpoint) is
// audited the day it is added, without anyone remembering. That is the
// "forgotten on new routes" failure, closed by construction for the surfaces
// that matter.
//
// Deliberately NOT audited, and why:
//   - Content CRUD — agents, prompts, tools, icons, pins, likes, feedback,
//     notifications, context summaries. High volume, no security question, and
//     each one already has its own versioned record in its own table.
//   - /llm and the model call path. Legacy skipped it too (`/llm/` is in
//     `_DEFAULT_SKIP_PATHS`) because it is already recorded, per request, by
//     the gateway's own request log (shared migration 0099). A second ledger
//     here would double-count the analytics reads that join both.
//   - /api/v2/tracing/* — the telemetry INGEST. Auditing the audit intake is a
//     loop: each ingest call would write a row, and a busy tracer would fill
//     the trail with nothing but its own arrival.
//   - Health, metrics, static assets and the SPA shell: no principal, no state.
//   - GETs that succeed, everywhere. A read that was allowed is the highest
//     volume event on the platform and the lowest information one.
//
// ── DECISION 3: FAILURE POLICY ────────────────────────────────────────────
//
// Never fail the request; never vanish silently. `audit.Recorder.Record` cannot
// block and cannot return an error, so nothing here can change the outcome or
// the latency of the request it describes. Drops are counted and logged on a
// bounded cadence. The full argument, including the alternative that was
// rejected, is on `audit.PostgresRecorder`.
//
// ── DECISION 4: RETENTION ─────────────────────────────────────────────────
//
// This adds growth that this middleware does not bound, and it is bounded
// elsewhere — issue #619 built the sweeper this paragraph used to ask for.
// `services/elitea-scheduler/internal/auditretention` runs bounded, batched
// `DELETE FROM centry.audit_events WHERE timestamp < $cutoff` passes on a timer,
// with the window set by `AUDIT_RETENTION_DAYS` (365 days by default) and the
// sweep suppressed while the platform is in a maintenance window.
//
// Nothing on this path changed, and nothing on it should: the bound belongs to
// a daemon, not to a request. Two properties of the sweeper matter to a reader
// of this file. It only DELETES — the middleware remains the single writer of
// what an audit row means — and it deletes by `timestamp` alone, so no
// annotation, entity or status code here can put a row outside its reach.
//
// Sized against the policy above — administrative and security-relevant
// mutations plus refusals, not general traffic — the arrival rate is single
// digits per second at platform scale. If the sweep ever cannot keep up (it
// logs at WARN when a pass ends at its batch ceiling), the next step is monthly
// RANGE partitioning on `timestamp`, which is deliberately not done
// pre-emptively.
//
// ── PERFORMANCE ───────────────────────────────────────────────────────────
//
// A request outside auditedSurfaces pays one prefix scan over an 11-entry list
// and nothing else: no wrapper, no allocation, no context value. A request
// inside pays one ResponseWriter wrapper (the same `statusRecorder` the OTel
// middleware already installs), one context value, one 24-byte random read and
// one non-blocking channel send. There is no database work on the request path
// at all.

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consoleaddr"
)

// auditedSurfaces are the path prefixes an audit row is written for. Every
// entry is administrative or security-relevant per DECISION 2, and each names
// why it qualifies.
//
// Checked against `r.URL.Path`, which inside the /api/v2 group carries the full
// prefix. Ordered longest-lived first; the list is short enough that the scan
// is cheaper than a trie.
var auditedSurfaces = []string{
	// The whole admin panel: users, roles and permission grants, suspension,
	// invitations, maintenance windows, identity providers, SCIM bindings,
	// gateway providers/models/governance, budget alerts, plugin config.
	consoleaddr.APIPrefix + "/",
	// Personal access token lifecycle — credential issue and revoke.
	"/api/v2/auth/",
	// External identity provisioning: user and group lifecycle driven by an
	// outside IdP, which is precisely the change no human in the product makes.
	"/api/v2/scim/",
	// Secret write, overwrite, hide and delete.
	"/api/v2/secrets/",
	// Project configurations: this is where `ai_credentials` are written and
	// where stored credentials are exercised by the check_connection routes.
	"/api/v2/configurations/",
	// Project and group lifecycle, membership and quota.
	"/api/v2/projects/",
	// Per-project and per-user spend limits: a governance control.
	"/api/v2/elitea_core/project_budget/",
	"/api/v2/elitea_core/user_budget/",
	// Service descriptor registration — what the platform will call out to.
	"/api/v2/elitea_core/register_descriptor/",
	// The project admin's kill switch (ADR-0041 decision 1): suspend and
	// resume of an agent or the project. The admin routes are under /admin/.
	"/api/v2/elitea_core/execution_suspensions/",
	// Agent release rollback (ADR-0040 decision 2): it changes which
	// release of an agent runs. The reads under it are GETs.
	"/api/v2/elitea_core/application_releases/",
	// Agent lifecycle governance (ADR-0040 decisions 1, 3, 5 and 6): risk
	// tier and owner edits, change request approvals that publish, gate
	// overrides and attestations. The security audit outbox records the
	// same transitions with their reasons.
	"/api/v2/elitea_core/agent_registry/",
	"/api/v2/elitea_core/change_requests/",
	"/api/v2/elitea_core/agent_attestations/",
	// Release gate suites (ADR-0040 decision 4): marking a dataset as a
	// gate suite changes what a release must pass
	// (agent.gate_suite.updated). The reads under it are GETs.
	"/api/v2/elitea_core/release_gate_suites/",
	// The permission trimming report's one-click removals (ADR-0044
	// decision 5): each removes a tool, a toolkit, a credential use grant
	// or an egress allowlist entry. The report read is a GET.
	"/api/v2/elitea_core/permission_trimming/",
	// Project folders of the entity lists (ADR-0051 decision Q2, issue 1628):
	// any member with update rights can move another member's agent, so every
	// move, rename, reorder and delete is recorded, with the moved entity.
	"/api/v2/elitea_core/entity_folders/",
	// Skills pinned to a conversation (ADR-0050 amendment 1): a pin steers every
	// later turn of the conversation, so each pin and unpin is recorded, with
	// the skill's name.
	"/api/v2/elitea_core/conversation_skills/",
	"/api/v2/elitea_core/conversation_skill/",
	// A conversation's "Let the model use project skills" (ADR-0050
	// amendment 3, decision 8): it decides whether the model may bring
	// project skills into every later turn, so each change is recorded with
	// the new value.
	"/api/v2/elitea_core/conversation_skill_settings/",
	// What a person allowed in one chat for the tools of Auto-discovery
	// (ADR-0080): a delete makes the tools ask again.
	"/api/v2/elitea_core/conversation_discovery_clearance/",
	// A project's trust in the text of a skill from another project (ADR-0051
	// amendment 1, A1.6): granting or revoking changes how that text reaches the
	// model, so each change is recorded. The read is a GET.
	"/api/v2/elitea_core/skill_trust/",
	// A skill import (client contract 1.151): a replace overwrites the text
	// agents and chats read under the same skill id, so each import is
	// recorded, a replace with the skill and the version that holds its old
	// text. The name check before it (skill_name_check/) is a read and is not.
	"/api/v2/elitea_core/skill_import/",
	// Delegation grants (ADR-0044 amendment 1): a grant lets a callee use what
	// its caller does not hold, so each proposal, approval and revoke is
	// recorded, with the grant. The reads are GETs.
	"/api/v2/elitea_core/delegation_grants/",
	"/api/v2/elitea_core/delegation_grant/",
	// Marketplace moderation (ADR-0051, ADR-0059 R0.4b): featuring and
	// delisting a listing is a platform administrator's alone, decided in
	// the handler. The listing page under it is a GET; the search
	// (marketplace_listings/) and the publisher's version state
	// (marketplace_listing_version/) are other prefixes. Found by the audit
	// coverage test (ADR-0059 R1.7).
	"/api/v2/elitea_core/marketplace_listing/",
	// HTTP action rules: which origin, path, method and credential a pipeline
	// may call out to — an egress grant written by project admins.
	"/api/v2/httpactions/",
	// DB action rules: which SQL configuration, dialect, database, mode and
	// marker table a pipeline may query or mutate — written by project admins.
	"/api/v2/dbactions/",
}

// AuditedSurfaces returns a copy of the prefix list, so a router-level test can
// assert that every prefix still matches a route that is actually mounted.
//
// That assertion is not ceremony. A hardcoded path that quietly stops matching
// anything is a live defect class in this repo: check-playwright-image-tag went
// on passing after the workflow it read moved, because "nothing found" took the
// OK branch. A surface prefix that matches no route audits nothing and reports
// nothing, which reads exactly like a surface with no traffic.
func AuditedSurfaces() []string {
	surfaces := make([]string, len(auditedSurfaces))
	copy(surfaces, auditedSurfaces)
	return surfaces
}

// auditedSurface reports whether path names a surface DECISION 2 covers.
func auditedSurface(path string) bool {
	for _, prefix := range auditedSurfaces {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// mutatingMethod reports whether the method can change state. HEAD and OPTIONS
// join GET on the "not a change" side; anything unrecognised is treated as a
// change, because an unknown verb reaching a handler is itself worth a row.
func mutatingMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return false
	default:
		return true
	}
}

// auditWorthy applies DECISION 2's rule to one finished request.
func auditWorthy(method string, status int) bool {
	if mutatingMethod(method) {
		return true
	}
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}

// Audit records administrative and security-relevant requests to
// `centry.audit_events`.
//
// It must be mounted BELOW authentication, so the principal is on the context
// when the row is built. The cost of that ordering, stated rather than hidden:
// a 401 produced by the Auth middleware itself never reaches this middleware
// and is not recorded. That is the right side of the trade — an unauthenticated
// request has no user_id, no user_email and no project to file the row under,
// so the row it would produce is a bare route string, while the refusals worth
// keeping (a known principal denied a permission) are produced by the per-route
// RBAC middleware, which sits BELOW this one and is captured.
//
// A nil recorder returns next unchanged, so a composition without a database
// carries no overhead at all.
func Audit(recorder audit.Recorder) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if recorder == nil || isNilRecorder(recorder) {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !auditedSurface(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			// An in-process read of the administration MCP endpoint: its step
			// runner writes the one row of the call, from the slot it made.
			if _, inProcess := auth.InProcessPrincipal(r.Context()); inProcess {
				next.ServeHTTP(w, r)
				return
			}

			ctx, slot := audit.ContextWithAnnotationSlot(r.Context())
			request := r.WithContext(ctx)
			recording := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

			start := time.Now()
			// A handler that panics has still been reached, and a mutation
			// may have happened before the panic: the row is written (status
			// 500, or the status already written), then the panic goes on to the Recover middleware
			// above, which answers and logs it (ADR-0059 R1.7, #2511). The
			// deferred re-panic keeps the original frames on the stack the
			// recoverer prints.
			returned := false
			defer func() {
				if returned {
					return // the handler returned; a panic after it is not the handler's
				}
				recovered := recover()
				if recovered == nil {
					return // runtime.Goexit, not a panic: let it go on
				}
				// The status the client got when the handler had already
				// written one (a stream the client then dropped, which panics
				// with http.ErrAbortHandler); 500 when it had not, which is
				// what the recoverer answers.
				status := http.StatusInternalServerError
				if recording.wroteHeader {
					status = recording.status
				}
				if auditWorthy(r.Method, status) {
					recorder.Record(ctx, buildEvent(request, status, time.Since(start), slot))
				}
				panic(recovered)
			}()
			next.ServeHTTP(recording, request)
			returned = true
			elapsed := time.Since(start)

			if !auditWorthy(r.Method, recording.status) {
				return
			}
			recorder.Record(ctx, buildEvent(request, recording.status, elapsed, slot))
		})
	}
}

// isNilRecorder catches the typed-nil case — `var r *audit.PostgresRecorder;
// Audit(r)` — which is not `== nil` as an interface and would otherwise install
// a middleware that does work on every admin request and then discards it. The
// same shape took /healthz down with a nil-receiver panic once already.
func isNilRecorder(recorder audit.Recorder) bool {
	typed, ok := recorder.(*audit.PostgresRecorder)
	return ok && typed == nil
}

func buildEvent(r *http.Request, status int, elapsed time.Duration, slot *audit.AnnotationSlot) audit.Event {
	route := matchedRoutePattern(r)
	statusCode := int32(status)
	durationMS := float64(elapsed.Nanoseconds()) / 1e6

	event := audit.Event{
		// The COMPLETION instant, matching legacy, which built the timestamp
		// from the span's end time. UTC because the column is TIMESTAMPTZ and
		// the page converts to the viewer's zone itself.
		Timestamp:  time.Now().UTC(),
		EventType:  audit.EventTypeAPI,
		Action:     r.Method + " " + route,
		HTTPMethod: r.Method,
		HTTPRoute:  route,
		StatusCode: &statusCode,
		DurationMS: &durationMS,
		// Same rule as legacy `_extract_api`: an HTTP span is an error when the
		// status says the operation did not happen.
		IsError: status >= http.StatusBadRequest,
	}

	user, hasUser := auth.UserFromContext(r.Context())
	if hasUser {
		// A legacy-format token accepted under ELITEA_PAT_LEGACY_FORMAT=warn
		// (issue 2961): the row says so, for the sunset.
		if user.LegacyFormatWarned {
			event.CredentialFormat = audit.CredentialFormatLegacy
		}
		// OwningUserID, not User.ID: a token principal's ID is the token row,
		// and filing an audit event under a token id would make
		// project_user_activity count a credential as a person. The row
		// stores no email (ADR-0058 E11.1b, issue 2709): the readers resolve
		// the account's current email from the id. A token with no owning
		// user is named by its token id, never by an address.
		if id, resolved := user.OwningUserID(); resolved {
			event.UserGUID = &id
		} else if user.TokenID != "" {
			event.ActorLabel = "token:" + user.TokenID
		} else if user.AuthType != "" {
			// Any other principal without an owning user (a system or
			// internal caller): named by its kind, never by an address.
			event.ActorLabel = "principal:" + user.AuthType
		}
	}
	if projectID, ok := requestProjectID(r); ok {
		event.ProjectID = &projectID
	}
	applyTraceIdentity(r, &event)

	if annotation, present := slot.Read(); present {
		ApplyAnnotation(&event, annotation, status, hasUser)
	}
	ApplyRoleUse(r.Context(), slot, user, hasUser, &event)
	return event
}

// ApplyAnnotation writes what a handler annotated onto the audit row of its
// request. The audit middleware calls it for a REST request, and the
// administration step runner (internal/agenticadmin/steprunner) for a tool
// step, so a step's row is built from its slot exactly as the route's is.
// status is the HTTP status of the answer; hasUser says whether the request
// carried a user principal.
func ApplyAnnotation(event *audit.Event, annotation audit.Annotation, status int, hasUser bool) {
	if annotation.EventType != "" {
		event.EventType = annotation.EventType
	}
	if annotation.Action != "" {
		event.Action = annotation.Action
	}
	event.EntityType = annotation.EntityType
	event.EntityID = annotation.EntityID
	event.EntityGUID = annotation.EntityGUID
	event.EntityName = annotation.EntityName
	if annotation.ProjectID != nil {
		event.ProjectID = annotation.ProjectID
	}
	// A non-user actor (a SCIM client) fills actor_label only when no
	// user principal named the row. A user id is never replaced by a
	// label.
	if annotation.Actor != "" && event.UserGUID == nil && event.ActorLabel == "" {
		event.ActorLabel = annotation.Actor
		if !hasUser {
			event.CredentialKind = annotation.ActorCredentialKind
		}
	}
	// Only a write that happened: a refused or failed request changed
	// nothing in the project, so it is no central override.
	event.CentralOverride = annotation.CentralOverride && status < http.StatusBadRequest
	event.ReasonCode = annotation.ReasonCode
	event.Reason = annotation.Reason
	event.ReasonMissing = annotation.ReasonMissing
	// An action the action table flags, done under an elevation
	// (ADR-0059 R2.8a): kept on every status, since a flagged attempt
	// that failed is still the review's.
	event.ElevationFlagged = annotation.ElevationFlagged
}

// ApplyRoleUse fills the role-use fields of an ADMINISTRATION-MODE row
// (ADR-0059 decision 8, story R1.4a): a request during which the permission
// resolver answered the administration mode for the caller, at a route gate
// or in a handler. The resolver recorded the caller's standing roles on the
// slot, from the query it already ran, so this adds no query. A request that
// never resolved the administration mode keeps NULL in every field.
func ApplyRoleUse(ctx context.Context, slot *audit.AnnotationSlot, user auth.User, hasUser bool, event *audit.Event) {
	administration, resolved := slot.Administration()
	if !resolved {
		return
	}
	event.ActingRoles = administration.ActingRoles
	if hasUser {
		event.CredentialKind = CredentialKindColumn(user.CredentialKind)
	}
	event.ElevationID = slot.ElevationID()
	if event.ElevationID == "" {
		event.ElevationID = audit.ElevationIDFromContext(ctx)
	}
}

// CredentialKindColumn maps the credential kind of a principal to its
// credential_kind value. The zero kind, and any kind not in the credentials
// table of ADR-0059 decision 7, answers "" (NULL): never a guess. `scim` is
// not a principal kind; the SCIM routes annotate it (ActorCredentialKind).
func CredentialKindColumn(kind auth.CredentialKind) string {
	switch kind {
	case auth.CredentialKindSession:
		return audit.CredentialKindSession
	case auth.CredentialKindForm:
		return audit.CredentialKindForm
	case auth.CredentialKindSealed:
		return audit.CredentialKindSealed
	case auth.CredentialKindToken:
		return audit.CredentialKindToken
	case auth.CredentialKindNative:
		return audit.CredentialKindNative
	case auth.CredentialKindRun:
		return audit.CredentialKindRun
	case auth.CredentialKindMCP:
		return audit.CredentialKindMCP
	case auth.CredentialKindSystem:
		return audit.CredentialKindSystem
	}
	return ""
}

// requestProjectID resolves the project the request acted on, in the order the
// rest of this package resolves it: the `{projectID}` URL parameter that 251 of
// this service's routes carry, then the `project_id` query parameter, then the
// project the edge resolved for the caller.
//
// A project that cannot be resolved is left NULL rather than defaulted. Filing
// an event under project 1 because nothing else was available is how the
// /social/author defect (#161) put every author in the same project.
func requestProjectID(r *http.Request) (objectids.ProjectID, bool) {
	if raw := chi.URLParam(r, "projectID"); raw != "" {
		if id, ok := objectids.Param[objectids.ProjectID](raw); ok {
			return id, true
		}
	}
	if raw := r.URL.Query().Get("project_id"); raw != "" {
		if id, ok := objectids.Param[objectids.ProjectID](raw); ok {
			return id, true
		}
	}
	if project, ok := ProjectFromContext(r.Context()); ok && project.ProjectID.Valid() {
		return project.ProjectID, true
	}
	return objectids.ProjectID{}, false
}

// applyTraceIdentity fills trace_id / span_id from the request's context:
// the OTel span OtelMiddleware opened when a tracer provider is installed,
// else made-up ids. audit.TraceIdentity is the one implementation (ADR-0058
// E10.1); the recorder uses it for every other writer.
func applyTraceIdentity(r *http.Request, event *audit.Event) {
	event.TraceID, event.SpanID = audit.TraceIdentity(r.Context())
}
