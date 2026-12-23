package brandpackage

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	v2branding "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/branding"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// memoryStore is the in-memory storage.ObjectStore the branding package's
// own tests use, repeated here because it lives in that package's test files.
type memoryStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	stamps  map[string]time.Time
	clock   time.Time
}

func newMemoryStore() *memoryStore {
	return &memoryStore{objects: map[string][]byte{}, stamps: map[string]time.Time{}, clock: time.Unix(1_700_000_000, 0)}
}

func (m *memoryStore) Put(_ context.Context, ref storage.ObjectRef, body io.Reader, _ storage.PutOptions) (storage.ObjectInfo, error) {
	data, _ := io.ReadAll(body)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.clock = m.clock.Add(time.Second)
	m.objects[ref.StorageKey("")] = data
	m.stamps[ref.StorageKey("")] = m.clock
	return storage.ObjectInfo{Key: ref.Key(), Size: int64(len(data))}, nil
}
func (m *memoryStore) Get(_ context.Context, ref storage.ObjectRef, _ *storage.ByteRange) (io.ReadCloser, storage.ObjectInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.objects[ref.StorageKey("")]
	if !ok {
		return nil, storage.ObjectInfo{}, storage.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), storage.ObjectInfo{Key: ref.Key(), Size: int64(len(data))}, nil
}
func (m *memoryStore) Delete(_ context.Context, ref storage.ObjectRef) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, ref.StorageKey(""))
	return nil
}
func (m *memoryStore) List(_ context.Context, q storage.ListQuery) (storage.ListPage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var page storage.ListPage
	for key, data := range m.objects {
		if rest, ok := strings.CutPrefix(key, q.Bucket.BucketPrefix("")); ok {
			page.Objects = append(page.Objects, storage.ObjectInfo{Key: rest, Size: int64(len(data)), LastModified: m.stamps[key]})
		}
	}
	return page, nil
}
func (m *memoryStore) DeleteBatch(context.Context, []storage.ObjectRef) (storage.BatchResult, error) {
	return storage.BatchResult{}, storage.ErrNotSupported
}
func (m *memoryStore) Stat(context.Context, storage.ObjectRef) (storage.ObjectInfo, error) {
	return storage.ObjectInfo{}, storage.ErrNotSupported
}
func (m *memoryStore) PresignGet(context.Context, storage.ObjectRef, time.Duration) (string, error) {
	return "", storage.ErrNotSupported
}
func (m *memoryStore) PresignPut(context.Context, storage.ObjectRef, time.Duration, storage.PutOptions) (string, error) {
	return "", storage.ErrNotSupported
}
func (m *memoryStore) StartMultipart(context.Context, storage.ObjectRef, storage.PutOptions) (storage.UploadID, error) {
	return "", storage.ErrNotSupported
}
func (m *memoryStore) PresignPart(context.Context, storage.ObjectRef, storage.UploadID, int32, time.Duration) (string, error) {
	return "", storage.ErrNotSupported
}
func (m *memoryStore) CompleteMultipart(context.Context, storage.ObjectRef, storage.UploadID, []storage.Part) (storage.ObjectInfo, error) {
	return storage.ObjectInfo{}, storage.ErrNotSupported
}
func (m *memoryStore) AbortMultipart(context.Context, storage.ObjectRef, storage.UploadID) error {
	return storage.ErrNotSupported
}
func (m *memoryStore) Capabilities() storage.Capabilities { return storage.Capabilities{} }

const cleanSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10" fill="currentColor"/></svg>`

var woff2Bytes = append([]byte("wOF2"), bytes.Repeat([]byte{1}, 16)...)

func ptr(s string) *string { return &s }

func newService(t *testing.T) (*Service, *v2branding.AssetStore) {
	t.Helper()
	assets := v2branding.NewAssetStore(newMemoryStore())
	svc := New(assets, Previews{
		Login: func(p *v2branding.Pack) ([]byte, error) {
			return []byte("<html>login " + p.Product.Name + "</html>"), nil
		},
		Email: func(p *v2branding.Pack, kind string) (string, error) {
			return "<html>" + kind + " " + p.Product.Name + "</html>", nil
		},
		App: []byte("<html><head><title>preview</title></head><body></body></html>"),
	}, "test-deployment")
	svc.now = func() time.Time { return time.Unix(1_700_000_000, 0) }
	return svc, assets
}

