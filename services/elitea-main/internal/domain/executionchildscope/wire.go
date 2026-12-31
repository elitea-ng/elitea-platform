package executionchildscope

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"sort"
)

// Wire is produced by Main after exact family registration. It contains only
// immutable selectors. Definitions are owned alongside it, never Worker state.
type Wire struct {
	SchemaVersion       string              `json:"schema_version"`
	ScopeID             string              `json:"scope_id"`
	Revision            uint64              `json:"revision"`
	ExecutionID         string              `json:"execution_id"`
	Generation          uint64              `json:"generation"`
	TenantID            string              `json:"tenant_id"`
	ResourceProjectID   objectids.ProjectID `json:"resource_project_id"`
	ProjectionProjectID objectids.ProjectID `json:"projection_project_id"`
	ActorID             objectids.UserID    `json:"actor_id"`
	RootInputSHA256     string              `json:"root_input_sha256"`
	Parent              *Reference          `json:"parent,omitempty"`
	Family              OriginalFamily      `json:"family"`
	Selected            SavedSelector       `json:"selected"`
	Members             []Member            `json:"members"`
	RequestedPurposes   []Purpose           `json:"requested_purposes"`
	Purposes            []Purpose           `json:"purposes"`
}

func (wire Wire) Reference() Reference {
	return Reference{wire.ScopeID, wire.Revision, Digest(wire.CanonicalBytes())}
}
func (wire Wire) CanonicalBytes() []byte {
	// The cross-language wire uses arrays even for definition-only members or
	// denied consumer grants. JSON null is not an alternate canonical image.
	if wire.Family.AdmittedThreads == nil {
		wire.Family.AdmittedThreads = []string{}
	}
	if wire.Members == nil {
		wire.Members = []Member{}
	}
	if wire.RequestedPurposes == nil {
		wire.RequestedPurposes = []Purpose{}
	}
	if wire.Purposes == nil {
		wire.Purposes = []Purpose{}
	}
	wire.Members = append([]Member{}, wire.Members...)
	for i := range wire.Members {
		if wire.Members[i].AllowedNodeIDs == nil {
			wire.Members[i].AllowedNodeIDs = []string{}
		}
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		return nil
	}
	return raw
}

// FrozenDefinitionDigest is the one framing of a frozen definition's digest
// (libs/proto/elitea/runtime/v1/runtime_application_version_v1.md): SHA-256
// over the domain "elitea.runtime.application-definition.v2\x00", the 16 raw
// bytes of the project, application and version GUIDs, the definition length
// as 64-bit big endian, then the definition bytes. It is the framing the switch
// command writes for the digests it computes again
// (agentidentity.VersionDefinitionDigestGUID), so a digest of the old form can
// never be read as this one. Number tokens inside the definition bytes are
// opaque; there is no cross-language JSON equality.
func FrozenDefinitionDigest(project objectids.ProjectID, application objectids.ApplicationID, version objectids.ApplicationVersionID, raw []byte) string {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(raw)))
	hash := sha256.New()
	_, _ = hash.Write([]byte("elitea.runtime.application-definition.v2\x00"))
	_, _ = hash.Write(project[:])
	_, _ = hash.Write(application[:])
	_, _ = hash.Write(version[:])
	_, _ = hash.Write(length[:])
	_, _ = hash.Write(raw)
	return hex.EncodeToString(hash.Sum(nil))
}

// OrchestratorLaunchChildThread derives the deterministic domain-separated
// child graph thread for an admitted orchestrator_launch scope.
func OrchestratorLaunchChildThread(parentThread, launchID, launchDigestSHA256 string) string {
	sum := sha256.New()
	_, _ = sum.Write([]byte("elitea.runtime.orchestrator-launch-thread.v1\x00"))
	_, _ = sum.Write([]byte(parentThread))
	_, _ = sum.Write([]byte{0})
	_, _ = sum.Write([]byte(launchID))
	_, _ = sum.Write([]byte{0})
	_, _ = sum.Write([]byte(launchDigestSHA256))
	return parentThread + "/orch-v1:" + hex.EncodeToString(sum.Sum(nil))
}

