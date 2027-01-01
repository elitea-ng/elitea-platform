package objcrypt

import "fmt"

// DataClass is the kind of content of an object. It is in the envelope and is
// authenticated, so an object of one class does not open as another. The
// numbers are part of the format: never change or reuse one.
type DataClass uint16

// The classes that are encrypted.
const (
	// ClassArtifacts is user artifacts. Wikis and graphs are stored on the same
	// path and have the same class.
	ClassArtifacts DataClass = 1
	// ClassAttachments is chat attachments and generated files.
	ClassAttachments DataClass = 2
	// ClassIndexResults is index result artifacts.
	ClassIndexResults DataClass = 3
	// ClassCodeDebug is code-debug snapshots.
	ClassCodeDebug DataClass = 4
	// ClassSkillFiles is the files of skill packages.
	ClassSkillFiles DataClass = 5
	// ClassWorkspaceSegments is the workspace segments of a cloud handoff.
	ClassWorkspaceSegments DataClass = 6
	// ClassRunEvidence is the stored inputs and outputs of run steps.
	ClassRunEvidence DataClass = 7
	// ClassCodeFrames is the request and response frames of code execution.
	ClassCodeFrames DataClass = 8
	// ClassCodeWorkspaces is code workspaces and compiled snapshots.
	ClassCodeWorkspaces DataClass = 9
	// The numbers 10 to 12 are reserved (ReservedClasses): other changes take
	// them. Do not use them here.
	//
	// ClassProjectBackups is the archives of project backups (issue 3920). The
	// class is reserved with its row; the archives are not yet written through
	// this envelope, because an archive can carry its own passphrase seal.
	ClassProjectBackups DataClass = 13
	// ClassOther is content that no rule classifies. It is encrypted, so a new
	// kind of content is protected until somebody decides otherwise.
	ClassOther DataClass = 0xffff
)

var classNames = map[DataClass]string{
	ClassArtifacts:         "artifacts",
	ClassAttachments:       "attachments",
	ClassIndexResults:      "index_results",
	ClassCodeDebug:         "code_debug",
	ClassSkillFiles:        "skill_files",
	ClassWorkspaceSegments: "workspace_segments",
	ClassRunEvidence:       "run_evidence",
	ClassCodeFrames:        "code_frames",
	ClassCodeWorkspaces:    "code_workspaces",
	ClassProjectBackups:    "project_backups",
	ClassOther:             "other",
}

// The numbers 10 to 12 are reserved for other changes. They are in no list of
// classes, so a writer refuses them (ErrInvalidClass). Never reuse one.
const (
	reservedClassFirst DataClass = 10
	reservedClassLast  DataClass = 12
)

// Reserved reports a number that other changes took (10 to 12). It is not a
// class of this package and Valid is false for it.
func (c DataClass) Reserved() bool { return c >= reservedClassFirst && c <= reservedClassLast }

// Valid reports a class of the list above.
func (c DataClass) Valid() bool { return classNames[c] != "" }

// String is the stable name of the class, for metrics and database rows.
func (c DataClass) String() string {
	if name := classNames[c]; name != "" {
		return name
	}
	return fmt.Sprintf("class_%d", uint16(c))
}
