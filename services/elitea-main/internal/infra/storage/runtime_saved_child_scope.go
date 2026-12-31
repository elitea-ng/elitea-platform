package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sort"
	"strconv"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	httpapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/httpaction"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"google.golang.org/grpc/codes"
	"gopkg.in/yaml.v3"
)

// SavedChildScopeRegistry registers and reads Main-owned saved-child scopes (0152).
type SavedChildScopeRegistry interface {
	RegisterSavedChild(context.Context, ContentClaim, scope.Registration) (scope.Wire, error)
}

// SavedChildScopeReader resolves a registered saved-child scope (0152) for a
// specific consumer purpose (e.g. nested_http, and later nested_db in 5e-4).
type SavedChildScopeReader interface {
	ReadRegisteredSavedChildScope(context.Context, ContentClaim, scope.Reference, scope.Purpose, string) (scope.OwningDefinition, error)
}

func (s *ContentServer) WithSavedChildScopes(registry SavedChildScopeRegistry) *ContentServer {
	if s != nil {
		s.savedChildScopes = registry
	}
	return s
}

// RegisterSavedChildScope registers one claim-bound saved-child scope (0152)
// and returns the immutable scope_ref ({scope_id, revision: 1, digest_sha256}).
func (s *ContentServer) RegisterSavedChildScope(ctx context.Context, request *runtimev1.RegisterSavedChildScopeRequestV1) (*runtimev1.RegisterSavedChildScopeResponseV1, error) {
	registry := s.savedChildScopes
	if registry == nil {
		return nil, contentStatus(codes.Unimplemented)
	}
	release, err := acquireContentSlot(s.requests)
	if err != nil {
		return nil, err
	}
	defer release()
	claim, err := parseExecutionClaim(ctx, request.GetScope())
	if err != nil {
		return nil, s.unauthenticated(ctx, "RegisterSavedChildScope", request.GetScope().GetExecutionId())
	}
	raw := request.GetRegistrationJson()
	if len(raw) == 0 {
		return nil, contentStatus(codes.InvalidArgument)
	}
	if len(raw) > scope.MaxWireBytes {
		return nil, contentStatus(codes.ResourceExhausted)
	}
	var registration scope.Registration
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&registration) != nil || decoder.Decode(new(any)) != io.EOF || registration.Validate() != nil {
		return nil, contentStatus(codes.InvalidArgument)
	}
	wire, err := registry.RegisterSavedChild(ctx, claim, registration)
	if err != nil {
		logger := s.logger
		if logger == nil {
			logger = slog.Default()
		}
		code := codes.PermissionDenied
		reason := "denied"
		if errors.Is(err, scope.ErrUnavailable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			code = codes.Unavailable
			reason = "unavailable"
		}
		logger.WarnContext(ctx, "saved child scope registration refused",
			slog.String("execution_id", claim.ExecutionID),
			slog.Uint64("generation", claim.Generation),
			slog.String("family_kind", boundedLogID(registration.Family.Kind)),
			slog.String("node_id", boundedLogID(registration.Family.NodeID)),
			slog.String("owned_node_id", boundedLogID(registration.Family.OwnedNodeID)),
			slog.String("grpc_code", code.String()),
			slog.String("reason", reason),
		)
		return nil, contentStatus(code)
	}
	// SEC-5E4-01: never return an OK scope_ref when NestedDB was requested
	// unless the returned canonical wire explicitly authorizes NestedDB.
	if slices.Contains(registration.Purposes, scope.NestedDB) && !wire.Allows(scope.NestedDB) {
		logger := s.logger
		if logger == nil {
			logger = slog.Default()
		}
		logger.WarnContext(ctx, "saved child scope registration refused",
			slog.String("execution_id", claim.ExecutionID),
			slog.Uint64("generation", claim.Generation),
			slog.String("family_kind", boundedLogID(registration.Family.Kind)),
			slog.String("node_id", boundedLogID(registration.Family.NodeID)),
			slog.String("owned_node_id", boundedLogID(registration.Family.OwnedNodeID)),
			slog.String("grpc_code", codes.PermissionDenied.String()),
			slog.String("reason", "nested_db_not_allowed"),
		)
		return nil, contentStatus(codes.PermissionDenied)
	}
	refJSON, err := json.Marshal(wire.Reference())
	if err != nil || len(refJSON) > 4096 {
		return nil, contentStatus(codes.Unavailable)
	}
	return &runtimev1.RegisterSavedChildScopeResponseV1{ScopeRefJson: refJSON}, nil
}

