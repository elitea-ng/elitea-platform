package mcp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// InternalOBOTokenPrefix identifies signed internal OBO run tokens issued for
	// worker/orchestrator-initiated internal MCP and gRPC builder calls.
	InternalOBOTokenPrefix = "eio1."

	// MaxInternalOBOTokenBytes bounds serialized token size before base64/JSON work.
	MaxInternalOBOTokenBytes = 4096

	// MaxInternalOBOTargetProjects caps cross-project fan-out scope per token.
	MaxInternalOBOTargetProjects = 16

	// MaxInternalOBOVerdictTTL bounds cached live context/epoch verdict reuse (#7214).
	MaxInternalOBOVerdictTTL = 5 * time.Second

	// DefaultInternalOBOVerdictTTL is the default cached live verdict duration (<= 5s).
	DefaultInternalOBOVerdictTTL = 2 * time.Second

	// MaxInternalOBOLifetime is the signed token ceiling even if lease lingers.
	MaxInternalOBOLifetime = 24 * time.Hour

	// ErrCodeCredentialsViaForm signals hard refusal of credential material smuggling
	// or secret value write/read operations (#7228).
	ErrCodeCredentialsViaForm = "CREDENTIALS_VIA_FORM"

	// InternalOBOGRPCMetadataHeader carries an eio1. OBO token in gRPC metadata
	// alongside mTLS grpcauth on InternalToolService.
	InternalOBOGRPCMetadataHeader = "x-elitea-internal-obo"

	internalOBOKeyLabel  = "elitea/internal-obo-token/v1"
	internalOBOTokenVer  = 1
	internalOBOMinKeyLen = 32
	oboLiveCacheMax      = 4096
)

// OBOOperationClass represents the coarse capability classes for internal OBO tokens.
const (
	OBOOpRead        = "read"
	OBOOpBuild       = "build"
	OBOOpCredentials = "credentials"
	OBOOpRun         = "run"
)

var allowedOBOOperations = map[string]struct{}{
	OBOOpRead:        {},
	OBOOpBuild:       {},
	OBOOpCredentials: {},
	OBOOpRun:         {},
}

type oboClaimsContextKey struct{}

// ContextWithInternalOBOClaims binds verified OBO claims to ctx.
func ContextWithInternalOBOClaims(ctx context.Context, claims InternalOBOClaims) context.Context {
	return context.WithValue(ctx, oboClaimsContextKey{}, claims)
}

// InternalOBOClaimsFromContext extracts verified OBO claims if the request
// authenticated via an eio1. internal OBO token.
func InternalOBOClaimsFromContext(ctx context.Context) (InternalOBOClaims, bool) {
	if ctx == nil {
		return InternalOBOClaims{}, false
	}
	claims, ok := ctx.Value(oboClaimsContextKey{}).(InternalOBOClaims)
	return claims, ok
}

// InternalOBOClaims are the cryptographically bound and verified claims inside an eio1. token.
type InternalOBOClaims struct {
	Version           int                   `json:"v"`
	Ctx               string                `json:"ctx"`
	ActorUserID       objectids.UserID      `json:"uid"`
	ProjectID         objectids.ProjectID   `json:"prj"`
	TargetProjects    []objectids.ProjectID `json:"tgt,omitempty"`
	AllowedOperations []string              `json:"ops"`
	Epoch             int64                 `json:"ep"`
	IssuedAt          int64                 `json:"iat"`
	ExpiresAt         int64                 `json:"exp"`
}

// AllowsProject returns true if targetProjectID equals ProjectID or is explicitly
// listed in TargetProjects (bounded to MaxInternalOBOTargetProjects).
func (c InternalOBOClaims) AllowsProject(targetProjectID objectids.ProjectID) bool {
	if !targetProjectID.Valid() {
		return false
	}
	if c.ProjectID == targetProjectID {
		return true
	}
	return slices.Contains(c.TargetProjects, targetProjectID)
}

// AllowsOperation checks whether op (read|build|credentials|run) is granted by claims.
func (c InternalOBOClaims) AllowsOperation(op string) bool {
	return slices.Contains(c.AllowedOperations, op)
}

