package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const plaintextTestToken = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"

// stubPlaintextSchemas describes one configuration type and one toolkit type.
type stubPlaintextSchemas struct{}

func (stubPlaintextSchemas) configurationProperties(configType string) (map[string]any, bool) {
	if configType != "github" {
		return nil, false
	}
	return map[string]any{
		"base_url": map[string]any{"type": "string"},
		"token":    map[string]any{"type": "string", "format": "password"},
		"password": map[string]any{"type": "string", "format": "password"},
	}, true
}

func (stubPlaintextSchemas) toolkitProperties(toolkitType string) (map[string]any, bool) {
	if toolkitType != "kubernetes" {
		return nil, false
	}
	return map[string]any{
		"url":   map[string]any{"type": "string"},
		"token": map[string]any{"type": "string", "secret": true},
	}, true
}

func reasonsByField(findings []plaintextFinding) map[string]string {
	out := map[string]string{}
	for _, finding := range findings {
		out[finding.Field] = finding.Reason
	}
	return out
}

func TestPlaintextReportFindsDeclaredAndUndeclaredCredentials(t *testing.T) {
	data := map[string]any{
		"base_url":  "https://api.github.com",
		"token":     plaintextTestToken,
		"api_token": plaintextTestToken,
		"notes":     "not a secret",
	}
	findings := classifyPlaintextRow(objectids.ProjectIDFromTestNumber(7), plaintextTableConfiguration, plaintextRowID("3"), "github", data, stubPlaintextSchemas{})
	got := reasonsByField(findings)
	if got["token"] != reasonSecretNotSealed || got["api_token"] != reasonUndeclaredCredential || len(got) != 2 {
		t.Fatalf("findings = %v, want token sealable and api_token undeclared", got)
	}
	for _, finding := range findings {
		if finding.ProjectID != objectids.ProjectIDFromTestNumber(7) || finding.RowID != "3" || finding.Type != "github" {
			t.Fatalf("finding %+v does not name its row", finding)
		}
	}
}

// Review: a row with two plaintext secret fields lists both (the dry run
// once reused one identifier, so the sealer refused the row as unreadable).
func TestPlaintextReportFindsEverySecretFieldOfARow(t *testing.T) {
	data := map[string]any{"token": plaintextTestToken, "password": "hunter2-not-a-real-one"}
	got := reasonsByField(classifyPlaintextRow(objectids.ProjectIDFromTestNumber(1), plaintextTableConfiguration, plaintextRowID("4"), "github", data, stubPlaintextSchemas{}))
	if got["token"] != reasonSecretNotSealed || got["password"] != reasonSecretNotSealed || len(got) != 2 {
		t.Fatalf("findings = %v, want token and password sealable", got)
	}
}

// Review: a declared field that is not marked secret but holds a credential
// under a credential name is reported (not sealed: the run reads it as a
// value), so the report does not call such a row clean.
func TestPlaintextReportListsADeclaredCredentialThatIsNotSecret(t *testing.T) {
	data := map[string]any{"url": "https://k8s.example", "api_key": plaintextTestToken}
	schemas := declaredKeySchemas{}
	got := reasonsByField(classifyPlaintextRow(objectids.ProjectIDFromTestNumber(1), plaintextTableToolkit, plaintextRowID("5"), "kubernetes", data, schemas))
	if got["api_key"] != reasonDeclaredNotSecret || len(got) != 1 {
		t.Fatalf("findings = %v, want api_key declared_credential_not_secret", got)
	}
	if _, mutations, err := sealPlaintextRow(plaintextTableToolkit, "kubernetes", data, schemas, dryPlaintextSecretIDs()); err != nil || len(mutations) != 0 {
		t.Fatalf("seal mutations = %v err = %v, want none", mutations, err)
	}
}

type declaredKeySchemas struct{ stubPlaintextSchemas }

func (declaredKeySchemas) toolkitProperties(string) (map[string]any, bool) {
	return map[string]any{"url": map[string]any{"type": "string"}, "api_key": map[string]any{"type": "string"}}, true
}

func TestPlaintextReportSkipsReferences(t *testing.T) {
	data := map[string]any{"token": "{{secret.0123456789abcdef0123456789abcdef}}"}
	if findings := classifyPlaintextRow(objectids.ProjectIDFromTestNumber(1), plaintextTableConfiguration, plaintextRowID("1"), "github", data, stubPlaintextSchemas{}); len(findings) != 0 {
		t.Fatalf("a sealed row reported %v", findings)
	}
}

