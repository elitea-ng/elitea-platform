package storage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// R9: Main's fan-out Code child bound is the shared contract's max_children
// (libs/proto/contracts/pipeline-fanout-child-families-v1.json), which the
// Worker (MAX_FANOUT_CHILDREN) and the Web editor (MAP_MAX_ITEMS) assert too.
func TestTheFanoutChildBoundIsTheContractBound(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(file), "../../../../../libs/proto/contracts/pipeline-fanout-child-families-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var contract struct {
		MaxChildren int `json:"max_children"`
	}
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	if contract.MaxChildren != maxFanoutChildren {
		t.Fatalf("contract max_children %d, Main %d", contract.MaxChildren, maxFanoutChildren)
	}
}

func TestFanoutCodeChildThreadAdmits1024BytesAndRefuses1025(t *testing.T) {
	atLimit := "m1:" + strings.Repeat("a", 1024-3)
	overLimit := "m1:" + strings.Repeat("a", 1025-3)
	if !FanoutCodeChildThread("map_item", atLimit, "root") {
		t.Fatal("1024-byte fanout child thread refused")
	}
	if FanoutCodeChildThread("map_item", overLimit, "root") {
		t.Fatal("1025-byte fanout child thread admitted")
	}
}