func (c InternalOBOClaims) validShape() bool {
	if c.Version != internalOBOTokenVer {
		return false
	}
	if c.Ctx == "" || len(c.Ctx) > 256 {
		return false
	}
	if !c.ActorUserID.Valid() || !c.ProjectID.Valid() || c.Epoch < 0 {
		return false
	}
	if len(c.TargetProjects) > MaxInternalOBOTargetProjects {
		return false
	}
	seenTargets := make(map[objectids.ProjectID]struct{}, len(c.TargetProjects))
	for _, p := range c.TargetProjects {
		if !p.Valid() || p == c.ProjectID {
			return false
		}
		if _, duplicate := seenTargets[p]; duplicate {
			return false
		}
		seenTargets[p] = struct{}{}
	}
	if len(c.AllowedOperations) == 0 || len(c.AllowedOperations) > len(allowedOBOOperations) {
		return false
	}
	for _, op := range c.AllowedOperations {
		if _, ok := allowedOBOOperations[op]; !ok {
			return false
		}
	}
	return c.IssuedAt > 0 && c.ExpiresAt > c.IssuedAt
}

// HasInternalOBOTokenPrefix reports whether token carries the eio1. internal OBO prefix.
func HasInternalOBOTokenPrefix(token string) bool {
	return strings.HasPrefix(token, InternalOBOTokenPrefix)
}

// InternalOBOMintRequest holds the parameters to mint a signed eio1. token.
type InternalOBOMintRequest struct {
	Ctx               string
	ActorUserID       objectids.UserID
	ProjectID         objectids.ProjectID
	TargetProjects    []objectids.ProjectID
	AllowedOperations []string
	Epoch             int64
	ExecutionLeaseExp time.Time
}

// InternalOBOSigner mints and verifies eio1. internal OBO run tokens with a
// domain-separated HMAC-SHA256 signing key.
type InternalOBOSigner struct {
	key []byte
	now func() time.Time
}

// NewInternalOBOSigner constructs a signer from key (>= 32 bytes), deriving a
// domain-separated signing key so the raw secret is never shared across token kinds.
func NewInternalOBOSigner(rawKey []byte) (*InternalOBOSigner, error) {
	if len(rawKey) < internalOBOMinKeyLen {
		return nil, fmt.Errorf("internal_obo: signing key must be at least %d bytes", internalOBOMinKeyLen)
	}
	mac := hmac.New(sha256.New, rawKey)
	mac.Write([]byte(internalOBOKeyLabel))
	derived := mac.Sum(nil)
	return &InternalOBOSigner{key: derived, now: time.Now}, nil
}

// DeriveInternalOBOKey derives a 32-byte OBO signing key from rootSecret using a
// dedicated domain separation label.
func DeriveInternalOBOKey(rootSecret []byte) ([]byte, error) {
	if len(rootSecret) < internalOBOMinKeyLen {
		return nil, fmt.Errorf("internal_obo: root secret must be at least %d bytes", internalOBOMinKeyLen)
	}
	mac := hmac.New(sha256.New, rootSecret)
	mac.Write([]byte(internalOBOKeyLabel + "/root"))
	return mac.Sum(nil), nil
}

// Mint issues a signed eio1. token bound to context, actor, project(s), allowed
// operations, epoch, and capped at execution lease expiry.
func (s *InternalOBOSigner) Mint(req InternalOBOMintRequest) (string, error) {
	if s == nil {
		return "", errors.New("internal_obo: signer unavailable")
	}
	now := s.now().UTC()
	if req.ExecutionLeaseExp.IsZero() || !req.ExecutionLeaseExp.After(now) {
		return "", errors.New("internal_obo: execution lease expiry must be in the future")
	}
	maxExp := now.Add(MaxInternalOBOLifetime)
	exp := req.ExecutionLeaseExp.UTC()
	if exp.After(maxExp) {
		exp = maxExp
	}

	targets := normalizeOBOTargetProjects(req.TargetProjects, req.ProjectID)
	if len(targets) > MaxInternalOBOTargetProjects {
		return "", fmt.Errorf("internal_obo: target_projects exceeds %d", MaxInternalOBOTargetProjects)
	}
	ops := normalizeOBOOperations(req.AllowedOperations)
	if len(ops) == 0 {
		return "", errors.New("internal_obo: at least one allowed operation is required")
	}

	claims := InternalOBOClaims{
		Version:           internalOBOTokenVer,
		Ctx:               strings.TrimSpace(req.Ctx),
		ActorUserID:       req.ActorUserID,
		ProjectID:         req.ProjectID,
		TargetProjects:    targets,
		AllowedOperations: ops,
		Epoch:             req.Epoch,
		IssuedAt:          now.Unix(),
		ExpiresAt:         exp.Unix(),
	}
	if !claims.validShape() {
		return "", errors.New("internal_obo: invalid token claims")
	}
	rawJSON, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	body := InternalOBOTokenPrefix + base64.RawURLEncoding.EncodeToString(rawJSON)
	sig := base64.RawURLEncoding.EncodeToString(s.computeMAC(body))
	token := body + "." + sig
	if len(token) > MaxInternalOBOTokenBytes {
		return "", errors.New("internal_obo: minted token exceeds byte limit")
	}
	return token, nil
}