// OrchestratorLaunchDurableThread derives the execution-independent thread
// for a delegated launch so a parked orchestrator execution and its
// fanout_wake continuation address the same checkpoint thread.
func OrchestratorLaunchDurableThread(
	parentThread, batchEventID string,
	ordinal uint32,
	callID, argumentsSHA256 string,
	applicationID objectids.ApplicationID,
	versionID objectids.ApplicationVersionID,
) string {
	var ord [8]byte
	binary.BigEndian.PutUint64(ord[:], uint64(ordinal))
	sum := sha256.New()
	_, _ = sum.Write([]byte("elitea.runtime.orchestrator-launch-durable-thread.v1\x00"))
	for _, field := range [][]byte{
		[]byte(parentThread),
		[]byte(batchEventID),
		ord[:],
		[]byte(callID),
		[]byte(argumentsSHA256),
		[]byte(applicationID.String()),
		[]byte(versionID.String()),
	} {
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(field)))
		_, _ = sum.Write(length[:])
		_, _ = sum.Write(field)
	}
	return parentThread + "/orch-v1:" + hex.EncodeToString(sum.Sum(nil))
}

// The slot excludes input/config/catalog/child bytes: altering those under the
// same original visit must conflict with the immutable row, not create a key.
// Native model call identity and orchestrator launch identity are distinct from
// graph visit identity.
func (wire Wire) OccurrenceID() string {
	type slot struct {
		Execution  string
		Generation uint64
		Input      string
		Parent     *Reference
		Kind       string
		Thread     string
		Node       string
		Step       uint64
		Ordinal    uint32
		Invocation string
		Batch      string
		Call       string
		LaunchID   string `json:"launch_id,omitempty"`
	}
	original := slot{Execution: wire.ExecutionID, Generation: wire.Generation, Input: wire.RootInputSHA256, Parent: wire.Parent, Kind: wire.Family.Kind, Thread: wire.Family.ParentThreadID, Ordinal: wire.Family.Ordinal}
	switch wire.Family.Kind {
	case "agent_native":
		original.Invocation = wire.Family.OriginalInvocationID
		original.Batch = wire.Family.OriginalBatchSHA256
		original.Call = wire.Family.OriginalCallID
	case "orchestrator_launch":
		// Key strictly on (Execution, Generation, Input, Parent, Kind, LaunchID)
		// so retries with a different client-supplied OriginalInvocationID
		// collide on the same immutable scope row rather than minting duplicates.
		original.Ordinal = 0
		if wire.Family.DelegatedLaunch != nil {
			original.LaunchID = wire.Family.DelegatedLaunch.LaunchID
		}
	default:
		original.Node = wire.Family.NodeID
		original.Step = wire.Family.GraphStep
	}
	raw, _ := json.Marshal(original)
	return Digest(append([]byte("elitea.runtime.saved-child-occurrence.v1\x00"), raw...))
}

func (wire *Wire) Canonicalize() {
	sort.Strings(wire.Family.AdmittedThreads)
	sort.Slice(wire.Members, func(i, j int) bool { return wire.Members[i].MemberPath < wire.Members[j].MemberPath })
	sort.Slice(wire.Purposes, func(i, j int) bool { return wire.Purposes[i] < wire.Purposes[j] })
	sort.Slice(wire.RequestedPurposes, func(i, j int) bool { return wire.RequestedPurposes[i] < wire.RequestedPurposes[j] })
	wire.ScopeID = wire.OccurrenceID()
}

