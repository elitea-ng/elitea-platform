package guidswitch

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

const (
	keyUUID1 = "0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01"
	keyUUID2 = "9c2f3b44-1d52-4f3b-8d0e-6a8f2c5b7e02"
)

func base64Free(n int64) string {
	if n == 0 {
		return "0"
	}
	var out []byte
	for ; n > 0; n /= 10 {
		out = append([]byte{byte('0' + n%10)}, out...)
	}
	return string(out)
}

func TestPermissionTrimmingKeyForms(t *testing.T) {
	resolve := fakeResolver(map[string]string{
		KindAgentVersion + ":7:3": guidOne,
		KindToolkit + ":7:5":      guidTwo,
	})
	for _, tc := range []struct{ name, in, want string }{
		{"toolkit", "3/5", guidOne + "/" + guidTwo},
		{"tool keeps its name", "3/5/search files", guidOne + "/" + guidTwo + "/search files"},
		{"converted stays", keyUUID1 + "/" + keyUUID2, keyUUID1 + "/" + keyUUID2},
		{"converted tool stays", keyUUID1 + "/" + keyUUID2 + "/name", keyUUID1 + "/" + keyUUID2 + "/name"},
		{"egress of the platform", "platform:example.test", "platform:example.test"},
		{"egress of the project", "project:example.test", "project:example.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := rewritePermissionTrimmingKey(tc.in, 7, true, resolve)
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name, in string
		project  bool
		is       error
	}{
		{"a form nobody writes", "a/b/c", true, ErrShape},
		{"a single number", "3", true, ErrShape},
		{"a toolkit that is gone", "3/9", true, ErrNoObject},
		{"no project in the row", "3/5", false, ErrNoObject},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := rewritePermissionTrimmingKey(tc.in, 7, tc.project, resolve); !errors.Is(err, tc.is) {
				t.Fatalf("got %v, want %v", err, tc.is)
			}
		})
	}
}

func TestWorkspaceSegmentAndDebugKeys(t *testing.T) {
	digest := strings.Repeat("ab", 32)
	good := "t/" + keyUUID1 + "/seg/" + digest + ".seg"
	if got, err := rewriteWorkspaceSegmentKey(good, nil); err != nil || got != good {
		t.Fatalf("a segment key stays: %q, %v", got, err)
	}
	for _, bad := range []string{"t/12/seg/" + digest + ".seg", "t/" + keyUUID1 + "/seg/short.seg", "x/" + keyUUID1, ""} {
		if _, err := rewriteWorkspaceSegmentKey(bad, nil); !errors.Is(err, ErrShape) {
			t.Fatalf("%q: got %v, want a shape refusal", bad, err)
		}
	}
	debug := checkedKey(debugArtifactKey)
	if got, err := debug(strings.Repeat("0f", 16)+".json", nil); err != nil || got == "" {
		t.Fatalf("debug key: %q, %v", got, err)
	}
	if _, err := debug("12/other.json", nil); !errors.Is(err, ErrShape) {
		t.Fatalf("a debug key with a path is refused: %v", err)
	}
}

func TestProjectPrefixedKey(t *testing.T) {
	resolve := fakeResolver(map[string]string{KindProject + ":4:4": guidOne})
	if got, err := rewriteProjectPrefixedKey("4/runs/r/s/in", resolve); err != nil || got != guidOne+"/runs/r/s/in" {
		t.Fatalf("got %q, %v", got, err)
	}
	if got, err := rewriteProjectPrefixedKey(keyUUID1+"/runs/r", resolve); err != nil || got != keyUUID1+"/runs/r" {
		t.Fatalf("a converted key stays: %q, %v", got, err)
	}
	if _, err := rewriteProjectPrefixedKey("9/runs/r", resolve); !errors.Is(err, ErrNoObject) {
		t.Fatalf("a project that is gone: %v", err)
	}
	if _, err := rewriteProjectPrefixedKey("name/runs/r", resolve); !errors.Is(err, ErrShape) {
		t.Fatalf("a first part that is neither: %v", err)
	}
}

func encodedDoc(doc string) string { return base64.StdEncoding.EncodeToString([]byte(doc)) }

func rewriteEncoded(t *testing.T, text string) (string, error) {
	t.Helper()
	outer, err := ParsePath("$.start.llm_settings")
	if err != nil {
		t.Fatal(err)
	}
	inner, err := ParsePath("$.model_project_id")
	if err != nil {
		t.Fatal(err)
	}
	w := &rewriter{path: outer, inner: &inner, onDelete: OnSetEmpty, where: "test", resolve: lookupFrom(map[int64]string{1: guidOne})}
	out, _, err := w.rewrite([]byte(`{"start":{"llm_settings":"` + text + `","other":1}}`))
	return string(out), err
}

