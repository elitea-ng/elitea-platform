package skillpublish

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// IssueValidationTokenForTest mints the token publish_skill_validate issued for
// a version with no package files and no settings.
func (h *Handler) IssueValidationTokenForTest(versionID, name, description, instructions string) string {
	return h.issueValidationToken(versionID, contentHash(name, description, instructions, contentPin(repos.SkillVersionContent{})))
}

// IssueOldFormTokenForTest mints a token as the release before the content pin
// did: the hash covers the name, the description and the instructions only.
func (h *Handler) IssueOldFormTokenForTest(versionID, name, description, instructions string) string {
	payload, _ := json.Marshal(map[string]string{"name": name, "description": description, "instructions": instructions})
	sum := sha256.Sum256(payload)
	return h.issueValidationToken(versionID, hex.EncodeToString(sum[:]))
}