// CapturedSavedChildCatalog contains Main bytes only, before credential redemption.
// Registration requests cannot supply these definitions or their project/actor.
type CapturedSavedChildCatalog struct {
	Members     []scope.Member
	Definitions map[string][]byte
}
type SavedChildCatalogSource interface {
	CaptureSavedChildCatalog(context.Context, ContentClaim, HTTPActionInput, scope.OwningDefinition, scope.Registration) (CapturedSavedChildCatalog, error)
}

// Captures are populated only by Main's runtime-version freeze, before secrets.
type FrozenSavedChildVersionCapture interface {
	CaptureFrozenSavedChildVersion(context.Context, ContentClaim, objectids.ApplicationID, objectids.ApplicationVersionID, string, json.RawMessage, json.RawMessage) error
}
type FrozenSavedChildVersionReader interface {
	ReadFrozenSavedChildVersion(context.Context, ContentClaim, objectids.ApplicationID, objectids.ApplicationVersionID, string) (json.RawMessage, error)
}
type RuntimeSavedChildCatalogSource struct{ captures FrozenSavedChildVersionReader }

func NewRuntimeSavedChildCatalogSource(captures FrozenSavedChildVersionReader) (*RuntimeSavedChildCatalogSource, error) {
	if captures == nil {
		return nil, scope.ErrUnavailable
	}
	return &RuntimeSavedChildCatalogSource{captures}, nil
}
func (service *RuntimeApplicationVersionService) WithFrozenSavedChildVersionCapture(capture FrozenSavedChildVersionCapture) *RuntimeApplicationVersionService {
	if service != nil {
		service.savedChildCapture = capture
	}
	return service
}

// FreezeHTTPChildVersion overwrites any editable receipt before the existing
// Main definition hash and before materialization. Non-HTTP saved bytes retain
// their existing representation; there is no semantic numeric conversion.
func FreezeHTTPChildVersion(applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID, raw []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	var instructions string
	if len(raw) == 0 || len(raw) > scope.MaxDefinitionBytes || json.Unmarshal(raw, &fields) != nil {
		return nil, scope.ErrDenied
	}
	_, hadReceipt := fields["http_action_snapshot"]
	delete(fields, "http_action_snapshot")
	_, hadDBReceipt := fields["db_action_snapshot"]
	delete(fields, "db_action_snapshot")
	hadReceipt = hadReceipt || hadDBReceipt
	if json.Unmarshal(fields["instructions"], &instructions) != nil {
		return nil, scope.ErrDenied
	}
	var kind string
	_ = json.Unmarshal(fields["agent_type"], &kind)
	if kind != "pipeline" {
		if hadReceipt {
			return json.Marshal(fields)
		}
		return bytes.Clone(raw), nil
	}
	snapshot, err := httpapp.FreezeSnapshot(applicationID, versionID, instructions)
	if err != nil {
		return nil, scope.ErrDenied
	}
	if snapshot == nil {
		if hadReceipt {
			return json.Marshal(fields)
		}
		return bytes.Clone(raw), nil
	}
	fields["http_action_snapshot"], err = json.Marshal(snapshot)
	if err != nil {
		return nil, scope.ErrUnavailable
	}
	return json.Marshal(fields)
}

