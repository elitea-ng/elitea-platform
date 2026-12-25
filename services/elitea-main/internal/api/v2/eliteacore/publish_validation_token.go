package eliteacore

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/keys"
)

/* ── the approval token ───────────────────────────────────────────────────── */

// The publish route accepts a `validation_token` in place of running the
// pre-publish quality check again. The token used to be checked for its SHAPE
// alone — sixteen or more lowercase hexadecimal characters — and nothing else:
// it was never recorded when it was issued, never bound to a version, and
// never looked up. Any hexadecimal string a caller typed satisfied the check,
// so the gate that decides what may reach the catalogue could be skipped on any
// version by anyone who could reach the route (issue 855).
//
// The token is now a GRANT rather than a shape. It carries its own expiry and a
// fingerprint of the version the check judged, and it is signed with a secret
// only this process holds:
//
//	token = <expiry:16 hex><content fingerprint:64 hex><signature:64 hex>[<kid tag:8 hex>]
//
// The whole token stays lowercase hexadecimal, which is what every client that
// stores it between the check and the publish already assumes.
//
// The signature covers the version id as well as the two carried fields, so a
// token issued for one version is refused on another, and a token nobody issued
// has no signature that can be reproduced. The fingerprint is re-read from the
// version at publish time: an agent edited after it passed the check is
// refused, because the check that passed no longer describes what would be
// published. This is the rule the skill publish path already applies
// (internal/api/v2/skillpublish/handler.go).
//
// The key is the publish_validation purpose of the key registry
// (internal/keys, issue 2972), which every replica shares, so a check
// answered by one replica can be spent on another (issue 1989). The kid tag
// (keys.KeyIDTag of the signing kid) lets the purpose rotate: a token verifies
// under the kid it names while that kid is inside its overlap window. A token
// of the 144-character form names no kid and verifies under the fallback kid
// only; the fallback kid still signs in that form, so a replica of the
// previous release verifies it during a rolling update. Only a keys-file kid
// adds the tag. Without any key (a development process) the purpose is
// random per process, and a restart is answered with the same "check it
// again" refusal a tampered token gets. A package-level purpose rather than a
// per-handler one keeps a token valid across every handler this process
// builds.
var publishValidationPurpose atomic.Pointer[keys.Purpose]

func init() { publishValidationPurpose.Store(keys.Ephemeral(keys.PublishValidation)) }

// publishValidationLabel is the consumer label, the one the key was always
// derived under.
const publishValidationLabel = "elitea/publish-validation-token/v1"

// SetPublishValidationKeys installs the deployment's publish_validation
// purpose. An unconfigured purpose keeps the per-process key.
func SetPublishValidationKeys(purpose *keys.Purpose) {
	if purpose.Configured() {
		publishValidationPurpose.Store(purpose)
	}
}

// publishValidationTokenTTL is how long a passing check stays spendable. It is
// long enough for an author to read the findings the dialog shows them and
// short enough that a token copied out of a browser session is not a standing
// permission to publish.
const publishValidationTokenTTL = 30 * time.Minute

const (
	publishTokenExpiryChars    = 16 // uint64 seconds since the epoch
	publishTokenHashChars      = 64 // sha256, hex
	publishTokenSignatureChars = 64 // hmac-sha256, hex
	// publishLegacyTokenLen is the form before kids: no tag.
	publishLegacyTokenLen     = publishTokenExpiryChars + publishTokenHashChars + publishTokenSignatureChars
	publishValidationTokenLen = publishLegacyTokenLen + keys.KeyIDTagChars
)

// publishTokenVerdict is why a token was refused, so the publish route can say
// which of the four things went wrong instead of answering every one of them
// with the same sentence.
type publishTokenVerdict int

const (
	publishTokenValid publishTokenVerdict = iota
	// publishTokenMalformed: not a token this platform ever mints.
	publishTokenMalformed
	// publishTokenExpired: minted here, but too long ago.
	publishTokenExpired
	// publishTokenForged: the signature does not verify — nobody issued this
	// token, or it was issued for a different version.
	publishTokenForged
	// publishTokenStale: issued for this version, but the version changed
	// after the check passed.
	publishTokenStale
)

