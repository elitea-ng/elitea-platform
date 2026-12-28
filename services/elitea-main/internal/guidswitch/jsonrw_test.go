package guidswitch

import (
	"errors"
	"testing"
)

func lookupFrom(m map[int64]string) resolver {
	return func(n int64) (string, bool, error) { g, ok := m[n]; return g, ok, nil }
}

const (
	guidOne = "00000000-0000-4000-8000-000000000001"
	guidTwo = "00000000-0000-4000-8000-000000000002"
)

func rewriteWith(t *testing.T, path, onDelete, doc string) (string, error) {
	t.Helper()
	parsed, err := ParsePath(path)
	if err != nil {
		t.Fatal(err)
	}
	w := &rewriter{path: parsed, onDelete: onDelete, where: "test", resolve: lookupFrom(map[int64]string{1: guidOne, 2: guidTwo})}
	out, _, err := w.rewrite([]byte(doc))
	return string(out), err
}

func TestRewriteForms(t *testing.T) {
	for _, tc := range []struct {
		name, path, on, doc, want string
	}{
		{"one key", "$.project_id", OnSetEmpty, `{"project_id": 1, "other": 1}`, `{"other":1,"project_id":"` + guidOne + `"}`},
		{"a string of digits", "$.project_id", OnSetEmpty, `{"project_id": "2"}`, `{"project_id":"` + guidTwo + `"}`},
		{"a GUID stays", "$.project_id", OnNone, `{"project_id": "` + guidOne + `"}`, `{"project_id": "` + guidOne + `"}`},
		{"deep keys", "$..toolkit_id", OnSetEmpty, `{"a": {"toolkit_id": 1}, "b": [{"c": {"toolkit_id": 2}}]}`, `{"a":{"toolkit_id":"` + guidOne + `"},"b":[{"c":{"toolkit_id":"` + guidTwo + `"}}]}`},
		{"every element", "$[*].id", OnSetEmpty, `[{"id": 1}, {"id": 2}]`, `[{"id":"` + guidOne + `"},{"id":"` + guidTwo + `"}]`},
		{"a list of ids", "$.ids", OnRemoveElement, `{"ids": [1, 99, 2]}`, `{"ids":["` + guidOne + `","` + guidTwo + `"]}`},
		{"no object, set empty", "$.project_id", OnSetEmpty, `{"project_id": 99}`, `{"project_id":null}`},
		{"the value of a key row", "$ (key = k)", OnRemoveElement, `[1, 99, 2]`, `["` + guidOne + `","` + guidTwo + `"]`},
		{"only the principals of one kind", "$.principals[*kind=user].id", OnSetEmpty, `{"scope":"restricted","principals":[{"kind":"user","id":1},{"kind":"group","id":2},{"kind":"email","id":"a@b.c"}]}`, `{"principals":[{"id":"` + guidOne + `","kind":"user"},{"id":2,"kind":"group"},{"id":"a@b.c","kind":"email"}],"scope":"restricted"}`},
		{"the creator of every schedule", "$.m.*.s.*.by", OnSetEmpty, `{"m":{"a":{"s":{"-1":{"by":1},"2":{"by":99}}},"b":{},"c":null}}`, `{"m":{"a":{"s":{"-1":{"by":"` + guidOne + `"},"2":{"by":null}}},"b":{},"c":null}}`},
		{"keys that are ids", "$.m.*.s.~", OnRemoveElement, `{"m":{"a":{"s":{"-1":{"by":1},"2":{"n":2},"99":{}}},"b":{"s":null}}}`, `{"m":{"a":{"s":{"-1":{"by":1},"` + guidTwo + `":{"n":2}}},"b":{"s":null}}}`},
		{"a null stays", "$.project_id", OnNone, `{"project_id": null}`, `{"project_id": null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := rewriteWith(t, tc.path, tc.on, tc.doc)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestAnEmptyTextNamesNoObject(t *testing.T) {
	w, err := rewriteWith(t, "$.project_id", OnSetEmpty, `{"project_id": ""}`)
	if err != nil || w != `{"project_id":null}` {
		t.Fatalf("set-empty: %s, %v", w, err)
	}
	if _, err := rewriteWith(t, "$.project_id", OnNone, `{"project_id": ""}`); !errors.Is(err, ErrShape) {
		t.Fatalf("none: %v, want ErrShape", err)
	}
}

func TestRewriteStopsAtNumbersItCannotPlace(t *testing.T) {
	if _, err := rewriteWith(t, "$.project_id", OnNone, `{"project_id": 99}`); !errors.Is(err, ErrNumberLeft) {
		t.Fatalf("a number without an object and on_deleted none: %v, want ErrNumberLeft", err)
	}
	for _, doc := range []string{`{"project_id": "abc"}`, `{"project_id": 1.5}`, `{"project_id": {"x": 1}}`, `{"project_id": true}`} {
		if _, err := rewriteWith(t, "$.project_id", OnSetEmpty, doc); !errors.Is(err, ErrShape) {
			t.Errorf("%s: %v, want ErrShape", doc, err)
		}
	}
}

func TestParsePath(t *testing.T) {
	for _, ok := range []string{"$.a", "$..a", "$[*]", "$[*].params.project_id", "$.agent..model_project_id", "$ (key = support_agent_id)", "$.rosters[*]", "$.a.*.b", "$.a.*.b.~"} {
		p, err := ParsePath(ok)
		if err != nil {
			t.Errorf("%s: %v", ok, err)
			continue
		}
		if p.String() != ok {
			t.Errorf("%s reads back as %s", ok, p.String())
		}
	}
	for _, bad := range []string{"", "a.b", "$.", "$.a b", "$ (key = )", "$.a[0]", "$.~.a", "$..*", "$..~"} {
		if _, err := ParsePath(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestKeepNumberKeepsTheTypeOfTheValue(t *testing.T) {
	out, err := rewriteWith(t, "$..toolkit_id", OnKeepNumber, `{"a":{"toolkit_id":"123"},"b":{"toolkit_id":456},"c":{"toolkit_id":1}}`)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"a":{"toolkit_id":"123"},"b":{"toolkit_id":456},"c":{"toolkit_id":"` + guidOne + `"}}`
	if out != want {
		t.Fatalf("got %s, want %s", out, want)
	}
}
