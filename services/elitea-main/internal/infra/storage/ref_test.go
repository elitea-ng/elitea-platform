package storage

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

const (
	validProjectID = "0b9f6f0e-6a55-4d0e-9d53-3c1a6f0f4b12"
	validBucket    = "my-bucket"
	validKey       = "a/b/c.txt"
)

func TestNewObjectRefRejectsInvalidKeys(t *testing.T) {
	cases := map[string]string{
		"dot-dot segment leading":  "../x",
		"dot-dot segment interior": "a/../b",
		"leading slash":            "/a",
		"double slash":             "a//b",
		"trailing slash":           "a/",
		"empty key":                "",
		"1025 byte key":            strings.Repeat("a", 1025),
		"embedded NUL":             "a\x00b",
		"embedded DEL":             "a\x7fb",
		"invalid UTF-8":            "a\xffb",
	}
	for name, key := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := NewObjectRef(validProjectID, validBucket, key); !errors.Is(err, ErrInvalidKey) {
				t.Fatalf("NewObjectRef(%q, %q, %q) = _, %v; want ErrInvalidKey", validProjectID, validBucket, key, err)
			}
		})
	}
}

func TestNewObjectRefRejectsInvalidProjectIDs(t *testing.T) {
	cases := map[string]string{
		"a number":     "123",
		"zero":         "0",
		"leading zero": "01",
		"negative":     "-1",
		"decimal":      "1.2",
		"empty":        "",
		"nil GUID":     "00000000-0000-0000-0000-000000000000",
		"upper case":   "0B9F6F0E-6A55-4D0E-9D53-3C1A6F0F4B11",
		"no dashes":    "0b9f6f0e6a554d0e9d533c1a6f0f4b11",
		"braced":       "{0b9f6f0e-6a55-4d0e-9d53-3c1a6f0f4b11}",
		"trailing":     "0b9f6f0e-6a55-4d0e-9d53-3c1a6f0f4b11/",
	}
	for name, projectID := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := NewObjectRef(projectID, validBucket, validKey); !errors.Is(err, ErrInvalidKey) {
				t.Fatalf("NewObjectRef(%q, ...) = _, %v; want ErrInvalidKey", projectID, err)
			}
			if _, err := NewBucketRef(projectID, validBucket); !errors.Is(err, ErrInvalidKey) {
				t.Fatalf("NewBucketRef(%q, ...) = _, %v; want ErrInvalidKey", projectID, err)
			}
		})
	}
}

func TestNewObjectRefRejectsInvalidBucketNames(t *testing.T) {
	cases := map[string]string{
		"uppercase":     "A",
		"leading digit": "1abc",
		"too short":     "a",
		"underscore":    "a_b",
		"64 character":  strings.Repeat("a", 64),
	}
	for name, bucket := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := NewObjectRef(validProjectID, bucket, validKey); !errors.Is(err, ErrInvalidKey) {
				t.Fatalf("NewObjectRef(..., %q, ...) = _, %v; want ErrInvalidKey", bucket, err)
			}
			if _, err := NewBucketRef(validProjectID, bucket); !errors.Is(err, ErrInvalidKey) {
				t.Fatalf("NewBucketRef(..., %q) = _, %v; want ErrInvalidKey", bucket, err)
			}
		})
	}
}

func TestNewObjectRefAcceptsValidInputs(t *testing.T) {
	ref, err := NewObjectRef(validProjectID, validBucket, validKey)
	if err != nil {
		t.Fatalf("NewObjectRef(%q, %q, %q) returned %v, want nil", validProjectID, validBucket, validKey, err)
	}
	if ref.ProjectID() != validProjectID || ref.Bucket() != validBucket || ref.Key() != validKey {
		t.Fatalf("NewObjectRef round-trip mismatch: got (%q, %q, %q)", ref.ProjectID(), ref.Bucket(), ref.Key())
	}

	bucketRef, err := NewBucketRef(validProjectID, validBucket)
	if err != nil {
		t.Fatalf("NewBucketRef(%q, %q) returned %v, want nil", validProjectID, validBucket, err)
	}
	if bucketRef.Key() != "" {
		t.Fatalf("NewBucketRef Key() = %q, want empty", bucketRef.Key())
	}
}