func (source *RuntimeSavedChildCatalogSource) CaptureSavedChildCatalog(ctx context.Context, claim ContentClaim, input HTTPActionInput, parent scope.OwningDefinition, request scope.Registration) (CapturedSavedChildCatalog, error) {
	if source == nil || source.captures == nil || request.Validate() != nil || parent.ResourceProjectID != input.ProjectID || parent.ActorID != input.ActorID {
		return CapturedSavedChildCatalog{}, scope.ErrDenied
	}
	var (
		selected SavedChild
		err      error
		owned    bool
	)
	if request.Family.Kind == "orchestrator_launch" {
		// Dynamic Orchestrator launches are authorized by the locked
		// execution_delegated_launches receipt inside RegisterSavedChild, never
		// by a static SavedChildEdge on parent.PreRedemptionVersion.
		selected = SavedChild{
			ApplicationID: request.Selected.ApplicationID,
			VersionID:     request.Selected.VersionID,
		}
	} else {
		selected, err = savedChildEdge(parent.PreRedemptionVersion, request.Family, input.ProjectID)
		owned = request.Family.Kind == "map_item" || request.Family.Kind == "parallel_branch"
	}
	rootID := selected
	if owned {
		rootID = SavedChild{ApplicationID: parent.ApplicationID, VersionID: parent.VersionID}
	}
	if err != nil || rootID.ApplicationID != request.Selected.ApplicationID || rootID.VersionID != request.Selected.VersionID || request.Selected.MemberPath != "" {
		return CapturedSavedChildCatalog{}, scope.ErrDenied
	}
	expected := map[string]string{}
	for _, member := range request.Members {
		expected[member.MemberPath] = member.FrozenDefinitionSHA256
	}
	capture := catalogCapture{source: source, claim: claim, expected: expected, input: input, cache: map[SavedChild][]byte{}, counted: map[SavedChild]bool{}, resolving: map[SavedChild]bool{}, definitions: map[string][]byte{}, members: map[string]scope.Member{}, blocked: map[string]bool{}}
	if owned {
		capture.rootOwnedNode = request.Family.OwnedNodeID
		capture.cache[rootID] = bytes.Clone(parent.PreRedemptionVersion)
	}
	if err = capture.saved(ctx, rootID, "", 0); err != nil {
		return CapturedSavedChildCatalog{}, err
	}
	if len(capture.members) != len(request.Members) {
		return CapturedSavedChildCatalog{}, scope.ErrDenied
	}
	result := CapturedSavedChildCatalog{Definitions: capture.definitions}
	for _, wanted := range request.Members {
		member, ok := capture.members[wanted.MemberPath]
		expectedThread := request.Family.ChildThreadID
		if wanted.MemberPath != "" {
			expectedThread += "/" + wanted.MemberPath
		}
		if !ok || wanted.ThreadID != expectedThread || wanted.FrozenDefinitionSHA256 != member.FrozenDefinitionSHA256 {
			return CapturedSavedChildCatalog{}, scope.ErrDenied
		}
		member.ThreadID = wanted.ThreadID
		result.Members = append(result.Members, member)
	}
	root := capture.members[""]
	if root.FrozenDefinitionSHA256 != request.Selected.FrozenDefinitionSHA256 {
		return CapturedSavedChildCatalog{}, scope.ErrDenied
	}
	return result, nil
}

type catalogCapture struct {
	source        *RuntimeSavedChildCatalogSource
	claim         ContentClaim
	expected      map[string]string
	input         HTTPActionInput
	cache         map[SavedChild][]byte
	counted       map[SavedChild]bool
	resolving     map[SavedChild]bool
	definitions   map[string][]byte
	members       map[string]scope.Member
	hops          int
	edges         int
	rootOwnedNode string
	blocked       map[string]bool
	total         int
}