func TestPlaintextReportOnlySealsToolkitSecretFields(t *testing.T) {
	data := map[string]any{"url": "https://k8s.example", "token": plaintextTestToken}
	got := reasonsByField(classifyPlaintextRow(objectids.ProjectIDFromTestNumber(1), plaintextTableToolkit, plaintextRowID("9"), "kubernetes", data, stubPlaintextSchemas{}))
	if got["token"] != reasonSecretNotSealed || len(got) != 1 {
		t.Fatalf("findings = %v, want only token", got)
	}
}

func TestPlaintextReportMarksAnUnknownType(t *testing.T) {
	data := map[string]any{"token": plaintextTestToken, "region": "eu"}
	got := reasonsByField(classifyPlaintextRow(objectids.ProjectIDFromTestNumber(1), plaintextTableToolkit, plaintextRowID("2"), "retired_type", data, stubPlaintextSchemas{}))
	if got["token"] != reasonUnknownType || len(got) != 1 {
		t.Fatalf("findings = %v, want token unknown_type", got)
	}
}

func TestPlaintextSealIsIdempotent(t *testing.T) {
	data := map[string]any{"url": "https://k8s.example", "token": plaintextTestToken}
	id := func() (string, error) { return "0123456789abcdef0123456789abcdef", nil }
	sealed, mutations, err := sealPlaintextRow(plaintextTableToolkit, "kubernetes", data, stubPlaintextSchemas{}, id)
	if err != nil || len(mutations) != 1 || mutations[0].Value != plaintextTestToken {
		t.Fatalf("first seal: mutations=%v err=%v", mutations, err)
	}
	if sealed["token"] != "{{secret.0123456789abcdef0123456789abcdef}}" || sealed["url"] != "https://k8s.example" {
		t.Fatalf("sealed row = %v", sealed)
	}
	_, again, err := sealPlaintextRow(plaintextTableToolkit, "kubernetes", sealed, stubPlaintextSchemas{}, id)
	if err != nil || len(again) != 0 {
		t.Fatalf("second seal: mutations=%v err=%v, want none", again, err)
	}
}

func TestPlaintextSealLeavesAnUnknownTypeAlone(t *testing.T) {
	data := map[string]any{"token": plaintextTestToken}
	sealed, mutations, err := sealPlaintextRow(plaintextTableConfiguration, "retired", data, stubPlaintextSchemas{}, newPlaintextSecretID)
	if err != nil || len(mutations) != 0 || sealed["token"] != plaintextTestToken {
		t.Fatalf("unknown type sealed: %v %v %v", sealed, mutations, err)
	}
}

func TestPlaintextOutputNeverPrintsAValue(t *testing.T) {
	data := map[string]any{"token": plaintextTestToken, "api_token": plaintextTestToken}
	findings := classifyPlaintextRow(objectids.ProjectIDFromTestNumber(1), plaintextTableConfiguration, plaintextRowID("1"), "github", data, stubPlaintextSchemas{})
	for _, asJSON := range []bool{false, true} {
		var out bytes.Buffer
		printPlaintextFindings(&out, findings, asJSON)
		if strings.Contains(out.String(), plaintextTestToken) || !strings.Contains(out.String(), "api_token") {
			t.Fatalf("json=%v output = %q", asJSON, out.String())
		}
	}
}

func TestPlaintextCommandRefusesBadArguments(t *testing.T) {
	lookup := func(string) (string, bool) { return "", false }
	for _, args := range [][]string{nil, {"delete"}, {"report", "--apply"}, {"report", "--project", "-1"}, {"report"}} {
		var stdout, stderr bytes.Buffer
		if code := runPlaintextCredentials(context.Background(), args, lookup, &stdout, &stderr); code != 2 {
			t.Fatalf("args %v: exit %d, want 2 (%s)", args, code, stderr.String())
		}
	}
}

func TestPlaintextSecretIDHasTheVaultShape(t *testing.T) {
	id, err := newPlaintextSecretID()
	if err != nil || len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
		t.Fatalf("id %q err %v", id, err)
	}
}

func TestPinnedPlaintextSchemasDescribeABuiltInSecretField(t *testing.T) {
	schemas, err := loadPinnedPlaintextSchemas()
	if err != nil {
		t.Fatal(err)
	}
	data := map[string]any{"token": plaintextTestToken}
	got := reasonsByField(classifyPlaintextRow(objectids.ProjectIDFromTestNumber(1), plaintextTableToolkit, plaintextRowID("1"), "kubernetes", data, schemas))
	if got["token"] != reasonSecretNotSealed {
		t.Fatalf("kubernetes token = %v, want secret_field_not_sealed", got)
	}
}
