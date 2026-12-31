package seed

import (
	"crypto/sha256"
	"fmt"
	"math"
)

// Full-size counts of the load test set (ADR-0074 S0a). `--scale` multiplies
// the first three; the conversations per user stay as they are unless a flag
// changes them.
const (
	fullUsers                = 5000
	fullProjects             = 500
	fullAgents               = 200
	defaultConversationCount = 20
)

// Plan is what one seed run makes. It is a pure function of the flags: the same
// seed and sizes give the same names and the same client ids, on every machine.
type Plan struct {
	Seed                 int64
	Users                int
	Projects             int
	Agents               int
	ConversationsPerUser int
	EmailDomain          string
}

// scaled is ceil(full * scale), never below one: a tiny set still has every
// kind of thing in it.
func scaled(full int, scale float64) int {
	n := int(math.Ceil(float64(full)*scale - 1e-9))
	if n < 1 {
		n = 1
	}
	return n
}

// guid derives a version 5 style GUID from the seed, a kind and an index. The
// server assigns the ids of what it stores; these are the ones the client
// chooses (the idempotency key of a conversation), and they are GUIDs like
// every id of the platform.
func guid(seed int64, kind string, index int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("loadgen/v1/%d/%s/%d", seed, kind, index)))
	b := sum[:16]
	b[6] = b[6]&0x0f | 0x50
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// UserEmail is the address a seeded user signs in with.
func (p Plan) UserEmail(i int) string {
	return fmt.Sprintf("loadgen-%d-u%05d@%s", p.Seed, i, p.EmailDomain)
}

// ProjectName names a team project.
func (p Plan) ProjectName(i int) string { return fmt.Sprintf("loadgen-%d-project-%04d", p.Seed, i) }

// AgentName names an agent.
func (p Plan) AgentName(i int) string { return fmt.Sprintf("loadgen-%d-agent-%04d", p.Seed, i) }

// AgentProject is the index of the project that holds agent i.
func (p Plan) AgentProject(i int) int { return i % p.Projects }

// UserProject is the index of the team project user i belongs to.
func (p Plan) UserProject(i int) int { return i % p.Projects }

// ConversationName names conversation n of user i.
func (p Plan) ConversationName(i, n int) string {
	return fmt.Sprintf("loadgen-%d-u%05d-c%02d", p.Seed, i, n)
}

// ConversationKey is the client request id of conversation n of user i: the
// platform answers the conversation it already made for the same id, which is
// what makes a second run create nothing.
func (p Plan) ConversationKey(i, n int) string {
	return guid(p.Seed, fmt.Sprintf("conversation/%d", i), n)
}

// ProjectPrefix and friends are what an earlier run's rows are found by.
func (p Plan) ProjectPrefix() string { return fmt.Sprintf("loadgen-%d-project-", p.Seed) }

// AgentPrefix is the name prefix of this seed's agents.
func (p Plan) AgentPrefix() string { return fmt.Sprintf("loadgen-%d-agent-", p.Seed) }

// ModelTitle and CredentialTitle name the platform rows the agents use.
func (p Plan) ModelTitle() string { return fmt.Sprintf("loadgen-%d-model", p.Seed) }

// CredentialTitle names the platform credential of the mock model.
func (p Plan) CredentialTitle() string { return fmt.Sprintf("loadgen-%d-credential", p.Seed) }

// TokenName names the personal access token minted for every user.
func (p Plan) TokenName() string { return fmt.Sprintf("loadgen-%d", p.Seed) }