func entries(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("zip: %v", err)
	}
	out := map[string][]byte{}
	for _, f := range r.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		out[f.Name] = b
	}
	return out
}

func buildZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, content := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		_, _ = f.Write(content)
	}
	_ = w.Close()
	return buf.Bytes()
}

func TestExportImportRoundTrip(t *testing.T) {
	ctx := context.Background()
	svc, assets := newService(t)

	// A branded deployment: uploaded logo and font, custom name and hue.
	logo, err := assets.Put(ctx, v2branding.KindLogoFull, "logo.svg", []byte(cleanSVG))
	if err != nil {
		t.Fatal(err)
	}
	font, err := assets.Put(ctx, v2branding.KindFont, "Inter.woff2", woff2Bytes)
	if err != nil {
		t.Fatal(err)
	}
	pack := v2branding.ProductDefault()
	pack.Product.Name = "Acme AI"
	pack.Brand.Hue = "#FF6600"
	pack.Assets.LogoFull = logo.Path
	pack.Typography.FontFaces = []v2branding.FontFace{{Family: "Inter", URL: font.Path, Weight: ptr("400")}}

	data, name, err := svc.Export(ctx, pack)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if name != "acme-ai-branding.zip" {
		t.Errorf("name = %q", name)
	}
	got := entries(t, data)
	for _, want := range []string{"manifest.json", "brand-pack.json", "README.md", "schema/brand-pack.schema.json",
		"assets/logo-full.svg", "assets/fonts/inter-1.woff2", "preview/app.html", "preview/login.html",
		"preview/email-invitation.html", "preview/email-moderation.html"} {
		if _, ok := got[want]; !ok {
			t.Errorf("package lacks %s (has %d entries)", want, len(got))
		}
	}
	if !bytes.Equal(got["assets/logo-full.svg"], []byte(cleanSVG)) {
		t.Errorf("logo bytes differ")
	}
	if !strings.Contains(string(got["brand-pack.json"]), `"logoFull": "assets/logo-full.svg"`) ||
		!strings.Contains(string(got["brand-pack.json"]), `"url": "assets/fonts/inter-1.woff2"`) {
		t.Errorf("pack references not rewritten:\n%s", got["brand-pack.json"])
	}
	if !strings.Contains(string(got["preview/app.html"]), `<script type="application/json" id="brand-pack">`) ||
		!strings.Contains(string(got["preview/app.html"]), `"Acme AI"`) {
		t.Errorf("previewer lacks the inlined pack")
	}
	if !strings.Contains(string(got["preview/login.html"]), "login Acme AI") {
		t.Errorf("login preview not rendered under the pack")
	}
	if !strings.Contains(string(got["README.md"]), "# Acme AI branding package") {
		t.Errorf("README not rendered")
	}

	// Import into a fresh store: the assets are stored again and the values
	// carry their new paths; nothing hand-tuned means empty scheme tokens.
	fresh, freshAssets := newService(t)
	imported, problems := fresh.Parse(data)
	if len(problems) != 0 {
		t.Fatalf("problems: %+v", problems)
	}
	if imported.Manifest == nil || imported.Manifest.Product != "Acme AI" || len(imported.Assets) != 2 {
		t.Fatalf("imported = %+v", imported)
	}
	values, err := fresh.Apply(ctx, imported)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if values[platformconfig.KeyBrandingProductName] != "Acme AI" || values[platformconfig.KeyBrandingHue] != "#FF6600" {
		t.Errorf("values = %v", values)
	}
	logoPath, _ := values[platformconfig.KeyBrandingLogoFull].(string)
	if kind, _, _, ok := v2branding.ParseAssetPath(logoPath); !ok || kind != v2branding.KindLogoFull {
		t.Errorf("logo not stored as an asset path: %q", logoPath)
	}
	if stored, _, err := freshAssets.Get(ctx, logoPath); err != nil || !bytes.Equal(stored, []byte(cleanSVG)) {
		t.Errorf("stored logo bytes differ: %v", err)
	}
	faces, _ := values[platformconfig.KeyBrandingFontFaces].([]any)
	if len(faces) != 1 {
		t.Fatalf("font faces = %v", faces)
	}
	if url, _ := faces[0].(map[string]any)["url"].(string); !strings.HasPrefix(url, v2branding.AssetPathPrefix+"font/") {
		t.Errorf("font url = %q", url)
	}
	tokens, _ := values[platformconfig.KeyBrandingSchemeTokens].(map[string]any)
	if len(tokens) != 0 {
		t.Errorf("an untouched export must not pin scheme tokens, got %d schemes", len(tokens))
	}
}