// MintForClaim satisfies storage.InternalOBOIssuer so GetEliteaClientToken can
// mint claim-bound eio1. internal OBO tokens for worker turns.
// Every token operation still intersects with live actor RBAC, endpoint
// operation rules (endpointOperations), and Material:true secret-value blocks.
func (s *InternalOBOSigner) MintForClaim(_ context.Context, actorUserID objectids.UserID, projectID objectids.ProjectID, executionID string, generation uint64, leaseExp time.Time) (string, error) {
	return s.Mint(InternalOBOMintRequest{
		Ctx:               executionID,
		ActorUserID:       actorUserID,
		ProjectID:         projectID,
		AllowedOperations: []string{OBOOpRead, OBOOpBuild, OBOOpCredentials, OBOOpRun},
		Epoch:             int64(generation),
		ExecutionLeaseExp: leaseExp,
	})
}

// Verify checks format, size bound, signature, shape, and time window of an eio1. token.
// Errors never include the token material.
func (s *InternalOBOSigner) Verify(token string) (InternalOBOClaims, error) {
	if s == nil {
		return InternalOBOClaims{}, oboRejected("signer unavailable")
	}
	if len(token) == 0 || len(token) > MaxInternalOBOTokenBytes || !HasInternalOBOTokenPrefix(token) {
		return InternalOBOClaims{}, oboRejected("malformed")
	}
	dotIdx := strings.LastIndexByte(token, '.')
	if dotIdx <= len(InternalOBOTokenPrefix) || dotIdx >= len(token)-1 {
		return InternalOBOClaims{}, oboRejected("malformed")
	}
	body := token[:dotIdx]
	sigEncoded := token[dotIdx+1:]
	sigBytes, err := base64.RawURLEncoding.DecodeString(sigEncoded)
	if err != nil {
		return InternalOBOClaims{}, oboRejected("malformed")
	}
	expectedMAC := s.computeMAC(body)
	if subtle.ConstantTimeCompare(sigBytes, expectedMAC) != 1 {
		return InternalOBOClaims{}, oboRejected("signature")
	}
	payloadEncoded := body[len(InternalOBOTokenPrefix):]
	payloadBytes, err := base64.RawURLEncoding.DecodeString(payloadEncoded)
	if err != nil {
		return InternalOBOClaims{}, oboRejected("malformed")
	}
	var claims InternalOBOClaims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return InternalOBOClaims{}, oboRejected("malformed")
	}
	if !claims.validShape() {
		return InternalOBOClaims{}, oboRejected("malformed")
	}
	now := s.now().Unix()
	if claims.ExpiresAt <= now || claims.IssuedAt > now+60 || claims.ExpiresAt-claims.IssuedAt > int64(MaxInternalOBOLifetime/time.Second) {
		return InternalOBOClaims{}, oboRejected("expired")
	}
	return claims, nil
}

func (s *InternalOBOSigner) computeMAC(body string) []byte {
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(body))
	return mac.Sum(nil)
}

func oboRejected(reason string) error {
	return fmt.Errorf("%w: internal obo token %s", auth.ErrCredentialRejected, reason)
}

