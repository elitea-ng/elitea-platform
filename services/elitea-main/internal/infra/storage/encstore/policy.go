package encstore

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objcrypt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// Treatment says what the encrypting store does with the objects of a logical
// bucket or a platform scope (ADR-0063 decision 7).
type Treatment int

const (
	// Encrypt is the zero value, so a name that is on no list is encrypted: a new
	// kind of content is protected until somebody decides otherwise.
	Encrypt Treatment = iota
	// Public content is served without a login by design (icons, avatars, brand
	// assets). It is not encrypted.
	Public
	// Cache content can be rebuilt and holds nothing private. It is not encrypted.
	Cache
	// Deferred content is private and will be encrypted by a later story (the
	// row says which). Until then it is stored as before, and it is on this list
	// so that nobody mistakes it for public.
	Deferred
)

func (t Treatment) String() string {
	switch t {
	case Encrypt:
		return "encrypt"
	case Public:
		return "public"
	case Cache:
		return "cache"
	case Deferred:
		return "deferred"
	}
	return "unknown"
}

// rule is the treatment of one name, with the data class that an encrypted
// object of it is written with.
type rule struct {
	treatment Treatment
	class     objcrypt.DataClass
	// note says why, or which story encrypts it.
	note string
}

// projectRules are the logical buckets that the code of this repository names
// at project scope. A bucket with another name is a bucket of a person, and it
// is encrypted as artifacts. TestEveryBucketInTheCodeIsOnTheList reads the code
// and fails for a name that is not here.
var projectRules = map[string]rule{
	// Private content that is encrypted now.
	"chat-attachments": {Encrypt, objcrypt.ClassAttachments, "chat attachments and generated files"},
	"code-debug":       {Encrypt, objcrypt.ClassCodeDebug, "code-debug snapshots"},
	"reports":          {Encrypt, objcrypt.ClassArtifacts, "system bucket of every project"},
	"tasks":            {Encrypt, objcrypt.ClassArtifacts, "system bucket of every project"},
	"wiki-artifacts":   {Encrypt, objcrypt.ClassArtifacts, "wikis, on the artifact path"},
	"graphs":           {Encrypt, objcrypt.ClassArtifacts, "Inventory graphs, on the artifact path"},
	"project-backups":  {Encrypt, objcrypt.ClassProjectBackups, "archives of project backups"},

	// Public by design: served to <img> without a token.
	"icons":       {Public, 0, "icons"},
	"avatars":     {Public, 0, "social avatars"},
	"agent-media": {Public, 0, "agent avatar media"},

	// Private, encrypted by a later story.
	"skill-files":     {Deferred, 0, "skill package files (story 17, #4530)"},
	"index-artifacts": {Deferred, 0, "index results; no producer is wired (ADR-0063 class 3)"},

	// Not content.
	"elitea-system": {Cache, 0, "readiness probe: no content"},
}

// platformRules are the scopes under "p/platform/b/<name>". Each of them that
// holds private content names its project in the first part of the key.
var platformRules = map[string]rule{
	"branding":              {Public, 0, "brand assets and packages"},
	"key-shreds":            {Public, 0, "the record of a destroyed project key: GUID and time, no content"},
	"run-evidence":          {Deferred, 0, "run evidence (story 6, #4521)"},
	"code-platform-private": {Deferred, 0, "code frames, sealed under a deployment key now (story 18, #4528)"},
	// The scope mixes a cache that can be rebuilt (sandbox packages) with private
	// content (code workspaces, compiled snapshots), under one prefix.
	"sandbox-dependencies": {Deferred, 0, "sandbox packages are a cache; code workspaces and compiled snapshots are private (story 17, #4530)"},
	"upgrade-probe":        {Cache, 0, "the probe of elitea-migrate"},
}

// workspaceBucketPrefix: the hidden workspace bucket and its suffixed forms.
const workspaceBucketPrefix = storage.WorkspaceBucketName

// Rules lists the project buckets and the platform scopes that are not
// encrypted by default, with their treatment and the reason. For tests, docs
// and the table of storage users.
func Rules() (project, platform map[string]Treatment) {
	project, platform = map[string]Treatment{}, map[string]Treatment{}
	for name, r := range projectRules {
		project[name] = r.treatment
	}
	project[workspaceBucketPrefix] = Deferred
	for name, r := range platformRules {
		platform[name] = r.treatment
	}
	return project, platform
}