// publishTokenRefusal is the message each verdict is refused with. The publish
// dialog shows it to the author, so each one names the thing they can do about
// it.
func publishTokenRefusal(verdict publishTokenVerdict) string {
	switch verdict {
	case publishTokenMalformed:
		return "The validation token is not a token this platform issued. Run the pre-publish check for this version and publish with the token it returns."
	case publishTokenExpired:
		return "The validation token has expired. Run the pre-publish check for this version again."
	case publishTokenForged:
		return "The validation token was not issued for this version. Run the pre-publish check for this version and publish with the token it returns."
	case publishTokenStale:
		return "The agent changed after the validation token was issued. Run the pre-publish check again."
	default:
		return ""
	}
}

// publishRunMetaKeys are the keys of application_versions.meta that change how
// the agent runs, so they are part of the fingerprint: the internal tool list
// (internal_tools, which also carries Smart Tools Selection), the step limit,
// the run caps, the output contract, lazy_tools_mode and the variables. Display
// keys (icon_meta, origin and publish bookkeeping) are left out so editing an
// icon does not stale a token.
var publishRunMetaKeys = []string{
	"internal_tools", "step_limit", "run_caps", "output_contract", "lazy_tools_mode", "variables",
}

// publishFingerprintVersion is the first element of the hashed payload. A
// payload of a different shape hashes differently, so a token issued before the
// attachments were hashed goes stale instead of verifying.
const publishFingerprintVersion = "publish-fingerprint/3"