func normalizeOBOTargetProjects(raw []objectids.ProjectID, primary objectids.ProjectID) []objectids.ProjectID {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[objectids.ProjectID]struct{}, len(raw))
	out := make([]objectids.ProjectID, 0, len(raw))
	for _, p := range raw {
		if !p.Valid() || p == primary {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	slices.SortFunc(out, objectids.Compare[objectids.ProjectID])
	return out
}

func normalizeOBOOperations(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, op := range raw {
		if _, allowed := allowedOBOOperations[op]; !allowed {
			continue
		}
		if _, ok := seen[op]; ok {
			continue
		}
		seen[op] = struct{}{}
		out = append(out, op)
	}
	sort.Strings(out)
	return out
}

// ContextLivenessVerdict represents the authoritative server-side liveness &
// epoch state of an execution context.
type ContextLivenessVerdict struct {
	Alive          bool
	Epoch          int64
	LeaseExpiresAt time.Time
}

// ContextChecker verifies live execution context & epoch state against durable storage.
type ContextChecker interface {
	CheckContext(ctx context.Context, claims InternalOBOClaims) (ContextLivenessVerdict, error)
}

// CachedContextChecker caches positive alive verdicts for at most MaxInternalOBOVerdictTTL (<= 5s).
// Revoked, expired, epoch-mismatched, or errored verdicts are never cached.
type CachedContextChecker struct {
	next       ContextChecker
	verdictTTL time.Duration
	now        func() time.Time

	mu      sync.Mutex
	entries map[string]cachedVerdict
}

type cachedVerdict struct {
	verdict ContextLivenessVerdict
	until   time.Time
}

// NewCachedContextChecker wraps next with a bounded VERDICT_TTL_S <= 5s cache.
func NewCachedContextChecker(next ContextChecker, verdictTTL time.Duration) *CachedContextChecker {
	if verdictTTL <= 0 {
		verdictTTL = DefaultInternalOBOVerdictTTL
	}
	if verdictTTL > MaxInternalOBOVerdictTTL {
		verdictTTL = MaxInternalOBOVerdictTTL
	}
	return &CachedContextChecker{
		next:       next,
		verdictTTL: verdictTTL,
		now:        time.Now,
		entries:    make(map[string]cachedVerdict),
	}
}

func oboCacheKey(claims InternalOBOClaims) string {
	return claims.Ctx + "\x00" +
		claims.ActorUserID.String() + "\x00" +
		claims.ProjectID.String() + "\x00" +
		strconv.FormatInt(claims.Epoch, 10)
}

// CheckContext enforces live context & epoch liveness with VERDICT_TTL_S <= 5s.
func (c *CachedContextChecker) CheckContext(ctx context.Context, claims InternalOBOClaims) (ContextLivenessVerdict, error) {
	if c == nil || c.next == nil {
		return ContextLivenessVerdict{}, errors.New("internal_obo: context checker unavailable")
	}
	key := oboCacheKey(claims)
	now := c.now()
	c.mu.Lock()
	cached, ok := c.entries[key]
	c.mu.Unlock()
	if ok && now.Before(cached.until) {
		if !cached.verdict.LeaseExpiresAt.IsZero() && !cached.verdict.LeaseExpiresAt.After(now) {
			c.evict(key)
		} else if cached.verdict.Alive && cached.verdict.Epoch == claims.Epoch {
			return cached.verdict, nil
		}
	}

	verdict, err := c.next.CheckContext(ctx, claims)
	if err != nil || !verdict.Alive || verdict.Epoch != claims.Epoch || (!verdict.LeaseExpiresAt.IsZero() && !verdict.LeaseExpiresAt.After(now)) {
		c.evict(key)
		return verdict, err
	}

	until := now.Add(c.verdictTTL)
	if !verdict.LeaseExpiresAt.IsZero() && verdict.LeaseExpiresAt.Before(until) {
		until = verdict.LeaseExpiresAt
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= oboLiveCacheMax {
		for k, entry := range c.entries {
			if !now.Before(entry.until) {
				delete(c.entries, k)
			}
		}
	}
	if len(c.entries) < oboLiveCacheMax && until.After(now) {
		c.entries[key] = cachedVerdict{verdict: verdict, until: until}
	}
	return verdict, nil
}

func (c *CachedContextChecker) evict(key string) {
	c.mu.Lock()
	delete(c.entries, key)
	c.mu.Unlock()
}

// PostgresContextChecker validates execution context & epoch liveness against
// elitea_runtime.execution_claims joined with execution_jobs.
type PostgresContextChecker struct {
	pool *pgxpool.Pool
}

// NewPostgresContextChecker creates a DB-backed context & epoch liveness reader.
func NewPostgresContextChecker(pool *pgxpool.Pool) (*PostgresContextChecker, error) {
	if pool == nil {
		return nil, errors.New("internal_obo: postgres pool is required")
	}
	return &PostgresContextChecker{pool: pool}, nil
}

// CheckContext verifies that claims.Ctx corresponds to an active, unreleased execution
// claim owned by claims.ActorUserID in claims.ProjectID whose generation matches claims.Epoch.
func (p *PostgresContextChecker) CheckContext(ctx context.Context, claims InternalOBOClaims) (ContextLivenessVerdict, error) {
	if p == nil || p.pool == nil {
		return ContextLivenessVerdict{}, errors.New("internal_obo: postgres pool unavailable")
	}
	var epoch int64
	var leaseExp time.Time
	err := p.pool.QueryRow(ctx, `
SELECT j.generation, c.lease_expires_at
FROM elitea_runtime.execution_claims AS c
JOIN elitea_runtime.execution_jobs AS j
  ON j.execution_id = c.execution_id AND j.generation = c.generation
WHERE c.execution_id = $1
  AND j.resource_project_id = $2
  AND j.actor_id = $3
  AND c.released_at IS NULL
  AND c.lease_expires_at > clock_timestamp()
ORDER BY j.generation DESC
LIMIT 1`,
		claims.Ctx, claims.ProjectID, claims.ActorUserID.String(),
	).Scan(&epoch, &leaseExp)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ContextLivenessVerdict{Alive: false, Epoch: -1}, nil
		}
		return ContextLivenessVerdict{}, err
	}
	return ContextLivenessVerdict{
		Alive:          true,
		Epoch:          epoch,
		LeaseExpiresAt: leaseExp,
	}, nil
}