func TestValidateKeyPrefix(t *testing.T) {
	accept := []string{"", "folder/", "a/b/"}
	for _, p := range accept {
		t.Run("accept_"+p, func(t *testing.T) {
			if err := ValidateKeyPrefix(p); err != nil {
				t.Fatalf("ValidateKeyPrefix(%q) = %v, want nil", p, err)
			}
		})
	}

	reject := []string{"../", "/a", "a//b"}
	for _, p := range reject {
		t.Run("reject_"+p, func(t *testing.T) {
			if err := ValidateKeyPrefix(p); !errors.Is(err, ErrInvalidKey) {
				t.Fatalf("ValidateKeyPrefix(%q) = %v, want ErrInvalidKey", p, err)
			}
		})
	}
}

func TestObjectRefStorageKey(t *testing.T) {
	ref, err := NewObjectRef("00000000-0000-0000-0000-000000000042", "reports", "quarter/q1.csv")
	if err != nil {
		t.Fatalf("NewObjectRef: %v", err)
	}

	if got, want := ref.StorageKey(""), "p/00000000-0000-0000-0000-000000000042/b/reports/o/quarter/q1.csv"; got != want {
		t.Fatalf("StorageKey(\"\") = %q, want %q", got, want)
	}
	if got, want := ref.StorageKey("elitea-artifacts"), "elitea-artifacts/p/00000000-0000-0000-0000-000000000042/b/reports/o/quarter/q1.csv"; got != want {
		t.Fatalf("StorageKey(prefix) = %q, want %q", got, want)
	}
	if got, want := ref.BucketPrefix(""), "p/00000000-0000-0000-0000-000000000042/b/reports/o/"; got != want {
		t.Fatalf("BucketPrefix(\"\") = %q, want %q", got, want)
	}
	if got, want := ref.BucketPrefix("elitea-artifacts"), "elitea-artifacts/p/00000000-0000-0000-0000-000000000042/b/reports/o/"; got != want {
		t.Fatalf("BucketPrefix(prefix) = %q, want %q", got, want)
	}
	if got, want := ref.StorageKey(""), ref.BucketPrefix("")+ref.Key(); got != want {
		t.Fatalf("StorageKey(\"\") = %q, want BucketPrefix()+Key() = %q", got, want)
	}
}

func TestNewPlatformObjectRef(t *testing.T) {
	ref, err := NewPlatformObjectRef("branding", "logo-full/abc.svg")
	if err != nil {
		t.Fatalf("NewPlatformObjectRef: %v", err)
	}
	if ref.ProjectID() != PlatformScopeID || ref.Bucket() != "branding" || ref.Key() != "logo-full/abc.svg" {
		t.Fatalf("ref = %+v", ref)
	}
	if got := ref.StorageKey(""); got != "p/platform/b/branding/o/logo-full/abc.svg" {
		t.Fatalf("StorageKey = %q", got)
	}
	// The platform scope can never be a project id, and the key rules still apply.
	if _, err := NewObjectRef(PlatformScopeID, "branding", "x"); err == nil {
		t.Fatal("NewObjectRef accepted the platform scope as a project id")
	}
	if _, err := NewPlatformObjectRef("branding", "../escape"); err == nil {
		t.Fatal("NewPlatformObjectRef accepted a .. segment")
	}
	if _, err := NewPlatformObjectRef("Bad Bucket", "k"); err == nil {
		t.Fatal("NewPlatformObjectRef accepted an invalid bucket")
	}
}