func TestValuesFromPack_HandTunedTokensAreKept(t *testing.T) {
	base := v2branding.ProductDefault()
	pack := v2branding.ProductDefault()
	pack.Schemes.Light["primary.main"] = "#123456"
	values := ValuesFromPack(pack, base)
	tokens := values[platformconfig.KeyBrandingSchemeTokens].(map[string]any)
	light, _ := tokens["light"].(map[string]any)
	if light["primary.main"] != "#123456" {
		t.Fatalf("tuned token lost: %v", tokens)
	}
	// Placeholders that are not deployment paths become "inherit".
	if values[platformconfig.KeyBrandingLogoFull] != "" {
		t.Errorf("compiled placeholder leaked into the section: %v", values[platformconfig.KeyBrandingLogoFull])
	}
	// The product default's three brand faces are placeholders too: they
	// import as "inherit" and do not count toward the two-face limit.
	if len(base.Typography.FontFaces) != 3 {
		t.Fatalf("product default faces = %d, want 3 (brand guide v3)", len(base.Typography.FontFaces))
	}
	if faces, _ := values[platformconfig.KeyBrandingFontFaces].([]any); len(faces) != 0 {
		t.Errorf("placeholder font faces leaked into the section: %v", faces)
	}
}

// earlierDefaultIDs is the number of ids per scheme that the product default
// stated before the ids of addedDefaultIDs. It does not change.
const earlierDefaultIDs = 408

// preRolesDefault is the product default as it was before ADR-0062 PR 3: the
// same pack without the ids of addedDefaultIDs, 408 ids per scheme, which is
// what every package downloaded with the default colours before that release
// states.
func preRolesDefault(t *testing.T) *v2branding.Pack {
	t.Helper()
	pack := v2branding.ProductDefault()
	for _, record := range []map[string]string{pack.Schemes.Light, pack.Schemes.Dark} {
		for id := range record {
			if AddedDefaultID(id) {
				delete(record, id)
			}
		}
	}
	if len(pack.Schemes.Light) != earlierDefaultIDs || len(pack.Schemes.Dark) != earlierDefaultIDs {
		t.Fatalf("the product default states %d/%d ids that are not on addedDefaultIDs, want %d/%d: "+
			"an added default id goes on addedDefaultIDs (package.go), do not change earlierDefaultIDs; "+
			"a removed default id needs its own rule",
			len(pack.Schemes.Light), len(pack.Schemes.Dark), earlierDefaultIDs, earlierDefaultIDs)
	}
	return pack
}