// InternalOBOVerifier validates cryptographic signature, live context & epoch,
// project scope, and strict ENDPOINT_OPERATIONS policy for eio1. tokens.
type InternalOBOVerifier struct {
	signer  *InternalOBOSigner
	checker ContextChecker
	now     func() time.Time
}

// NewInternalOBOVerifier builds an InternalOBOVerifier with fail-closed defaults.
func NewInternalOBOVerifier(signer *InternalOBOSigner, checker ContextChecker) (*InternalOBOVerifier, error) {
	if signer == nil || checker == nil {
		return nil, errors.New("internal_obo: signer and checker are required")
	}
	return &InternalOBOVerifier{
		signer:  signer,
		checker: checker,
		now:     time.Now,
	}, nil
}

// VerifyClaims verifies signature, project membership (including TargetProjects <= 16),
// live context & epoch, and returns the bound InternalOBOClaims.
func (v *InternalOBOVerifier) VerifyClaims(ctx context.Context, token string, targetProjectID objectids.ProjectID) (InternalOBOClaims, error) {
	if v == nil || v.signer == nil || v.checker == nil {
		return InternalOBOClaims{}, oboRejected("verifier unavailable")
	}
	claims, err := v.signer.Verify(token)
	if err != nil {
		return InternalOBOClaims{}, err
	}
	if !claims.AllowsProject(targetProjectID) {
		return InternalOBOClaims{}, oboRejected("project scope")
	}
	verdict, err := v.checker.CheckContext(ctx, claims)
	if err != nil {
		return InternalOBOClaims{}, fmt.Errorf("%w: internal obo liveness: %w",
			auth.ErrCredentialValidationUnavailable, err)
	}
	now := v.now()
	if !verdict.Alive || verdict.Epoch != claims.Epoch {
		return InternalOBOClaims{}, oboRejected("revoked")
	}
	if !verdict.LeaseExpiresAt.IsZero() && !verdict.LeaseExpiresAt.After(now) {
		return InternalOBOClaims{}, oboRejected("lease expired")
	}
	return claims, nil
}