// publishTokenContentHash fingerprints everything the check reads, as
// runPublishValidation reads it:
//
//   - the version row (name, instructions, welcome message, agent type,
//     conversation starters, llm_settings) and the run-affecting meta keys;
//   - the application row (name, description), the tag names and the
//     application variables (name and value: the secret scan reads them);
//   - the skills the validation scans (entity type agent): skill id, pinned
//     version and the text of that version, since the text is what is scanned;
//   - the tool and toolkit mappings with their settings and selected tools
//     (every entity type: the publish clones every mapping);
//   - each sub-agent reachable through the tool mappings, as deep as the
//     validation walks (five levels): the edge, its application row, and the
//     fields the validation judges (name, agent type, instructions,
//     llm_settings) and its skills. A pipeline sub-agent is recorded by id
//     only: the validation skips it, so its contents do not stale a token.
//
// Everything is read in a fixed order, so the same agent always hashes the
// same. A change to any of it invalidates a token issued before the change.
//
// It returns the empty string when any of it cannot be read, which no token
// can match: a token for a version that has since disappeared is refused rather
// than accepted by default.
func (h *Handler) publishTokenContentHash(ctx context.Context, schema string, versionID objectids.ApplicationVersionID) string {
	parts := []string{publishFingerprintVersion}
	row, ok := h.publishVersionFingerprint(ctx, schema, versionID, true)
	if !ok {
		return ""
	}
	parts = append(parts, row...)

	tools, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT mapping.entity_type, mapping.tool_id, COALESCE(mapping.selected_tools::text, 'null'),
		       COALESCE(tool.type, ''), COALESCE(tool.settings::text, '{}')
		FROM %[1]s.entity_tool_mapping AS mapping
		LEFT JOIN %[1]s.elitea_tools AS tool ON tool.id = mapping.tool_id
		WHERE mapping.entity_version_id = $1
		ORDER BY mapping.entity_type, mapping.tool_id, COALESCE(mapping.selected_tools::text, 'null')`, schema), versionID)
	if err != nil {
		return ""
	}
	for tools.Next() {
		var entityType, selected, toolType, settings string
		var toolID objectids.ToolkitID
		if tools.Scan(&entityType, &toolID, &selected, &toolType, &settings) != nil {
			tools.Close()
			return ""
		}
		parts = append(parts, fmt.Sprintf("tool:%s:%s:%s:%s:%s", entityType, toolID, toolType, selected, settings))
	}
	tools.Close()
	if tools.Err() != nil {
		return ""
	}

	// Sub-agents, walked per path like the validation: a version reached at a
	// shallower depth than before is walked again with its remaining depth.
	walked := map[string]bool{}
	var walk func(parent objectids.ApplicationVersionID, depth int) bool
	walk = func(parent objectids.ApplicationVersionID, depth int) bool {
		if depth > 5 {
			return true
		}
		refs, err := listApplicationToolReferences(ctx, h.pool, schema, parent)
		if err != nil {
			return false
		}
		sort.Slice(refs, func(i, j int) bool {
			if c := refs[i].VersionID.Compare(refs[j].VersionID); c != 0 {
				return c < 0
			}
			return refs[i].ApplicationID.Compare(refs[j].ApplicationID) < 0
		})
		for _, ref := range refs {
			parts = append(parts, fmt.Sprintf("edge:%s>%s:%s", parent, ref.VersionID, ref.ApplicationID))
			key := fmt.Sprintf("%s@%d", ref.VersionID, depth)
			if walked[key] {
				continue
			}
			walked[key] = true
			var agentType string
			if h.pool.QueryRow(ctx, fmt.Sprintf(`SELECT COALESCE(agent_type, '') FROM %s.application_versions WHERE id = $1`, schema), ref.VersionID).Scan(&agentType) != nil {
				return false
			}
			if agentType == "pipeline" {
				continue
			}
			row, ok := h.publishVersionFingerprint(ctx, schema, ref.VersionID, false)
			if !ok {
				return false
			}
			parts = append(parts, "subagent:"+ref.VersionID.String()+":"+ref.ApplicationID.String())
			parts = append(parts, row...)
			if !walk(ref.VersionID, depth+1) {
				return false
			}
		}
		return true
	}
	if !walk(versionID, 0) {
		return ""
	}

	// A JSON array rather than a map: the order is the order written here, so
	// no field can move into another field's place without changing the hash.
	payload, _ := json.Marshal(parts) // []string always marshals
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// publishVersionFingerprint reads what the validation judges of one version.
// root adds what only the agent being published is judged on: the welcome
// message, starters, run-affecting meta, tags and variables.
func (h *Handler) publishVersionFingerprint(ctx context.Context, schema string, versionID objectids.ApplicationVersionID, root bool) ([]string, bool) {
	var appName, appDescription, name, instructions, welcome, agentType, starters, llmSettings, meta string
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT COALESCE(app.name, ''), COALESCE(app.description, ''),
		       COALESCE(version.name, ''), COALESCE(version.instructions, ''), COALESCE(version.welcome_message, ''),
		       COALESCE(version.agent_type, ''), COALESCE(version.conversation_starters::text, '[]'),
		       COALESCE(version.llm_settings::text, '{}'), COALESCE(version.meta::text, '{}')
		FROM %[1]s.application_versions AS version
		LEFT JOIN %[1]s.applications AS app ON app.id = version.application_id
		WHERE version.id = $1`, schema), versionID).
		Scan(&appName, &appDescription, &name, &instructions, &welcome, &agentType, &starters, &llmSettings, &meta); err != nil {
		return nil, false
	}
	row := []string{appName, appDescription, name, instructions, agentType, llmSettings}
	if root {
		row = append(row, welcome, starters)
		var all map[string]any
		_ = json.Unmarshal([]byte(meta), &all) // jsonb column; malformed means no keys
		picked := map[string]any{}
		for _, key := range publishRunMetaKeys {
			if v, present := all[key]; present {
				picked[key] = v
			}
		}
		encoded, _ := json.Marshal(picked) // map keys marshal sorted
		row = append(row, string(encoded))

		for _, query := range []struct{ label, sql string }{
			{"tag", `SELECT t.name FROM %[1]s.application_version_tag_association a
				JOIN %[1]s.tags t ON t.id = a.tag_id WHERE a.version_id = $1 ORDER BY t.name`},
			{"variable", `SELECT name || '=' || COALESCE(value, '') FROM %[1]s.application_variables
				WHERE application_version_id = $1 ORDER BY name, COALESCE(value, '')`},
		} {
			values, ok := h.fingerprintStrings(ctx, fmt.Sprintf(query.sql, schema), versionID)
			if !ok {
				return nil, false
			}
			for _, value := range values {
				row = append(row, query.label+":"+value)
			}
		}
	}
	skills, ok := h.fingerprintStrings(ctx, fmt.Sprintf(`
		SELECT mapping.skill_id::text || ':' || COALESCE(mapping.skill_version_id::text, '') || ':' ||
		       COALESCE(skill.name, '') || ':' || COALESCE(version.instructions, '')
		FROM %[1]s.entity_skill_mapping AS mapping
		LEFT JOIN %[1]s.skills AS skill ON skill.id = mapping.skill_id
		LEFT JOIN %[1]s.skill_versions AS version ON version.id = mapping.skill_version_id
		WHERE mapping.entity_version_id = $1 AND mapping.entity_type = 'agent'
		ORDER BY mapping.skill_id, mapping.skill_version_id`, schema), versionID)
	if !ok {
		return nil, false
	}
	for _, skill := range skills {
		row = append(row, "skill:"+skill)
	}
	return row, true
}