func TestAddedDefaultIDs_CoverTheProductDefault(t *testing.T) {
	// A package downloaded from any earlier release lacks only ids that were
	// added later. When the product default gains an id that is not on
	// addedDefaultIDs, every package of the release before it would import as
	// hand-tuned and be refused (see untouchedRecord).
	preRolesDefault(t)
	// A package downloaded from this release, imported after a later id is
	// added, lacks only that id.
	current := v2branding.ProductDefault()
	next := v2branding.ProductDefault()
	for _, record := range []map[string]string{next.Schemes.Light, next.Schemes.Dark} {
		record["role.later"] = "#123456"
	}
	if !untouchedRecord(current.Schemes.Light, next.Schemes.Light) || !untouchedRecord(current.Schemes.Dark, next.Schemes.Dark) {
		t.Fatal("a package of the current default is not untouched against a default with one more role.* id")
	}
	// An id off the list that the package lacks is a tuning shape, not an
	// untouched export.
	for _, record := range []map[string]string{next.Schemes.Light, next.Schemes.Dark} {
		record["text.later"] = "#123456"
	}
	if untouchedRecord(current.Schemes.Light, next.Schemes.Light) {
		t.Fatal("a missing id off addedDefaultIDs was called untouched")
	}
}

func TestExportImport_PackageFromBeforeTheRoleIds(t *testing.T) {
	// A package exported before the product default gained ids must import as
	// untouched: no scheme tokens, so nothing pinned and no rgba value sent to
	// the section, which takes six-digit hex only.
	ctx := context.Background()
	svc, _ := newService(t)
	old := preRolesDefault(t)
	old.Product.Name = "Acme AI"
	data, _, err := svc.Export(ctx, old)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	imported, problems := svc.Parse(data)
	if len(problems) != 0 {
		t.Fatalf("problems: %+v", problems)
	}
	values, err := svc.Apply(ctx, imported)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if tokens, _ := values[platformconfig.KeyBrandingSchemeTokens].(map[string]any); len(tokens) != 0 {
		t.Fatalf("a package of the earlier default pinned %d schemes of tokens", len(tokens))
	}
	if values[platformconfig.KeyBrandingProductName] != "Acme AI" {
		t.Errorf("product name = %v", values[platformconfig.KeyBrandingProductName])
	}
}

func TestExportImport_PackageFromBeforeRolePrimaryText(t *testing.T) {
	// A package downloaded from the release with 27 roles (435 ids) lacks only
	// role.primaryText (ADR-0062 Amendment 3). It is still an untouched export:
	// nothing pinned, and no rgba value sent to the section.
	ctx := context.Background()
	svc, _ := newService(t)
	old := v2branding.ProductDefault()
	for _, record := range []map[string]string{old.Schemes.Light, old.Schemes.Dark} {
		if _, ok := record["role.primaryText"]; !ok {
			t.Fatal("the product default does not state role.primaryText")
		}
		delete(record, "role.primaryText")
		if len(record) != 435 {
			t.Fatalf("the release of 27 roles states %d ids, want 435", len(record))
		}
	}
	old.Product.Name = "Acme AI"
	data, _, err := svc.Export(ctx, old)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	imported, problems := svc.Parse(data)
	if len(problems) != 0 {
		t.Fatalf("problems: %+v", problems)
	}
	values, err := svc.Apply(ctx, imported)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if tokens, _ := values[platformconfig.KeyBrandingSchemeTokens].(map[string]any); len(tokens) != 0 {
		t.Fatalf("a package of the release of 27 roles pinned %d schemes of tokens", len(tokens))
	}
}

func TestValuesFromPack_TunedRecordOfTheEarlierDefault(t *testing.T) {
	// One id changed in a package of the earlier default is still a tuning.
	old := preRolesDefault(t)
	old.Schemes.Dark["text.primary"] = "#123456"
	tokens := ValuesFromPack(old, v2branding.ProductDefault())[platformconfig.KeyBrandingSchemeTokens].(map[string]any)
	dark, _ := tokens["dark"].(map[string]any)
	if dark["text.primary"] != "#123456" {
		t.Fatalf("tuned token lost: %v", tokens["dark"])
	}
	// A hand-tuned deployment's export states only the ids it set.
	tuned := v2branding.ProductDefault()
	tuned.Schemes.Light = map[string]string{"text.secondary": "#654321"}
	tuned.Schemes.Dark = map[string]string{}
	tokens = ValuesFromPack(tuned, v2branding.ProductDefault())[platformconfig.KeyBrandingSchemeTokens].(map[string]any)
	light, _ := tokens["light"].(map[string]any)
	if len(light) != 1 || light["text.secondary"] != "#654321" {
		t.Fatalf("tuned record = %v", tokens)
	}
	if _, ok := tokens["dark"]; ok {
		t.Fatalf("an empty record was carried: %v", tokens)
	}
}