// ValidateOBO satisfies apimw.InternalOBOValidator so HTTP /app/{projectID}/mcp/*
// middleware validates eio1. tokens cleanly without importing v2/mcp from middleware.
func (v *InternalOBOVerifier) ValidateOBO(ctx context.Context, token string, targetProjectID objectids.ProjectID) (auth.User, context.Context, error) {
	claims, err := v.VerifyClaims(ctx, token, targetProjectID)
	if err != nil {
		return auth.User{}, ctx, err
	}
	userID := claims.ActorUserID.String()
	user := auth.User{
		ID:             userID,
		UserID:         userID,
		AuthType:       "internal_obo",
		CredentialKind: auth.CredentialKindRun,
	}
	return user, ContextWithInternalOBOClaims(ctx, claims), nil
}

// EndpointOperationPolicy classifies an internal MCP tool or endpoint in ENDPOINT_OPERATIONS.
type EndpointOperationPolicy struct {
	Class    string
	Material bool
}

// InternalOBORefusal represents a typed OBO policy refusal (e.g., CREDENTIALS_VIA_FORM).
type InternalOBORefusal struct {
	Status  int
	Code    string
	Message string
}

func (r *InternalOBORefusal) Error() string {
	return fmt.Sprintf("%s: %s", r.Code, r.Message)
}

// endpointOperations is the closed ENDPOINT_OPERATIONS allowlist mapping every
// internal MCP tool name to its required OBO operation class or hard material refusal.
var endpointOperations = map[string]EndpointOperationPolicy{
	// Unified elitea_core/builder tools (#7383)
	"builder_find":    {Class: OBOOpRead},
	"builder_read":    {Class: OBOOpRead},
	"builder_ref":     {Class: OBOOpRead},
	"builder_propose": {Class: OBOOpBuild},
	"builder_apply":   {Class: OBOOpBuild},

	// Multi-step pipeline authoring & on-demand docs (RFC §4 / PR 3-D)
	"get_pipeline_docs":      {Class: OBOOpRead},
	"validate_pipeline_yaml": {Class: OBOOpRead},
	"draft_pipeline_init":    {Class: OBOOpBuild},
	"add_or_update_nodes":    {Class: OBOOpBuild},
	"connect_edges":          {Class: OBOOpBuild},
	"save_pipeline":          {Class: OBOOpBuild},
	"run_pipeline":           {Class: OBOOpRun},

	// Internal discovery
	"get_prompt_lib_tags":           {Class: OBOOpRead},
	"get_prompt_lib_search_options": {Class: OBOOpRead},

	// Internal chat
	"get_elitea_core_conversations":     {Class: OBOOpRead},
	"get_elitea_core_conversation":      {Class: OBOOpRead},
	"get_elitea_core_participant":       {Class: OBOOpRead},
	"get_elitea_core_folder":            {Class: OBOOpRead},
	"get_chat_trace_steps":              {Class: OBOOpRead},
	"post_elitea_core_conversations":    {Class: OBOOpBuild},
	"put_elitea_core_conversation":      {Class: OBOOpBuild},
	"delete_elitea_core_participant":    {Class: OBOOpBuild},
	"post_elitea_core_participants":     {Class: OBOOpBuild},
	"patch_elitea_core_entity_settings": {Class: OBOOpBuild},
	"post_elitea_core_folder":           {Class: OBOOpBuild},
	"put_elitea_core_folder":            {Class: OBOOpBuild},
	"post_elitea_core_messages":         {Class: OBOOpRun},

	// Internal applications / pipelines
	"get_elitea_core_applications":               {Class: OBOOpRead},
	"get_elitea_core_application":                {Class: OBOOpRead},
	"get_elitea_core_version":                    {Class: OBOOpRead},
	"get_elitea_core_builder_reference":          {Class: OBOOpRead},
	"post_elitea_core_validate_pipeline":         {Class: OBOOpRead},
	"post_elitea_core_applications":              {Class: OBOOpBuild},
	"post_elitea_core_versions":                  {Class: OBOOpBuild},
	"put_elitea_core_version":                    {Class: OBOOpBuild},
	"post_elitea_core_version_instruction_patch": {Class: OBOOpBuild},
	"patch_elitea_core_application_relation":     {Class: OBOOpBuild},

	// Internal skills (delete_elitea_core_skill_file is intentionally omitted:
	// automated/OBO run tokens must propose deletions via builder_propose so
	// destructive user confirmation applies).
	"get_elitea_core_skills":             {Class: OBOOpRead},
	"get_elitea_core_skill":              {Class: OBOOpRead},
	"get_elitea_core_application_skills": {Class: OBOOpRead},
	"get_elitea_core_skill_files":        {Class: OBOOpRead},
	"get_elitea_core_skill_file":         {Class: OBOOpRead},
	"post_elitea_core_skills":            {Class: OBOOpBuild},
	"put_elitea_core_skill":              {Class: OBOOpBuild},
	"patch_elitea_core_skill":            {Class: OBOOpBuild},
	"put_elitea_core_skill_file":         {Class: OBOOpBuild},
	"patch_elitea_core_skill_file":       {Class: OBOOpBuild},

	// Internal project context & drafts
	"get_prompt_lib_project-context":                 {Class: OBOOpRead},
	"put_prompt_lib_project-context":                 {Class: OBOOpBuild},
	"delete_prompt_lib_project-context":              {Class: OBOOpBuild},
	"post_prompt_lib_generate_skill_draft":           {Class: OBOOpBuild},
	"post_prompt_lib_generate_project_context_draft": {Class: OBOOpBuild},

	// Internal toolkits & configurations
	"get_elitea_core_toolkit_available_tools": {Class: OBOOpRead},
	"get_elitea_core_toolkits":                {Class: OBOOpRead},
	"get_elitea_core_tools":                   {Class: OBOOpRead},
	"post_elitea_core_tools":                  {Class: OBOOpBuild},
	"put_elitea_core_tool":                    {Class: OBOOpBuild},
	"patch_elitea_core_tool":                  {Class: OBOOpBuild},
	"get_configurations_available":            {Class: OBOOpRead},
	"get_configurations_configurations":       {Class: OBOOpRead},
	"get_configurations_configuration":        {Class: OBOOpRead},
	"get_configurations_types":                {Class: OBOOpRead},
	"get_configurations_models":               {Class: OBOOpRead},
	"post_configurations_models":              {Class: OBOOpBuild},
	"post_configurations_configurations":      {Class: OBOOpBuild},
	"put_configurations_configuration":        {Class: OBOOpBuild},

	// Notifications
	"get_notifications_notifications": {Class: OBOOpRead},
	"get_notifications_notification":  {Class: OBOOpRead},
	"put_notifications_notification":  {Class: OBOOpBuild},

	// Secrets: listing metadata allowed under credentials/read (#7228). Create and
	// replace carry no material since #3798: they return the Secrets settings
	// link and refuse a `value` argument themselves, so a run token gets the
	// link to relay. Any other secrets mutator stays HARD-BLOCKED (fallback below).
	"get_secrets_secrets":  {Class: OBOOpCredentials},
	"post_secrets_secrets": {Class: OBOOpCredentials},
	"put_secrets_secret":   {Class: OBOOpCredentials},
}