func (capture *catalogCapture) saved(ctx context.Context, id SavedChild, path string, depth int) error {
	if depth > scope.MaxMemberPathTiers || capture.edges >= scope.MaxEdgeTraversals || len(capture.members) == scope.MaxFamilyMembers || capture.resolving[id] {
		return scope.ErrDenied
	}
	if !capture.counted[id] {
		if capture.hops >= scope.MaxAncestors {
			return scope.ErrDenied
		}
		capture.hops++
		capture.counted[id] = true
	}
	capture.edges++
	capture.resolving[id] = true
	defer delete(capture.resolving, id)
	raw := capture.cache[id]
	if raw == nil {
		expected := capture.expected[path]
		if !scope.ValidDigest(expected) {
			return scope.ErrDenied
		}
		var err error
		raw, err = capture.source.captures.ReadFrozenSavedChildVersion(ctx, capture.claim, id.ApplicationID, id.VersionID, expected)
		if err != nil {
			return err
		}
		if scope.FrozenDefinitionDigest(capture.input.ProjectID, id.ApplicationID, id.VersionID, raw) != expected {
			return scope.ErrDenied
		}
		if len(raw) > scope.MaxDefinitionBytes || capture.total+len(raw) > scope.MaxCatalogBytes {
			return scope.ErrDenied
		}
		capture.total += len(raw)
		capture.cache[id] = bytes.Clone(raw)
	}
	if scope.FrozenDefinitionDigest(capture.input.ProjectID, id.ApplicationID, id.VersionID, raw) != capture.expected[path] {
		return scope.ErrDenied
	}
	var version struct {
		Instructions string `json:"instructions"`
		AgentType    string `json:"agent_type"`
	}
	if json.Unmarshal(raw, &version) != nil {
		return scope.ErrDenied
	}
	digest := scope.FrozenDefinitionDigest(capture.input.ProjectID, id.ApplicationID, id.VersionID, raw)
	capture.definitions[digest] = bytes.Clone(raw)
	if _, exists := capture.members[path]; exists {
		return scope.ErrDenied
	}
	capture.members[path] = scope.Member{MemberPath: path, ApplicationID: id.ApplicationID, VersionID: id.VersionID, FrozenDefinitionSHA256: digest, YAMLSHA256: scope.Digest([]byte(version.Instructions))}
	if version.AgentType != "pipeline" {
		return nil
	}
	nodes, err := savedPipelineNodes(version.Instructions)
	if err != nil {
		return err
	}
	owned, err := savedOwnedNodeIDs(nodes)
	if err != nil {
		return err
	}
	member := capture.members[path]
	for nodeID := range nodes {
		if path == "" && capture.rootOwnedNode != "" {
			if nodeID == capture.rootOwnedNode {
				member.AllowedNodeIDs = append(member.AllowedNodeIDs, nodeID)
			}
			continue
		}
		if !capture.blocked[path] && !owned[nodeID] {
			member.AllowedNodeIDs = append(member.AllowedNodeIDs, nodeID)
		}
	}
	sort.Strings(member.AllowedNodeIDs)
	capture.members[path] = member
	for nodeID, node := range nodes {
		if path == "" && capture.rootOwnedNode != "" && nodeID != capture.rootOwnedNode {
			continue
		}
		if scalar(node["type"]) != "agent" {
			continue
		}
		child, err := savedToolSelection(raw, scalar(node["tool"]), capture.input.ProjectID)
		if err != nil {
			return err
		}
		next := nodeID
		if path != "" {
			next = path + "/" + nodeID
		}
		if capture.blocked[path] || owned[nodeID] && (path != "" || capture.rootOwnedNode != nodeID) {
			capture.blocked[next] = true
		}
		if err = capture.saved(ctx, child, next, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// The caller's selector is checked against the exact immutable parent tool.
// Same names without matching selected IDs never authorize another application.
func savedToolSelection(raw []byte, alias string, project objectids.ProjectID) (SavedChild, error) {
	return savedToolSelectionBy(raw, alias, project, false)
}

// Native call names are generated from selected IDs by application_tool_name.
// The editable display alias does not select an application for a model call.
func savedNativeToolSelection(raw []byte, callName string, project objectids.ProjectID) (SavedChild, error) {
	return savedToolSelectionBy(raw, callName, project, true)
}

// SavedChild names one saved application version: the agent and its version.
type SavedChild struct {
	ApplicationID objectids.ApplicationID
	VersionID     objectids.ApplicationVersionID
}

// SavedApplicationCallName is the name of the tool that calls a saved agent
// version. It is not the two ids: they are 72 characters of text, more than the
// 64 that a model provider allows in a tool name, so the name carries the first
// 12 bytes of a SHA-256 over their text. The worker writes the same name
// (agents/application_tools.rs application_key).
func SavedApplicationCallName(application objectids.ApplicationID, version objectids.ApplicationVersionID) string {
	sum := sha256.New()
	sum.Write([]byte("elitea.application-tool-key.v1\x00"))
	sum.Write([]byte(application.String()))
	sum.Write([]byte(version.String()))
	return "elitea_agent_" + hex.EncodeToString(sum.Sum(nil)[:12])
}

func savedToolSelectionBy(raw []byte, alias string, project objectids.ProjectID, native bool) (SavedChild, error) {
	var version struct {
		Tools []struct {
			Kind     string `json:"type"`
			Alias    string `json:"toolkit_name"`
			Settings struct {
				ApplicationID objectids.ApplicationID        `json:"application_id"`
				VersionID     objectids.ApplicationVersionID `json:"application_version_id"`
				ProjectID     *objectids.ProjectID           `json:"application_project_id"`
			} `json:"settings"`
		} `json:"tools"`
	}
	if alias == "" || json.Unmarshal(raw, &version) != nil {
		return SavedChild{}, scope.ErrDenied
	}
	var selected SavedChild
	found := false
	for _, tool := range version.Tools {
		name := tool.Alias
		if native {
			name = SavedApplicationCallName(tool.Settings.ApplicationID, tool.Settings.VersionID)
		}
		if name != alias {
			continue
		}
		if found || tool.Kind != "application" || !tool.Settings.ApplicationID.Valid() || !tool.Settings.VersionID.Valid() || tool.Settings.ProjectID != nil && *tool.Settings.ProjectID != project {
			return SavedChild{}, scope.ErrDenied
		}
		found = true
		selected = SavedChild{ApplicationID: tool.Settings.ApplicationID, VersionID: tool.Settings.VersionID}
	}
	if !found {
		return SavedChild{}, scope.ErrDenied
	}
	return selected, nil
}

const maxParallelBranches = 16

func savedChildEdge(raw []byte, family scope.OriginalFamily, project objectids.ProjectID) (SavedChild, error) {
	if family.Kind == "agent_native" {
		return savedNativeToolSelection(raw, family.NodeID, project)
	}
	var version struct {
		Instructions string `json:"instructions"`
	}
	if json.Unmarshal(raw, &version) != nil {
		return SavedChild{}, scope.ErrDenied
	}
	nodes, err := savedPipelineNodes(version.Instructions)
	if err != nil {
		return SavedChild{}, err
	}
	node := nodes[family.NodeID]
	if node == nil {
		return SavedChild{}, scope.ErrDenied
	}
	switch family.Kind {
	case "agent_graph":
		owned, err := savedOwnedNodeIDs(nodes)
		if err != nil || owned[family.NodeID] || scalar(node["type"]) != "agent" {
			return SavedChild{}, scope.ErrDenied
		}
		return savedToolSelection(raw, scalar(node["tool"]), project)
	case "map_item":
		if scalar(node["type"]) != "map" || scalar(node["worker"]) != family.OwnedNodeID {
			return SavedChild{}, scope.ErrDenied
		}
		limit := uint64(maxFanoutChildren)
		if maxItemsNode := node["max_items"]; maxItemsNode != nil {
			if maxItemsNode.Kind != yaml.ScalarNode || maxItemsNode.Tag != "!!int" || maxItemsNode.Anchor != "" {
				return SavedChild{}, scope.ErrDenied
			}
			parsed, err := strconv.ParseUint(maxItemsNode.Value, 10, 32)
			if err != nil || parsed == 0 || parsed > maxFanoutChildren {
				return SavedChild{}, scope.ErrDenied
			}
			limit = parsed
		}
		if uint64(family.Ordinal) >= limit {
			return SavedChild{}, scope.ErrDenied
		}
	case "parallel_branch":
		if scalar(node["type"]) != "parallel" {
			return SavedChild{}, scope.ErrDenied
		}
		branches := node["branches"]
		if branches == nil || branches.Kind != yaml.SequenceNode || len(branches.Content) > maxParallelBranches || family.Ordinal >= maxParallelBranches || int(family.Ordinal) >= len(branches.Content) {
			return SavedChild{}, scope.ErrDenied
		}
		branch, err := scopeYAMLFields(branches.Content[family.Ordinal])
		if err != nil || scalar(branch["node"]) != family.OwnedNodeID {
			return SavedChild{}, scope.ErrDenied
		}
	default:
		return SavedChild{}, scope.ErrDenied
	}
	owned := nodes[family.OwnedNodeID]
	if owned == nil {
		return SavedChild{}, scope.ErrDenied
	}
	switch scalar(owned["type"]) {
	case "agent":
		return savedToolSelection(raw, scalar(owned["tool"]), project)
	case "http", "db", "code":
		// Direct HTTP Request, DB Action, or Code node owned by a Parallel
		// branch or Map worker. The node lives directly in the parent pipeline;
		// no child application edge exists.
		return SavedChild{}, nil
	default:
		return SavedChild{}, scope.ErrDenied
	}
}

// SavedChildEdge is a pure declaration selector for the registering repository.
// It does not grant execution; the current-claim transaction and registry do.
func SavedChildEdge(raw []byte, family scope.OriginalFamily, project objectids.ProjectID) (SavedChild, error) {
	return savedChildEdge(raw, family, project)
}
func scalar(node *yaml.Node) string {
	if node == nil || node.Kind != yaml.ScalarNode || node.Tag != "!!str" || node.Anchor != "" {
		return ""
	}
	return node.Value
}
func scopeYAMLFields(node *yaml.Node) (map[string]*yaml.Node, error) {
	if node == nil || node.Kind != yaml.MappingNode || node.Anchor != "" || len(node.Content)%2 != 0 {
		return nil, scope.ErrDenied
	}
	fields := map[string]*yaml.Node{}
	for i := 0; i < len(node.Content); i += 2 {
		key := scalar(node.Content[i])
		if key == "" || fields[key] != nil {
			return nil, scope.ErrDenied
		}
		fields[key] = node.Content[i+1]
	}
	return fields, nil
}
func savedPipelineNodes(instructions string) (map[string]map[string]*yaml.Node, error) {
	if len(instructions) > 64*1024 {
		return nil, scope.ErrDenied
	}
	decoder := yaml.NewDecoder(bytes.NewBufferString(instructions))
	var document yaml.Node
	if decoder.Decode(&document) != nil || len(document.Content) != 1 || decoder.Decode(new(yaml.Node)) != io.EOF {
		return nil, scope.ErrDenied
	}
	count := 0
	var walk func(*yaml.Node, int) bool
	walk = func(node *yaml.Node, depth int) bool {
		count++
		if count > 16000 || depth > 32 || node.Anchor != "" || node.Kind == yaml.AliasNode {
			return false
		}
		for _, child := range node.Content {
			if !walk(child, depth+1) {
				return false
			}
		}
		return true
	}
	if !walk(&document, 0) {
		return nil, scope.ErrDenied
	}
	root, err := scopeYAMLFields(document.Content[0])
	if err != nil {
		return nil, err
	}
	nodes := root["nodes"]
	if nodes == nil || nodes.Kind != yaml.SequenceNode || len(nodes.Content) > 128 {
		return nil, scope.ErrDenied
	}
	result := map[string]map[string]*yaml.Node{}
	for _, raw := range nodes.Content {
		fields, err := scopeYAMLFields(raw)
		id := scalar(fields["id"])
		if err != nil || !scope.ValidNodeID(id) || result[id] != nil {
			return nil, scope.ErrDenied
		}
		result[id] = fields
	}
	return result, nil
}

func savedOwnedNodeIDs(nodes map[string]map[string]*yaml.Node) (map[string]bool, error) {
	owned := map[string]bool{}
	for _, node := range nodes {
		switch scalar(node["type"]) {
		case "map":
			worker := scalar(node["worker"])
			if worker == "" || nodes[worker] == nil || owned[worker] {
				return nil, scope.ErrDenied
			}
			owned[worker] = true
		case "parallel":
			branches := node["branches"]
			if branches == nil || branches.Kind != yaml.SequenceNode {
				return nil, scope.ErrDenied
			}
			for _, raw := range branches.Content {
				branch, err := scopeYAMLFields(raw)
				id := scalar(branch["node"])
				if err != nil || id == "" || nodes[id] == nil || owned[id] {
					return nil, scope.ErrDenied
				}
				owned[id] = true
			}
		}
	}
	return owned, nil
}