func TestValuesFromPack_PinsAtTheDefaultAreKept(t *testing.T) {
	// A deployment that states some ids at their default values pins them:
	// under another brand hue they must not re-hue. Such a record lacks ids
	// other than role.*, so it is not an untouched export and is carried.
	pinned := v2branding.ProductDefault()
	pinned.Brand.Hue = "#FF6600"
	pinned.Schemes.Light = map[string]string{}
	pinned.Schemes.Dark = map[string]string{"error.main": v2branding.ProductDefault().Schemes.Dark["error.main"]}
	tokens := ValuesFromPack(pinned, v2branding.ProductDefault())[platformconfig.KeyBrandingSchemeTokens].(map[string]any)
	dark, _ := tokens["dark"].(map[string]any)
	if len(dark) != 1 || dark["error.main"] != pinned.Schemes.Dark["error.main"] {
		t.Fatalf("pin at the default lost: %v", tokens)
	}
	// An export of the earlier default in another hex case is still untouched.
	old := preRolesDefault(t)
	for _, record := range []map[string]string{old.Schemes.Light, old.Schemes.Dark} {
		for id, v := range record {
			record[id] = strings.ToLower(v)
		}
	}
	if tokens, _ := ValuesFromPack(old, v2branding.ProductDefault())[platformconfig.KeyBrandingSchemeTokens].(map[string]any); len(tokens) != 0 {
		t.Fatalf("a lower-case export of the earlier default pinned %d schemes of tokens", len(tokens))
	}
}