func DecodeWire(raw []byte) (Wire, error) {
	if len(raw) == 0 || len(raw) > MaxWireBytes {
		return Wire{}, ErrDenied
	}
	var wire Wire
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&wire) != nil || decoder.Decode(new(any)) != io.EOF || !bytes.Equal(raw, wire.CanonicalBytes()) {
		return Wire{}, ErrDenied
	}
	requested := make([]RequestedMember, len(wire.Members))
	seenRoot := false
	for i, member := range wire.Members {
		if member.SourceReference == nil || member.SourceReference.Validate() != nil || member.SourceReference.ApplicationID != member.ApplicationID || member.SourceReference.VersionID != member.VersionID || member.SourceReference.YAMLSHA256 != member.YAMLSHA256 {
			return Wire{}, ErrDenied
		}
		if !member.ApplicationID.Valid() || !member.VersionID.Valid() || !ValidDigest(member.YAMLSHA256) || i > 0 && wire.Members[i-1].MemberPath >= member.MemberPath {
			return Wire{}, ErrDenied
		}
		if len(member.AllowedNodeIDs) > 128 {
			return Wire{}, ErrDenied
		}
		for j, node := range member.AllowedNodeIDs {
			if !ValidNodeID(node) || j > 0 && member.AllowedNodeIDs[j-1] >= node {
				return Wire{}, ErrDenied
			}
		}
		requested[i] = RequestedMember{member.MemberPath, member.ThreadID, member.FrozenDefinitionSHA256}
		if member.MemberPath == "" {
			seenRoot = member.ThreadID == wire.Family.ChildThreadID && member.ApplicationID == wire.Selected.ApplicationID && member.VersionID == wire.Selected.VersionID && member.FrozenDefinitionSHA256 == wire.Selected.FrozenDefinitionSHA256
		}
	}
	registration := Registration{wire.SchemaVersion, wire.Parent, wire.Family, wire.Selected, wire.RequestedPurposes, requested}
	if registration.Validate() != nil || !seenRoot || wire.Revision != 1 || !executionID(wire.ExecutionID) || wire.Generation == 0 || !bounded(wire.TenantID, 128) || !wire.ResourceProjectID.Valid() || !wire.ProjectionProjectID.Valid() || !wire.ActorID.Valid() || !ValidDigest(wire.RootInputSHA256) || wire.ScopeID != wire.OccurrenceID() {
		return Wire{}, ErrDenied
	}
	for i := 1; i < len(wire.Family.AdmittedThreads); i++ {
		if wire.Family.AdmittedThreads[i-1] >= wire.Family.AdmittedThreads[i] {
			return Wire{}, ErrDenied
		}
	}
	for i := 1; i < len(wire.Purposes); i++ {
		if wire.Purposes[i-1] >= wire.Purposes[i] {
			return Wire{}, ErrDenied
		}
	}
	for i, purpose := range wire.RequestedPurposes {
		if !purpose.Valid() || i > 0 && wire.RequestedPurposes[i-1] >= purpose {
			return Wire{}, ErrDenied
		}
	}
	for _, purpose := range wire.Purposes {
		found := false
		for _, requested := range wire.RequestedPurposes {
			found = found || purpose == requested
		}
		if !found || !purpose.Valid() {
			return Wire{}, ErrDenied
		}
	}
	return wire, nil
}
func executionID(value string) bool {
	if len(value) != 32 {
		return false
	}
	for _, ch := range value {
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}
	return true
}
func (wire Wire) Allows(purpose Purpose) bool {
	for _, allowed := range wire.Purposes {
		if allowed == purpose {
			return purpose.Valid()
		}
	}
	return false
}
func (wire Wire) Member(thread string) (Member, error) {
	for _, member := range wire.Members {
		if member.ThreadID == thread {
			return member, nil
		}
	}
	return Member{}, ErrDenied
}
func (wire Wire) OwningDefinition(raw, definition []byte, thread string, ancestors []Reference) (OwningDefinition, error) {
	parsed, err := DecodeWire(raw)
	if err != nil || parsed.Reference() != wire.Reference() {
		return OwningDefinition{}, ErrDenied
	}
	member, err := wire.Member(thread)
	if err != nil || len(definition) == 0 || len(definition) > MaxDefinitionBytes || FrozenDefinitionDigest(wire.ResourceProjectID, member.ApplicationID, member.VersionID, definition) != member.FrozenDefinitionSHA256 {
		return OwningDefinition{}, ErrDenied
	}
	var fields map[string]json.RawMessage
	var instructions string
	if json.Unmarshal(definition, &fields) != nil || json.Unmarshal(fields["instructions"], &instructions) != nil || Digest([]byte(instructions)) != member.YAMLSHA256 {
		return OwningDefinition{}, ErrDenied
	}
	sourceReference := *member.SourceReference
	return OwningDefinition{Reference: wire.Reference(), SourceReference: &sourceReference, ThreadID: thread, MemberPath: member.MemberPath, AllowedNodeIDs: append([]string(nil), member.AllowedNodeIDs...), ExecutionID: wire.ExecutionID, Generation: wire.Generation, TenantID: wire.TenantID, ResourceProjectID: wire.ResourceProjectID, ProjectionProjectID: wire.ProjectionProjectID, ActorID: wire.ActorID, RootInputSHA256: wire.RootInputSHA256, ApplicationID: member.ApplicationID, VersionID: member.VersionID, FrozenDefinitionSHA256: member.FrozenDefinitionSHA256, YAMLSHA256: member.YAMLSHA256, Instructions: instructions, PreRedemptionVersion: bytes.Clone(definition), Family: wire.Family, Ancestors: append([]Reference(nil), ancestors...), Purposes: append([]Purpose(nil), wire.Purposes...), CanonicalWire: bytes.Clone(raw)}, nil
}
