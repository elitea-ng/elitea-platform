// Package skilltrust decides when a skill's text is untrusted (ADR-0051
// amendment 1, A1.6).
//
// A skill is text. A skill written in another project and forked into this one
// is third-party text that would steer a model with the standing of an
// instruction, so on the chat surfaces (a message's picks, a conversation's
// pins, Try) the worker shows it as quoted untrusted data (ADR-0043 decision
// 4) until this project has reviewed that exact text and trusted it.
//
// The unit of trust is one skill and one revision: the SHA-256 digest of the
// instructions, the same value the worker freezes. Any change to the text is a
// new revision and is untrusted again. Trust per publisher was rejected: it
// would let a later upstream edit take effect with no reading.
//
// Skills attached to an agent version are not covered. They are under the
// agent's own change control (ADR-0040), so nothing here changes them.
package skilltrust

import (
	"crypto/sha256"
	"encoding/hex"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
)

// Revision is the digest a trust record names: the hex SHA-256 of the skill's
// instructions. It must equal the revision the start path freezes into the
// turn (agentexecution.currentInstructionRevision), which a test pins.
func Revision(instructions string) string {
	digest := sha256.Sum256([]byte(instructions))
	return hex.EncodeToString(digest[:])
}

// Foreign reports the project a skill's base version was forked from, when it
// is not projectID. parentProjectID is the text of the version meta's
// `parent_project_id` ("" when the meta has none). A skill made, imported or
// published in the project has no parent, or has this project as its parent,
// and is never foreign. A parent that is not a GUID (a number included) is treated as
// foreign with an unknown (zero) publisher: a malformed lineage must not read
// as trusted.
func Foreign(parentProjectID string, projectID objectids.ProjectID) (publisherProjectID objectids.ProjectID, foreign bool) {
	parent := strings.TrimSpace(parentProjectID)
	if parent == "" || parent == "null" {
		return objectids.ProjectID{}, false
	}
	id, err := objectids.ParseProjectID(parent)
	if err != nil || !id.Valid() {
		return objectids.ProjectID{}, true
	}
	if id == projectID {
		return objectids.ProjectID{}, false
	}
	return id, true
}

// Trusted reports whether one of activeRevisions (the revisions this project
// trusts for a FOREIGN skill, not revoked) is the revision of its current
// instructions. The caller asks only for a skill Foreign reported as foreign.
func Trusted(instructions string, activeRevisions []string) bool {
	revision := Revision(instructions)
	for _, trusted := range activeRevisions {
		if trusted == revision {
			return true
		}
	}
	return false
}

// PublisherTrusted reports whether publisherProjectID is one of the projects an
// administrator trusts as a publisher of skill text. An unknown publisher (zero,
// a malformed lineage) is never trusted.
func PublisherTrusted(publisherProjectID objectids.ProjectID, trustedPublishers map[objectids.ProjectID]struct{}) bool {
	if !publisherProjectID.Valid() {
		return false
	}
	_, ok := trustedPublishers[publisherProjectID]
	return ok
}