// ClassTable lists, one line per name and sorted, the treatment of every project
// bucket and platform scope and the data class that an encrypted object of it is
// written with. The class is part of what is authenticated in every stored
// object: changing a line below changes which files can be read.
// TestTheBucketClassTableIsPinned compares it with a golden file.
func ClassTable() []string {
	var lines []string
	add := func(scope, name string, r rule) {
		class := "-"
		if r.treatment == Encrypt {
			class = r.class.String() + "=" + strconv.Itoa(int(r.class))
		}
		lines = append(lines, scope+" "+name+" "+r.treatment.String()+" "+class)
	}
	for name, r := range projectRules {
		add("project", name, r)
	}
	for name, r := range platformRules {
		add("platform", name, r)
	}
	lines = append(lines,
		"project "+workspaceBucketPrefix+"* deferred -",
		"project (any other bucket) encrypt "+objcrypt.ClassArtifacts.String()+"="+strconv.Itoa(int(objcrypt.ClassArtifacts)),
		"platform (any other scope) encrypt "+objcrypt.ClassOther.String()+"="+strconv.Itoa(int(objcrypt.ClassOther)))
	slices.Sort(lines)
	return lines
}

// PlatformOnlyBucket reports a project bucket name that the platform keeps for
// its own content and that is not encrypted by name: public, cache or deferred.
// A bucket of a person must not take such a name, because its files would not
// be encrypted (the artifact routes refuse the name for a new bucket).
func PlatformOnlyBucket(name string) bool {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), workspaceBucketPrefix) {
		return true
	}
	r, ok := projectRules[name]
	return ok && r.treatment != Encrypt
}

// ReservedBucketPrefix is the prefix of the hidden workspace bucket and of its
// suffixed forms: a name that starts with it is reserved.
const ReservedBucketPrefix = workspaceBucketPrefix

// ReservedBucketNames lists the project bucket names that the platform keeps for
// its own content and that the encryption leaves plain (PlatformOnlyBucket), without
// the workspace prefix. A bucket of a person under one of them keeps plain files.
func ReservedBucketNames() []string {
	var names []string
	for name, r := range projectRules {
		if r.treatment != Encrypt {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// decision is what the store does with one object reference.
type decision struct {
	treatment Treatment
	class     objcrypt.DataClass
	// bucket is the logical bucket or the platform scope.
	bucket string
	// project is the project that the object belongs to. It comes from the
	// reference the caller built for the project it authorised, or, in a
	// platform scope, from the first part of the key. It is never read from the
	// object itself. err is set when an object that has to be encrypted names
	// none.
	project objectids.ProjectID
	err     error
}

// errNoProject: an object that is to be encrypted does not name its project.
var errNoProject = errors.New("encstore: the object does not name a project that can own a key")

// classify decides the treatment of ref.
func classify(ref storage.ObjectRef) decision {
	bucket, key := ref.Bucket(), ref.Key()
	if bucket == "" {
		// A project reference named from its project: "b/<bucket>/o/<key>".
		if rest, ok := strings.CutPrefix(key, "b/"); ok {
			if name, tail, found := strings.Cut(rest, "/o/"); found && name != "" {
				bucket, key = name, tail
			}
		}
	}
	if ref.ProjectID() == storage.PlatformScopeID {
		return classifyPlatform(bucket, key)
	}
	d := decision{bucket: bucket}
	if r, ok := projectRules[bucket]; ok {
		d.treatment, d.class = r.treatment, r.class
	} else if strings.HasPrefix(bucket, workspaceBucketPrefix) {
		d.treatment = Deferred
	}
	if d.treatment != Encrypt {
		return d
	}
	if d.class == 0 {
		d.class = objcrypt.ClassArtifacts
	}
	project, err := objectids.ParseProjectID(ref.ProjectID())
	if err != nil || !project.Valid() || bucket == "" {
		d.err = errNoProject
		return d
	}
	d.project = project
	return d
}

func classifyPlatform(scope, key string) decision {
	d := decision{bucket: scope}
	if r, ok := platformRules[scope]; ok {
		d.treatment = r.treatment
		return d
	}
	// An unknown scope is encrypted. Its project is the first part of the key,
	// as in every platform scope that holds private content.
	d.class = objcrypt.ClassOther
	first, _, _ := strings.Cut(key, "/")
	project, err := objectids.ParseProjectID(first)
	if err != nil || !project.Valid() {
		d.err = errNoProject
		return d
	}
	d.project = project
	return d
}