// fingerprintStrings runs a one-column text query for the fingerprint.
func (h *Handler) fingerprintStrings(ctx context.Context, query string, versionID objectids.ApplicationVersionID) ([]string, bool) {
	rows, err := h.pool.Query(ctx, query, versionID)
	if err != nil {
		return nil, false
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var value string
		if rows.Scan(&value) != nil {
			return nil, false
		}
		out = append(out, value)
	}
	return out, rows.Err() == nil
}

func publishValidationSignature(key []byte, versionID, expiryHex, contentHash string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(versionID + ":" + expiryHex + ":" + contentHash))
	return hex.EncodeToString(mac.Sum(nil))
}

// issuePublishValidationToken mints the grant a passing check hands out.
func issuePublishValidationToken(versionID objectids.ApplicationVersionID, contentHash string, expiresAt time.Time) string {
	purpose := publishValidationPurpose.Load()
	expiryHex := fmt.Sprintf("%016x", uint64(expiresAt.Unix())) //nolint:gosec // a unix second is never negative here
	signature := publishValidationSignature(purpose.Key(publishValidationLabel), versionID.String(), expiryHex, contentHash)
	return expiryHex + contentHash + signature + purpose.ActiveKeyIDTag()
}

// verifyPublishValidationToken says whether a token may stand in for the check
// on this version, and why not when it may not.
func verifyPublishValidationToken(token string, versionID objectids.ApplicationVersionID, contentHash string, now time.Time) publishTokenVerdict {
	if (len(token) != publishValidationTokenLen && len(token) != publishLegacyTokenLen) || !isLowerHex(token) {
		return publishTokenMalformed
	}
	expiryHex := token[:publishTokenExpiryChars]
	carriedHash := token[publishTokenExpiryChars : publishTokenExpiryChars+publishTokenHashChars]
	signature := token[publishTokenExpiryChars+publishTokenHashChars : publishLegacyTokenLen]
	tag := token[publishLegacyTokenLen:]

	expiry, err := strconv.ParseUint(expiryHex, 16, 64)
	if err != nil {
		return publishTokenMalformed
	}

	// The signature is checked BEFORE the expiry is believed and before the
	// carried fingerprint is compared: both fields are the caller's bytes until
	// this passes, and refusing an unsigned token as "expired" or as "the agent
	// changed" would tell a forger which part of their guess to change.
	signed := false
	for _, key := range publishValidationPurpose.Load().VerificationKeysByTag(tag, publishValidationLabel) {
		if hmac.Equal([]byte(signature), []byte(publishValidationSignature(key, versionID.String(), expiryHex, carriedHash))) {
			signed = true
		}
	}
	if !signed {
		return publishTokenForged
	}
	if expiry > math.MaxInt64 || now.Unix() > int64(expiry) {
		return publishTokenExpired
	}
	if contentHash == "" || !hmac.Equal([]byte(carriedHash), []byte(contentHash)) {
		return publishTokenStale
	}
	return publishTokenValid
}

func isLowerHex(s string) bool {
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
