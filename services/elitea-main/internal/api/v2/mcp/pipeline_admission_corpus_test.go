package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
)

// The corpus libs/proto/contracts/pipeline-admission-corpus-v1 is read here and
// by the Worker's admission test (pipeline_admission_corpus_tests.rs). A shape
// that the Worker refuses and the validator admits, or the other way round,
// fails one of the two.

type admissionVerdict struct {
	Verdict string `json:"verdict"`
}

func admissionCorpus(t *testing.T) (string, map[string]admissionVerdict) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test file")
	}
	dir := filepath.Join(filepath.Dir(file), "../../../../../../libs/proto/contracts/pipeline-admission-corpus-v1")
	raw, err := os.ReadFile(filepath.Join(dir, "verdicts.json"))
	if err != nil {
		t.Fatalf("read the corpus verdicts: %v", err)
	}
	var verdicts struct {
		Cases map[string]admissionVerdict `json:"cases"`
	}
	if err := json.Unmarshal(raw, &verdicts); err != nil {
		t.Fatalf("decode the corpus verdicts: %v", err)
	}
	return dir, verdicts.Cases
}

func TestAdmissionCorpusFilesAndVerdictsMatch(t *testing.T) {
	dir, cases := admissionCorpus(t)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, entry := range entries {
		if name, ok := strings.CutSuffix(entry.Name(), ".yaml"); ok {
			files = append(files, name)
		}
	}
	var listed []string
	for name, verdict := range cases {
		listed = append(listed, name)
		if verdict.Verdict != "admit" && verdict.Verdict != "refuse" {
			t.Errorf("case %s: verdict %q is neither admit nor refuse", name, verdict.Verdict)
		}
	}
	sort.Strings(files)
	sort.Strings(listed)
	if strings.Join(files, ",") != strings.Join(listed, ",") {
		t.Fatalf("corpus files %v differ from the verdicts %v", files, listed)
	}
}

func TestValidatorAgreesWithWorkerAdmissionOnTheCorpus(t *testing.T) {
	dir, cases := admissionCorpus(t)
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(dir, name+".yaml"))
			if err != nil {
				t.Fatal(err)
			}
			yaml := string(raw)
			report := ValidatePipelineYAML(context.Background(), nil, objectids.ProjectIDFromTestNumber(7), nil, nil, name, "chat", yaml)
			refused := !report.OK
			if want.Verdict == "admit" {
				if err := pipelinelimits.CheckDefinition(yaml); err != nil {
					t.Fatalf("the Worker admits this shape and pipelinelimits.CheckDefinition refuses it: %v", err)
				}
			}
			if refused != (want.Verdict == "refuse") {
				t.Fatalf("the Worker's verdict is %s; validator ok=%v errors=%+v",
					want.Verdict, report.OK, report.Errors)
			}
		})
	}
}