func TestTheNameWithAGUIDDiffersOnlyInTheProject(t *testing.T) {
	guid := uuid.MustParse("0b9f6f0e-6a55-4d0e-9d53-3c1a6f0f4b11")
	ref, err := NewObjectRef(validProjectID, validBucket, validKey)
	if err != nil {
		t.Fatal(err)
	}
	for prefix, want := range map[string]string{
		"":    "p/" + guid.String() + "/b/my-bucket/o/a/b/c.txt",
		"env": "env/p/" + guid.String() + "/b/my-bucket/o/a/b/c.txt",
	} {
		if got := ref.WithProjectGUID(guid).StorageKey(prefix); got != want {
			t.Errorf("name with the GUID = %q, want %q", got, want)
		}
		if got := ref.InProject().StorageKey(prefix); got != ref.StorageKey(prefix) {
			t.Errorf("InProject changed the name to %q", got)
		}
		project, err := NewProjectRef(validProjectID)
		if err != nil {
			t.Fatal(err)
		}
		if name, ok := strings.CutPrefix(ref.StorageKey(prefix), project.BucketPrefix(prefix)); !ok || project.Named(name) != ref.InProject() {
			t.Errorf("a listing of the project does not lead back to the object: %q", name)
		}
	}
	if _, err := NewProjectRef(PlatformScopeID); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("NewProjectRef(platform) = %v", err)
	}
}

func TestRefsAcceptAProjectGUID(t *testing.T) {
	const guid = "0b9f6f0e-6a55-4d0e-9d53-3c1a6f0f4b11"
	obj, err := NewObjectRef(guid, validBucket, validKey)
	if err != nil {
		t.Fatalf("NewObjectRef(GUID): %v", err)
	}
	if got, want := obj.StorageKey("env"), "env/p/"+guid+"/b/my-bucket/o/a/b/c.txt"; got != want {
		t.Fatalf("StorageKey = %q, want %q", got, want)
	}
	if _, err := NewBucketRef(guid, validBucket); err != nil {
		t.Fatalf("NewBucketRef(GUID): %v", err)
	}
	project, err := NewProjectRef(guid)
	if err != nil {
		t.Fatalf("NewProjectRef(GUID): %v", err)
	}
	name, ok := strings.CutPrefix(obj.StorageKey(""), project.BucketPrefix(""))
	if !ok || project.Named(name) != obj.InProject() {
		t.Fatalf("a listing of the project does not lead back to the object: %q", name)
	}
}

// The number a project had before the switch is accepted by the upgrade
// functions only; they refuse a GUID, as the other functions refuse a number.
func TestPreSwitchRefsAcceptTheProjectNumberOnly(t *testing.T) {
	obj, err := NewPreSwitchObjectRef("42", "reports", "q1.csv")
	if err != nil {
		t.Fatalf("NewPreSwitchObjectRef: %v", err)
	}
	if got, want := obj.StorageKey(""), "p/42/b/reports/o/q1.csv"; got != want {
		t.Fatalf("StorageKey = %q, want %q", got, want)
	}
	project, err := NewPreSwitchProjectRef("42")
	if err != nil {
		t.Fatalf("NewPreSwitchProjectRef: %v", err)
	}
	if name, ok := strings.CutPrefix(obj.StorageKey(""), project.BucketPrefix("")); !ok || project.Named(name) != obj.InProject() {
		t.Fatalf("a listing of the project does not lead back to the object: %q", name)
	}
	for name, bad := range map[string]string{
		"a GUID":     validProjectID,
		"zero":       "0",
		"leading 0":  "01",
		"empty":      "",
		"negative":   "-1",
		"the scope":  PlatformScopeID,
		"upper case": "0B9F6F0E-6A55-4D0E-9D53-3C1A6F0F4B11",
	} {
		if _, err := NewPreSwitchObjectRef(bad, validBucket, validKey); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("%s: NewPreSwitchObjectRef(%q) = %v, want ErrInvalidKey", name, bad, err)
		}
		if _, err := NewPreSwitchProjectRef(bad); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("%s: NewPreSwitchProjectRef(%q) = %v, want ErrInvalidKey", name, bad, err)
		}
	}
	if _, err := NewPreSwitchObjectRef("42", "Bad Bucket", validKey); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("a bad bucket = %v", err)
	}
	if _, err := NewPreSwitchObjectRef("42", validBucket, "../escape"); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("a bad key = %v", err)
	}
}
