package guidswitch

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The text keys that hold ids in a form of their own. Each rewriter reads the
// forms the code writes and stops (ErrShape) on any other: a key that nobody
// can read is never left as it is.

var (
	hexDigest64 = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// code_debug_artifacts.object_key: 16 or more random bytes in hex and ".json".
	debugArtifactKey = regexp.MustCompile(`^[0-9a-f]{16,128}\.json$`)
)

// checkedKey is the rewriter of a key that holds no number: the key stays, and a
// key that does not have the form the code writes stops the switch.
func checkedKey(form *regexp.Regexp) TextRewriter {
	return func(old string, _ Resolver) (string, error) {
		if form.MatchString(old) {
			return old, nil
		}
		return "", fmt.Errorf("%w: a key that is not of the form %s", ErrShape, form)
	}
}

// rewriteWorkspaceSegmentKey is the rewriter of the key of a workspace segment:
// t/<conversation uuid>/seg/<sha256>.seg (workspacestore.ObjectKey). The
// conversation uuid is the id the chat keeps, so the key holds no number.
func rewriteWorkspaceSegmentKey(old string, _ Resolver) (string, error) {
	parts := strings.Split(old, "/")
	if len(parts) == 4 && parts[0] == "t" && uuidText.MatchString(parts[1]) && parts[2] == "seg" &&
		strings.HasSuffix(parts[3], ".seg") && hexDigest64.MatchString(strings.TrimSuffix(parts[3], ".seg")) {
		return old, nil
	}
	return "", fmt.Errorf("%w: a workspace segment key that is not t/<uuid>/seg/<sha256>.seg", ErrShape)
}

// rewriteProjectPrefixedKey is the rewriter of an object key that starts with
// the project: "<project>/runs/<run>/<step>/<side>" (runevidence.ContentKey).
// The number becomes the GUID of the project, as the object is renamed to it.
func rewriteProjectPrefixedKey(old string, resolve Resolver) (string, error) {
	head, rest, ok := strings.Cut(old, "/")
	if !ok || rest == "" {
		return "", fmt.Errorf("%w: a key with no project in front", ErrShape)
	}
	switch {
	case uuidText.MatchString(head):
		return old, nil
	case digitsText.MatchString(head):
		number, err := strconv.ParseInt(head, 10, 64)
		if err != nil {
			return "", fmt.Errorf("%w: a project number that is too long", ErrShape)
		}
		guid, found, err := resolve(KindProject, number, number)
		if err != nil {
			return "", err
		}
		if !found {
			return "", fmt.Errorf("%w: project %d", ErrNoObject, number)
		}
		return guid + "/" + rest, nil
	}
	return "", fmt.Errorf("%w: a key whose first part is neither a project number nor a GUID", ErrShape)
}

// rewritePermissionTrimmingKey rewrites item_key of the two permission-trimming
// tables (repos/permission_trimming.go). The row says nothing of its form, so the
// form is read from the key:
//
//	toolkit        "<version>/<toolkit>"                 the numbers become GUIDs
//	tool           "<version>/<toolkit>/<tool name>"     the same, the name stays
//	credential_grant "<binding uuid>/<toolkit>/<reference uuid>"  as the evidence key
//	egress_host    "platform:<host>" or "project:<host>" holds no id
//
// A version and a toolkit are read in the project of the row. A key that has
// the GUIDs already stays. Any other form stops the switch.
func rewritePermissionTrimmingKey(old string, project int64, hasProject bool, resolve Resolver) (string, error) {
	if rest, found := strings.CutPrefix(old, "platform:"); found && rest != "" {
		return old, nil
	}
	if rest, found := strings.CutPrefix(old, "project:"); found && rest != "" {
		return old, nil
	}
	parts := strings.SplitN(old, "/", 3)
	if len(parts) >= 2 && uuidText.MatchString(parts[0]) && uuidText.MatchString(parts[1]) {
		return old, nil
	}
	if len(parts) == 3 && uuidText.MatchString(parts[0]) && uuidText.MatchString(parts[2]) {
		return rewriteCredentialUseKey(old, project, hasProject, resolve)
	}
	if len(parts) < 2 || !digitsText.MatchString(parts[0]) || !digitsText.MatchString(parts[1]) {
		return "", fmt.Errorf("%w: a permission trimming key that is none of the forms the report writes", ErrShape)
	}
	if !hasProject {
		return "", fmt.Errorf("%w: the key names a version and a toolkit and the row has no project", ErrNoObject)
	}
	version, err1 := strconv.ParseInt(parts[0], 10, 64)
	toolkit, err2 := strconv.ParseInt(parts[1], 10, 64)
	if err1 != nil || err2 != nil {
		return "", fmt.Errorf("%w: a number that is too long", ErrShape)
	}
	versionGUID, found, err := resolve(KindAgentVersion, project, version)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("%w: version %d of project %d", ErrNoObject, version, project)
	}
	toolkitGUID, found, err := resolve(KindToolkit, project, toolkit)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("%w: toolkit %d of project %d", ErrNoObject, toolkit, project)
	}
	out := versionGUID + "/" + toolkitGUID
	if len(parts) == 3 {
		out += "/" + parts[2]
	}
	return out, nil
}