func TestParse_Refusals(t *testing.T) {
	svc, _ := newService(t)
	good, _, _ := svc.Export(context.Background(), nil)
	goodEntries := entries(t, good)
	packJSON := goodEntries["brand-pack.json"]

	cases := map[string]struct {
		files map[string][]byte
		want  string
	}{
		"zip slip": {map[string][]byte{"brand-pack.json": packJSON, "../evil.txt": []byte("x")}, "plain relative path"},
		"absolute": {map[string][]byte{"brand-pack.json": packJSON, "/etc/passwd": []byte("x")}, "plain relative path"},
		"no pack":  {map[string][]byte{"README.md": []byte("x")}, "missing"},
		"bad pack": {map[string][]byte{"brand-pack.json": []byte(`{"id":`)}, "brand-pack.json"},
		"scripted svg": {map[string][]byte{
			"brand-pack.json":      bytes.Replace(packJSON, []byte(`"logoFull": "./brand/logo-full.svg"`), []byte(`"logoFull": "assets/logo-full.svg"`), 1),
			"assets/logo-full.svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>1</script></svg>`),
		}, "<script>"},
		"missing referenced asset": {map[string][]byte{
			"brand-pack.json": bytes.Replace(packJSON, []byte(`"logoFull": "./brand/logo-full.svg"`), []byte(`"logoFull": "assets/logo-full.svg"`), 1),
		}, "not in the package"},
		"external asset reference": {map[string][]byte{
			"brand-pack.json": bytes.Replace(packJSON, []byte(`"logoFull": "./brand/logo-full.svg"`), []byte(`"logoFull": "https://cdn.example/l.svg"`), 1),
		}, "path on the deployment"},
		"wrong format": {map[string][]byte{"brand-pack.json": packJSON, "manifest.json": []byte(`{"format": 2}`)}, "format 2"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, problems := svc.Parse(buildZip(t, tc.files))
			if len(problems) == 0 {
				t.Fatal("accepted")
			}
			found := false
			for _, p := range problems {
				if strings.Contains(p.Reason, tc.want) || strings.Contains(p.Entry, tc.want) {
					found = true
				}
			}
			if !found {
				t.Fatalf("problems %+v do not mention %q", problems, tc.want)
			}
		})
	}

	t.Run("not a zip", func(t *testing.T) {
		if _, problems := svc.Parse([]byte("hello")); len(problems) == 0 {
			t.Fatal("accepted")
		}
	})
	t.Run("directory entries are skipped, not refused", func(t *testing.T) {
		// Finder, Explorer, JSZip and most archivers write `assets/` before
		// the files under it. archive/zip's Create makes one for a name that
		// ends in "/". Before the fix every such package was refused with
		// "entry name is not a plain relative path" on the directory itself.
		imported, problems := svc.Parse(buildZip(t, map[string][]byte{
			"assets/":              nil,
			"assets/fonts/":        nil,
			"brand-pack.json":      bytes.Replace(packJSON, []byte(`"logoFull": "./brand/logo-full.svg"`), []byte(`"logoFull": "assets/logo-full.svg"`), 1),
			"assets/logo-full.svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect width="1" height="1"/></svg>`),
		}))
		if len(problems) != 0 {
			t.Fatalf("problems %+v", problems)
		}
		for _, w := range imported.Warnings {
			if strings.Contains(w, "assets/") {
				t.Fatalf("directory entries must be silent, got warning %q", w)
			}
		}
	})
	t.Run("the package is named by its pack, not by the exported manifest", func(t *testing.T) {
		// A customer edits brand-pack.json and leaves manifest.json as the
		// export wrote it. The dialog and the versions list must say the
		// customer's product, not the one the package was exported from.
		// The full name first: "Elitea" is also a prefix of "Elitea AI".
		restyled := bytes.Replace(packJSON, []byte(`"name": "Elitea AI"`), []byte(`"name": "Acme Corp"`), 1)
		if bytes.Equal(restyled, packJSON) {
			restyled = bytes.Replace(packJSON, []byte(`"name": "Elitea"`), []byte(`"name": "Acme Corp"`), 1)
		}
		if bytes.Equal(restyled, packJSON) {
			t.Fatalf("fixture pack does not carry the default product name: %s", packJSON[:200])
		}
		imported, problems := svc.Parse(buildZip(t, map[string][]byte{
			"manifest.json":   goodEntries["manifest.json"],
			"brand-pack.json": restyled,
		}))
		if len(problems) != 0 {
			t.Fatalf("problems %+v", problems)
		}
		if imported.Manifest == nil || imported.Manifest.Product != "Acme Corp" {
			t.Fatalf("manifest product = %+v, want the pack's", imported.Manifest)
		}
		if imported.Manifest.ExportedAt.IsZero() {
			t.Fatal("the manifest's own export time must be kept")
		}
	})
	t.Run("a directory entry that climbs out is still refused", func(t *testing.T) {
		_, problems := svc.Parse(buildZip(t, map[string][]byte{"brand-pack.json": packJSON, "../evil/": nil}))
		if len(problems) == 0 {
			t.Fatal("accepted")
		}
	})
	t.Run("extra entries are ignored with a warning", func(t *testing.T) {
		imported, problems := svc.Parse(buildZip(t, map[string][]byte{"brand-pack.json": packJSON, "notes.txt": []byte("hi")}))
		if len(problems) != 0 || len(imported.Warnings) == 0 {
			t.Fatalf("problems %v warnings %v", problems, imported.Warnings)
		}
	})
}