// ClassifyMCPTool returns the ENDPOINT_OPERATIONS policy for an MCP tool.
// Unknown tools fail closed with empty Class.
func ClassifyMCPTool(category string, target Tool) EndpointOperationPolicy {
	if target.runnableAgent() || target.runnableToolkitTool() {
		return EndpointOperationPolicy{Class: OBOOpRun}
	}
	if policy, ok := endpointOperations[target.Name]; ok {
		return policy
	}
	// Fallback strictly within reviewed secrets category so new secret mutators also fail closed as material.
	if (category == internalSecretsCategory || target.internalSecretOperation != "") && target.internalSecretOperation != internalListSecrets {
		return EndpointOperationPolicy{Class: OBOOpCredentials, Material: true}
	}
	return EndpointOperationPolicy{}
}

// ValidateGRPC verifies an eio1. internal OBO token arriving over mTLS InternalToolService
// metadata against targetProjectID and the required coarse operation class (if non-empty).
func (v *InternalOBOVerifier) ValidateGRPC(ctx context.Context, token string, targetProjectID objectids.ProjectID, requiredOp string) (InternalOBOClaims, error) {
	claims, err := v.VerifyClaims(ctx, token, targetProjectID)
	if err != nil {
		return InternalOBOClaims{}, err
	}
	if requiredOp != "" && !claims.AllowsOperation(requiredOp) {
		return InternalOBOClaims{}, oboRejected("operation scope")
	}
	return claims, nil
}

