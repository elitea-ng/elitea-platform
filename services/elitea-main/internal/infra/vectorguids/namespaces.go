package vectorguids

import (
	"crypto/sha256"
	"fmt"
	"math/big"

	"github.com/google/uuid"
)

// The vector namespace of a wiki, a graph, an agent's memory and a memory
// toolkit's label is a hash of the objects it belongs to. Before the switch to
// GUIDs the hash held the numbers of the objects; now it holds their GUIDs. The
// upgrade moves each point from the first to the second, so it computes both.
//
// Every formula here is pinned by a test, and the same values are pinned in Rust
// (services/elitea-vector/src/guid_keys.rs): the engines and the memory tools
// compute the new ones there. A change of any of them orphans stored vectors.

var (
	// inventoryRoot is UUIDv5(NAMESPACE_URL,
	// "https://elitea.ai/ns/inventory/graph-vectors"), the Inventory engine's
	// store::vectors::NAMESPACE_ROOT.
	inventoryRoot = uuid.MustParse("634fdd4c-7b6b-5648-80b0-46de40560443")
	// deepwikiRoot is the DeepWiki engine's DEEPWIKI_NAMESPACE.
	deepwikiRoot = uuid.MustParse("5669574f-401d-4878-a59e-0c34ecc43970")
	// agentMemoryRoot is UUIDv5(NAMESPACE_URL, "https://elitea.ai/ns/agent-memory").
	agentMemoryRoot = uuid.NewSHA1(uuid.NameSpaceURL, []byte("https://elitea.ai/ns/agent-memory"))
)

// Domains of the memory namespace hash: the version before and after the switch.
const (
	memoryDomainBefore = "elitea.memory.namespace.v4\x00"
	memoryDomainNow    = "elitea.memory.namespace.v5\x00"
)

func named(root uuid.UUID, name string) string {
	return uuid.NewSHA1(root, []byte(name)).String()
}

// legacyInventoryNamespace is the namespace of the Inventory graph of a toolkit,
// from the numbers of the project and the toolkit.
func legacyInventoryNamespace(projectNumber, toolkitNumber int64) string {
	return named(inventoryRoot, fmt.Sprintf("%d/%d", projectNumber, toolkitNumber))
}

// inventoryNamespace is the same namespace from the GUIDs.
func inventoryNamespace(projectGUID, toolkitGUID string) string {
	return named(inventoryRoot, projectGUID+"/"+toolkitGUID)
}

// legacyDeepWikiNamespace is the namespace of a wiki, from the project's number
// and the wiki id (a text taken from the repository, with no number in it).
func legacyDeepWikiNamespace(projectNumber int64, wikiID string) string {
	return named(deepwikiRoot, fmt.Sprintf("%d/%s", projectNumber, wikiID))
}

// deepWikiNamespace is the same namespace from the project's GUID.
func deepWikiNamespace(projectGUID, wikiID string) string {
	return named(deepwikiRoot, projectGUID+"/"+wikiID)
}

// legacyAgentMemoryNamespace is the namespace of an agent's memory, from the
// numbers of the project and the agent.
func legacyAgentMemoryNamespace(projectNumber, agentNumber int64) string {
	return named(agentMemoryRoot, fmt.Sprintf("%d/%d", projectNumber, agentNumber))
}

// agentMemoryNamespace is the same namespace from the GUIDs.
func agentMemoryNamespace(projectGUID, agentGUID string) string {
	return named(agentMemoryRoot, projectGUID+"/"+agentGUID)
}

// memoryNamespace is the first 16 bytes of
// SHA-256(domain || toolkit || len(label) as u64 big-endian || label), with the
// UUID version (8, custom) and variant bits set: libs/rust/vector-index
// memory::namespace_id. The toolkit is eight bytes (its number, big-endian) before
// the switch and its GUID text after it.
func memoryNamespace(domain string, toolkit []byte, label string) string {
	hash := sha256.New()
	hash.Write([]byte(domain))
	hash.Write(toolkit)
	hash.Write(big.NewInt(int64(len(label))).FillBytes(make([]byte, 8)))
	hash.Write([]byte(label))
	var bytes uuid.UUID
	copy(bytes[:], hash.Sum(nil)[:16])
	bytes[6] = (bytes[6] & 0x0f) | 0x80
	bytes[8] = (bytes[8] & 0x3f) | 0x80
	return bytes.String()
}

// legacyMemoryNamespace is the namespace of a memory toolkit's label, from the
// toolkit's number.
func legacyMemoryNamespace(toolkitNumber int64, label string) string {
	return memoryNamespace(memoryDomainBefore, big.NewInt(toolkitNumber).FillBytes(make([]byte, 8)), label)
}

// memoryNamespaceNow is the same namespace from the toolkit's GUID.
func memoryNamespaceNow(toolkitGUID, label string) string {
	return memoryNamespace(memoryDomainNow, []byte(toolkitGUID), label)
}

// legacyPointID is the id of a point as it was before the switch: UUIDv5 under
// the point's namespace of the parts, each as "<byte length>:<bytes>", the first
// being the project's decimal number. Only the tests use it: the service computes
// the id of a copy, and nothing needs to find an old point by its id.
func legacyPointID(projectNumber string, namespace uuid.UUID, parts ...string) uuid.UUID {
	name := ""
	for _, part := range append([]string{projectNumber}, parts...) {
		name += fmt.Sprintf("%d:%s", len(part), part)
	}
	return uuid.NewSHA1(namespace, []byte(name))
}