func TestExportImportCompiledAppPreview(t *testing.T) {
	svc, _ := newService(t)
	// CI builds the trusted app preview at about 1 MB, just below
	// maxEntryBytes. Export adds the pack (about 42 kB), which takes the entry
	// above that limit. The fixture is 8 KiB below the limit, so a smaller
	// product default pack does not make the test pass for a wrong reason.
	svc.previews.App = []byte("<html><head></head><body>" + strings.Repeat("x", maxEntryBytes-8*1024) + "</body></html>")
	data, _, err := svc.Export(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := entries(t, data)
	if len(got["preview/app.html"]) <= maxEntryBytes {
		t.Fatal("the fixture must exceed the old preview limit after pack insertion")
	}
	if _, problems := svc.Parse(data); len(problems) != 0 {
		t.Fatalf("an exported preview must import: %+v", problems)
	}
}

func TestAppPreviewLimit(t *testing.T) {
	svc, _ := newService(t)
	data, _, err := svc.Export(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	packJSON := bytes.TrimSuffix(entries(t, data)["brand-pack.json"], []byte("\n"))
	svc.previews.App = bytes.Repeat([]byte("x"), maxAppPreviewBytes-len(InlinePack(nil, packJSON)))
	data, _, err = svc.Export(context.Background(), nil)
	if err != nil {
		t.Fatalf("the exact preview limit must export: %v", err)
	}
	files := entries(t, data)
	if size := len(files["preview/app.html"]); size != maxAppPreviewBytes {
		t.Fatalf("preview size = %d, want %d", size, maxAppPreviewBytes)
	}
	if _, problems := svc.Parse(data); len(problems) != 0 {
		t.Fatalf("the exact preview limit must import: %+v", problems)
	}

	t.Run("export refuses one byte over the limit", func(t *testing.T) {
		svc.previews.App = append(svc.previews.App, 'x')
		if data, _, err := svc.Export(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "app preview") || len(data) != 0 {
			t.Fatal("an oversized preview must not produce a package")
		}
	})
	for _, tc := range []struct {
		entry string
		limit int
	}{{"preview/app.html", maxAppPreviewBytes}, {"preview/login.html", maxEntryBytes}} {
		t.Run("import refuses oversized "+tc.entry, func(t *testing.T) {
			original := files[tc.entry]
			defer func() { files[tc.entry] = original }()
			files[tc.entry] = bytes.Repeat([]byte("x"), tc.limit+1)
			_, problems := svc.Parse(buildZip(t, files))
			for _, problem := range problems {
				if problem.Entry == tc.entry && strings.Contains(problem.Reason, "the limit is") {
					return
				}
			}
			t.Fatalf("an oversized preview must be refused: %+v", problems)
		})
	}
}

func TestInlinePack_EscapesClosingTag(t *testing.T) {
	out := InlinePack([]byte("<html><head></head><body></body></html>"), []byte(`{"name":"</script><script>alert(1)"}`))
	if strings.Count(string(out), "</script>") != 1 {
		t.Fatalf("closing tag not escaped:\n%s", out)
	}
	if !strings.Contains(string(out), `id="brand-pack"`) || strings.Index(string(out), "</head>") < strings.Index(string(out), `id="brand-pack"`) {
		t.Fatalf("pack not inlined before </head>:\n%s", out)
	}
}

func TestDiff(t *testing.T) {
	changes := Diff(map[string]any{"a": "1", "b": float64(2), "c": []any{}}, map[string]any{"a": "1", "b": float64(3), "c": []any{}, "d": "new"})
	if len(changes) != 2 || changes[0].Key != "b" || changes[1].Key != "d" {
		t.Fatalf("changes = %+v", changes)
	}
}

func TestStoreVersionsAndPrune(t *testing.T) {
	ctx := context.Background()
	svc, _ := newService(t)
	for i := 0; i < KeepVersions+2; i++ {
		pack := v2branding.ProductDefault()
		pack.Product.Name = "Brand " + strings.Repeat("x", i+1)
		data, _, _ := svc.Export(ctx, pack)
		if _, err := svc.Store(ctx, data); err != nil {
			t.Fatalf("Store %d: %v", i, err)
		}
	}
	versions, err := svc.Versions(ctx)
	if err != nil {
		t.Fatalf("Versions: %v", err)
	}
	if len(versions) != KeepVersions {
		t.Fatalf("kept %d versions, want %d", len(versions), KeepVersions)
	}
	if versions[0].Product != "Brand "+strings.Repeat("x", KeepVersions+2) {
		t.Errorf("newest first: got %q", versions[0].Product)
	}
	data, err := svc.Load(ctx, versions[0].Digest)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if imported, problems := svc.Parse(data); len(problems) != 0 || imported.Pack.Product.Name != versions[0].Product {
		t.Fatalf("restored package differs: %v %+v", problems, imported)
	}
}
