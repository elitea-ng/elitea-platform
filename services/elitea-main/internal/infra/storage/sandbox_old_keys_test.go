package storage

import (
	"context"
	"sort"
	"strings"
	"testing"
)

type oldKeyFake struct{ keys map[string]bool }

func (f *oldKeyFake) List(_ context.Context, q ListQuery) (ListPage, error) {
	var page ListPage
	seen := map[string]bool{}
	names := make([]string, 0, len(f.keys))
	for key := range f.keys {
		names = append(names, key)
	}
	sort.Strings(names)
	for _, key := range names {
		rest, ok := strings.CutPrefix(key, q.KeyPrefix)
		if !ok {
			continue
		}
		if q.Delimiter != "" {
			if i := strings.Index(rest, q.Delimiter); i >= 0 {
				if prefix := q.KeyPrefix + rest[:i+1]; !seen[prefix] {
					seen[prefix] = true
					page.CommonPrefixes = append(page.CommonPrefixes, prefix)
				}
				continue
			}
		}
		page.Objects = append(page.Objects, ObjectInfo{Key: key})
	}
	return page, nil
}

func (f *oldKeyFake) DeleteBatch(_ context.Context, refs []ObjectRef) (BatchResult, error) {
	var result BatchResult
	for _, ref := range refs {
		delete(f.keys, ref.Key())
		result.Deleted = append(result.Deleted, ref.Key())
	}
	return result, nil
}

func TestSweepOldSandboxKeysDeletesOnlyTheNumberForm(t *testing.T) {
	tenant := strings.Repeat("ab", 32)
	guid := "00000000-0000-4000-8000-000000000042"
	root := strings.Repeat("cd", 32)
	old := []string{
		tenant + "/42/" + root + "/elitea-python-bundle.json",
		tenant + "/42/compiled-snapshot-v1/" + root + "/descriptor.json",
		tenant + "/7/" + root + "/elitea-python-bundle.json",
	}
	kept := []string{
		tenant + "/" + guid + "/" + root + "/elitea-python-bundle.json",
		tenant + "/" + guid + "/compiled-snapshot-v1/" + root + "/descriptor.json",
		tenant + "/0/" + root + "/x",
		tenant + "/042/" + root + "/x",
		tenant + "/shared/" + root + "/x",
	}
	store := &oldKeyFake{keys: map[string]bool{}}
	for _, key := range append(append([]string{}, old...), kept...) {
		store.keys[key] = true
	}
	deleted, err := SweepOldSandboxKeys(context.Background(), store)
	if err != nil || deleted != int64(len(old)) {
		t.Fatalf("deleted %d, err %v, want %d", deleted, err, len(old))
	}
	for _, key := range old {
		if store.keys[key] {
			t.Errorf("%s is still there", key)
		}
	}
	for _, key := range kept {
		if !store.keys[key] {
			t.Errorf("%s was deleted", key)
		}
	}
	if again, err := SweepOldSandboxKeys(context.Background(), store); err != nil || again != 0 {
		t.Fatalf("second sweep deleted %d, err %v", again, err)
	}
}
