package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// oneObjectStore answers every Get with one body; nothing else is called.
type oneObjectStore struct {
	storage.ObjectStore
	body string
}

func (s oneObjectStore) Get(context.Context, storage.ObjectRef, *storage.ByteRange) (io.ReadCloser, storage.ObjectInfo, error) {
	return io.NopCloser(strings.NewReader(s.body)), storage.ObjectInfo{Size: int64(len(s.body))}, nil
}

// With no object store the boot says once that excerpts are off and the
// reader stays unset; with one, the reader is installed and nothing is
// logged.
func TestSetExportStepContentSaysWhenExcerptsAreOff(t *testing.T) {
	var out bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&out, nil))
	setExportStepContent(nil, logger)
	if !strings.Contains(out.String(), "excerpt content level sends no excerpt") {
		t.Fatalf("no warning: %q", out.String())
	}
	out.Reset()
	setExportStepContent(oneObjectStore{body: "stored"}, logger)
	if out.Len() != 0 {
		t.Fatalf("a store was not installed quietly: %q", out.String())
	}
	got, err := exportStepContent.Get(context.Background(), "3/runs/r/s/outputs")
	if err != nil || string(got) != "stored" {
		t.Fatalf("the installed reader answered %q, %v", got, err)
	}
}
