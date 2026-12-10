package main

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultrotation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

func TestParseVaultArgs(t *testing.T) {
	cases := []struct {
		args []string
		ok   bool
		want vaultRequest
	}{
		{[]string{"status"}, true, vaultRequest{sub: "status"}},
		{[]string{"status", "--json"}, true, vaultRequest{sub: "status", json: true}},
		{[]string{"rotate"}, true, vaultRequest{sub: "rotate", batch: 100}},
		{[]string{"rotate", "--rekey-projects", "--batch", "5"}, true, vaultRequest{sub: "rotate", rekey: true, batch: 5}},
		{nil, false, vaultRequest{}},
		{[]string{"rewrap"}, false, vaultRequest{}},
		{[]string{"status", "--rekey-projects"}, false, vaultRequest{}},
		{[]string{"rotate", "--batch", "0"}, false, vaultRequest{}},
		{[]string{"rotate", "--batch", "1001"}, false, vaultRequest{}},
		{[]string{"rotate", "extra"}, false, vaultRequest{}},
	}
	for _, c := range cases {
		var stderr bytes.Buffer
		got, ok := parseVaultArgs(c.args, &stderr)
		if ok != c.ok || got != c.want {
			t.Errorf("parseVaultArgs(%q) = %+v, %t; want %+v, %t", c.args, got, ok, c.want, c.ok)
		}
	}
}

func TestRunVaultRefusesUsageBeforeReadingAnything(t *testing.T) {
	lookup := func(string) (string, bool) {
		t.Fatal("a usage error must not read the environment")
		return "", false
	}
	var stdout, stderr bytes.Buffer
	if code := runVault(context.Background(), []string{"nope"}, lookup, &stdout, &stderr); code != 64 {
		t.Fatalf("exit = %d; want 64", code)
	}
	if !strings.Contains(stderr.String(), "usage:") {
		t.Fatalf("stderr = %q; want the usage", stderr.String())
	}
}

func TestRunVaultNeedsAKeyRing(t *testing.T) {
	lookup := func(string) (string, bool) { return "", false }
	var stdout, stderr bytes.Buffer
	if code := runVault(context.Background(), []string{"status"}, lookup, &stdout, &stderr); code != 1 {
		t.Fatalf("exit = %d; want 1", code)
	}
	if !strings.Contains(stderr.String(), "no vault key ring") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestVaultKeyIDSummary(t *testing.T) {
	ring := vaultsealtest.Keys("b", map[string][]byte{
		vaultkey.LegacyKeyID: vaultsealtest.Raw(1), "b": vaultsealtest.Raw(2), "old": vaultsealtest.Raw(3),
	})
	counts := []vaultrotation.Count{
		{Store: vaultrotation.ProjectKeysStore, KeyID: "b", Rows: 4},
		{Store: "mcp_oauth_tokens", KeyID: vaultkey.LegacyKeyID, Rows: 2},
		{Store: "mcp_oauth_tokens", KeyID: "gone", Rows: 1},
		{Store: "mcp_oauth_clients", KeyID: "also-gone", Rows: 1},
		{Store: "mcp_oauth_clients", KeyID: "zz-gone", Rows: 1},
	}
	summary := vaultKeyIDSummary(ring, counts)
	tail := []string{summary[len(summary)-3].KeyID, summary[len(summary)-2].KeyID, summary[len(summary)-1].KeyID}
	if !slices.Equal(tail, []string{"also-gone", "gone", "zz-gone"}) {
		t.Errorf("key ids outside the ring come in the order %v; want them sorted after the ring's", tail)
	}
	byKid := map[string]vaultKeyID{}
	for _, s := range vaultKeyIDSummary(ring, counts) {
		byKid[s.KeyID] = s
	}
	want := map[string]vaultKeyID{
		vaultkey.LegacyKeyID: {KeyID: vaultkey.LegacyKeyID, InRing: true, Rows: 2},
		"b":                  {KeyID: "b", InRing: true, Active: true, Rows: 4},
		"old":                {KeyID: "old", InRing: true, Removable: true},
		"gone":               {KeyID: "gone", Rows: 1},
		"also-gone":          {KeyID: "also-gone", Rows: 1},
		"zz-gone":            {KeyID: "zz-gone", Rows: 1},
	}
	if len(byKid) != len(want) {
		t.Fatalf("summary = %+v", byKid)
	}
	for kid, w := range want {
		if byKid[kid] != w {
			t.Errorf("%s = %+v; want %+v", kid, byKid[kid], w)
		}
	}
}

// rotate --json speaks the same snake_case as status --json.
func TestVaultRotateJSONIsSnakeCase(t *testing.T) {
	out, err := json.Marshal(vaultrotation.Result{ActiveKeyID: "b", Stores: []vaultrotation.StoreResult{{Store: "s", Changed: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"active_key_id":"b","stores":[{"store":"s","examined":0,"changed":1,"failed":0}]}`
	if string(out) != want {
		t.Fatalf("rotate --json = %s; want %s", out, want)
	}
}
