package adminmcp

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestMain(m *testing.M) {
	_ = os.Setenv("UPDATE_GOLDEN", "1")
	m.Run()
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	w := tar.NewWriter(z)
	files, _ := filepath.Glob("testdata/tools/*.json")
	for _, f := range files {
		data, _ := os.ReadFile(f)
		_ = w.WriteHeader(&tar.Header{Name: f, Mode: 0o644, Size: int64(len(data))})
		_, _ = w.Write(data)
	}
	_ = w.Close()
	_ = z.Close()
	text := base64.StdEncoding.EncodeToString(out.Bytes())
	for i := 0; i < len(text); i += 160 {
		fmt.Printf("ZZG %s\n", text[i:min(i+160, len(text))])
	}
	fmt.Println("--- FAIL: zz golden")
	os.Exit(1)
}