// ValidateOBOGRPC satisfies internaltoolgrpc.OBOValidator without creating an
// import dependency between internaltoolgrpc and v2/mcp.
func (v *InternalOBOVerifier) ValidateOBOGRPC(ctx context.Context, token string, target objectids.ProjectID, requiredOp string) error {
	_, err := v.ValidateGRPC(ctx, token, target, requiredOp)
	return err
}

// ValidateRunActorGRPC verifies the eio1. bearer of a run, for an RPC that
// names no project (the admin assistant's tools, ADR-0064 section 4), and
// answers the person the run acts for. The token is checked against the run's
// own project, its signature, its live context and its epoch, exactly as for a
// call into a project; it grants no administration, which is decided at every
// call from the assistant's grant and the person's standing set.
func (v *InternalOBOVerifier) ValidateRunActorGRPC(ctx context.Context, token string) (objectids.UserID, error) {
	if v == nil || v.signer == nil {
		return objectids.UserID{}, oboRejected("verifier unavailable")
	}
	claims, err := v.signer.Verify(token)
	if err != nil {
		return objectids.UserID{}, err
	}
	if _, err := v.VerifyClaims(ctx, token, claims.ProjectID); err != nil {
		return objectids.UserID{}, err
	}
	return claims.ActorUserID, nil
}

func oboRefusalResult(refusal *InternalOBORefusal) map[string]any {
	body, err := json.Marshal(map[string]any{
		"status":  "refused",
		"code":    refusal.Code,
		"message": refusal.Message,
	})
	if err != nil {
		return errorResult(refusal.Error())
	}
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(body)}},
		"isError": true,
	}
}

// AuthorizeOBOOperation enforces project binding, ENDPOINT_OPERATIONS allowlist,
// and the material_in / material_out CREDENTIALS_VIA_FORM hard block for an eio1. call.
func AuthorizeOBOOperation(claims InternalOBOClaims, targetProjectID objectids.ProjectID, category string, target Tool) *InternalOBORefusal {
	if !claims.AllowsProject(targetProjectID) {
		return &InternalOBORefusal{
			Status:  http.StatusForbidden,
			Code:    "OBO_PROJECT_SCOPE_DENIED",
			Message: "internal OBO token does not permit this project",
		}
	}
	policy := ClassifyMCPTool(category, target)
	if policy.Material {
		return &InternalOBORefusal{
			Status:  http.StatusForbidden,
			Code:    ErrCodeCredentialsViaForm,
			Message: "Credentials are entered by the user in the credential form, never read or written by internal OBO run tokens.",
		}
	}
	if policy.Class == "" {
		return &InternalOBORefusal{
			Status:  http.StatusForbidden,
			Code:    "OBO_ENDPOINT_NOT_ALLOWED",
			Message: fmt.Sprintf("tool %q is not in ENDPOINT_OPERATIONS for internal OBO tokens", target.Name),
		}
	}
	if !claims.AllowsOperation(policy.Class) {
		return &InternalOBORefusal{
			Status:  http.StatusForbidden,
			Code:    "OBO_OPERATION_SCOPE_DENIED",
			Message: fmt.Sprintf("internal OBO token lacks %q scope required for %q", policy.Class, target.Name),
		}
	}
	return nil
}

// IsMaterialEndpointPath reports whether an HTTP/RPC operation path carries secret
// material_in or material_out and must always be refused with CREDENTIALS_VIA_FORM.
func IsMaterialEndpointPath(method, path string) bool {
	lowerPath := strings.ToLower(strings.TrimSpace(path))
	upperMethod := strings.ToUpper(strings.TrimSpace(method))
	if strings.Contains(lowerPath, "/secrets/") {
		switch upperMethod {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			return true
		case http.MethodGet:
			if strings.Contains(lowerPath, "/raw") || strings.Contains(lowerPath, "/plaintext") || strings.Contains(lowerPath, "/unhide") || strings.Contains(lowerPath, "/reveal") {
				return true
			}
		}
	}
	return strings.Contains(lowerPath, "material_in") || strings.Contains(lowerPath, "material_out")
}