func TestEncodedBase64JSON(t *testing.T) {
	got, err := rewriteEncoded(t, encodedDoc(`{"model_project_id":1,"temperature":0.5}`))
	if err != nil {
		t.Fatal(err)
	}
	want := encodedDoc(`{"model_project_id":"` + guidOne + `","temperature":0.5}`)
	if !strings.Contains(got, want) {
		t.Fatalf("the encoded document holds the GUID: %s", got)
	}
	// Nothing to change: the text stays byte for byte.
	same := encodedDoc(`{"model_project_id":"` + guidOne + `",  "temperature": 0.50}`)
	if got, err = rewriteEncoded(t, same); err != nil || !strings.Contains(got, same) {
		t.Fatalf("an unchanged text stays as it was: %s, %v", got, err)
	}
	if got, err = rewriteEncoded(t, ""); err != nil || !strings.Contains(got, `"llm_settings":""`) {
		t.Fatalf("an empty text stays: %s, %v", got, err)
	}
	for name, bad := range map[string]string{"not base64": "%%%not base64", "not JSON": encodedDoc("plain text"), "two values": encodedDoc(`{} {}`)} {
		if _, err := rewriteEncoded(t, bad); !errors.Is(err, ErrShape) {
			t.Fatalf("%s: got %v, want a shape refusal", name, err)
		}
	}
}

func TestValidEncoding(t *testing.T) {
	ok := Entry{Decision: "moves", Path: "$.a", Encoded: EncodedBase64JSON, Inner: "$.b"}
	if err := validEncoding(ok); err != nil {
		t.Fatal(err)
	}
	for name, e := range map[string]Entry{
		"no inner":     {Decision: "moves", Path: "$.a", Encoded: EncodedBase64JSON},
		"inner alone":  {Decision: "moves", Path: "$.a", Inner: "$.b"},
		"unknown form": {Decision: "moves", Path: "$.a", Encoded: "rot13", Inner: "$.b"},
		"no path":      {Decision: "moves", Encoded: EncodedBase64JSON, Inner: "$.b"},
		"bad inner":    {Decision: "moves", Path: "$.a", Encoded: EncodedBase64JSON, Inner: "b"},
		"not a mover":  {Decision: "keeps", Path: "$.a", Encoded: EncodedBase64JSON, Inner: "$.b"},
	} {
		if err := validEncoding(e); err == nil {
			t.Errorf("%s: want a refusal", name)
		}
	}
}

func TestEquivalentCheckNames(t *testing.T) {
	def := "CHECK ((n > 0))"
	converted := Signature{"constraint s.t.chk_n": "c n", "checkdef s.t.chk_n": def, "constraint s.t.keep": "c m", "checkdef s.t.keep": "CHECK ((m > 1))"}
	fresh := Signature{"constraint s.t.t_n_check": "c n", "checkdef s.t.t_n_check": def, "constraint s.t.keep": "c m", "checkdef s.t.keep": "CHECK ((m > 1))"}
	c, f := withoutEquivalentCheckNames(converted, fresh)
	if len(c) != 1 || len(f) != 1 {
		t.Fatalf("a name-only difference is equal: %v / %v", c, f)
	}
	fresh["checkdef s.t.t_n_check"] = "CHECK ((n > 5))"
	c, f = withoutEquivalentCheckNames(converted, fresh)
	if _, there := c["constraint s.t.chk_n"]; !there {
		t.Fatalf("a check with another definition stays a difference: %v / %v", c, f)
	}
}

// The dry run of the live check answers every number with its own GUID: a
// document whose keys are ids (eval_runs.snapshot) must not collide on one.
func TestLiveDryRunKeepsKeysApart(t *testing.T) {
	path, err := ParsePath("$.dimensions.~")
	if err != nil {
		t.Fatal(err)
	}
	w := &rewriter{path: path, onDelete: OnRemoveElement, where: "test",
		resolve: func(n int64) (string, bool, error) { return liveDummyGUID(n), true, nil }}
	if _, _, err := w.rewrite([]byte(`{"dimensions":{"11":{},"12":{},"13":{}}}`)); err != nil {
		t.Fatalf("three ids as keys: %v", err)
	}
}
