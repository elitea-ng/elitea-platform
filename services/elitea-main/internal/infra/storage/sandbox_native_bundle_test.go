package storage

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

func nativeFixture(t *testing.T) ([]byte, *NativeSandboxBundle) {
	t.Helper()
	raw, err := os.ReadFile("testdata/native-deno-v2.json")
	require.NoError(t, err)
	var r nativeRecord
	require.NoError(t, json.Unmarshal(raw, &r))
	b, err := ParseNativeSandboxBundle(raw, r.Digest)
	require.NoError(t, err)
	return raw, b
}
func nativeRehash(t *testing.T, v map[string]any) []byte {
	t.Helper()
	delete(v, "digest")
	content, err := sandboxJSON(v)
	require.NoError(t, err)
	hash := sha256.Sum256(content)
	v["digest"] = hex.EncodeToString(hash[:])
	raw, err := sandboxJSON(v)
	require.NoError(t, err)
	return raw
}
func TestNativeBundleConformanceAndPathBoundaries(t *testing.T) {
	raw, b := nativeFixture(t)
	require.Equal(t, raw, b.native)
	require.Equal(t, "native-v2/", b.storagePrefix())
	require.Len(t, b.files, 2)
	for _, f := range b.files {
		require.Equal(t, f.SHA256+".blob", f.Name)
	}
	for name, change := range map[string]func(map[string]any){"unknown": func(v map[string]any) { v["destination"] = "/workspace" }, "language": func(v map[string]any) { v["language"] = "python" }, "platform": func(v map[string]any) { v["platform"].(map[string]any)["os"] = "darwin" }, "path": func(v map[string]any) {
		v["payload"].(map[string]any)["files"].([]any)[0].(map[string]any)["name"] = "../escaped"
	}, "kind": func(v map[string]any) { v["kind"] = "cargo" }, "runtime": func(v map[string]any) { v["payload"].(map[string]any)["runtime"] = "deno-latest" }, "large": func(v map[string]any) {
		v["payload"].(map[string]any)["files"].([]any)[0].(map[string]any)["bytes"] = 33 * 1024 * 1024
	}} {
		t.Run(name, func(t *testing.T) {
			var v map[string]any
			require.NoError(t, json.Unmarshal(raw, &v))
			change(v)
			changed := nativeRehash(t, v)
			var r nativeRecord
			require.NoError(t, json.Unmarshal(changed, &r))
			_, err := ParseNativeSandboxBundle(changed, r.Digest)
			require.ErrorIs(t, err, ErrContentRejected)
		})
	}
	_, err := ParseNativeSandboxBundle(append([]byte(" "), raw...), b.Digest())
	require.ErrorIs(t, err, ErrContentRejected)
	duplicate := bytes.Replace(raw, []byte(`"revision":2`), []byte(`"revision":2,"revision":2`), 1)
	_, err = ParseNativeSandboxBundle(duplicate, b.Digest())
	require.ErrorIs(t, err, ErrContentRejected)
	_, err = ParsePythonSandboxBundle(raw, b.Digest())
	require.ErrorIs(t, err, ErrContentRejected)
}
func TestNativeBundlePublicationIsMetadataLastAndNamespaced(t *testing.T) {
	_, b := nativeFixture(t)
	store, _, scope, _, _ := sandboxTestStore(t)
	ctx := context.Background()
	require.Error(t, store.Publish(ctx, scope, b))
	for _, f := range b.files {
		var content []byte
		if f.Bytes != 0 {
			content = []byte("{\"version\":\"5\"}\n")
		}
		require.NoError(t, store.PutFile(ctx, scope, b, f.Name, bytes.NewReader(content)))
	}
	require.NoError(t, store.Publish(ctx, scope, b))
	opened, err := store.OpenNativeBundle(ctx, scope, b.Digest())
	require.NoError(t, err)
	require.Equal(t, b.native, opened.native)
	_, err = store.OpenBundle(ctx, scope, b.Digest())
	require.Error(t, err)
	require.Error(t, store.PutFile(ctx, scope, b, b.files[0].Name, strings.NewReader("wrong")))
	require.NoError(t, store.FetchFile(ctx, scope, b, b.files[0].Name, io.Discard))
}

const nativeBundle = runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_NATIVE

func nativeRPCFixture(t *testing.T) (*sandboxRPCFixture, *ContentServer, context.Context, *NativeSandboxBundle) {
	t.Helper()
	store, backend, scope, _, _ := sandboxTestStore(t)
	_, bundle := nativeFixture(t)
	public, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	now := time.Unix(1000, 0)
	service, err := NewSandboxBundleContentService(store, sandboxBundleTestKeys(public), []string{"dns:sandbox.test"}, func() time.Time { return now })
	require.NoError(t, err)
	root, err := hex.DecodeString(bundle.Digest())
	require.NoError(t, err)
	request, err := hex.DecodeString(bundle.record.Preparation)
	require.NoError(t, err)
	fixture := &sandboxRPCFixture{store: store, backend: backend, scope: scope, signer: private, service: service, claims: &runtimev1.SandboxJobGrantClaimsV1{Revision: 3, TenantId: "tenant-a", ProjectId: objectids.ProjectIDFromTestNumber(2).String(), ExecutionId: "exec", ActivationId: "node", RequestDigest: request, SubmitterWorkloadIdentity: "dns:worker.test", Audience: "dns:sandbox.test", Generation: 1, IssuedAtUnixMillis: now.UnixMilli(), ExpiresAtUnixMillis: now.Add(30 * time.Second).UnixMilli(), DependencyBundleSha256: root}}
	return fixture, (&ContentServer{}).WithSandboxBundles(service), contentPeerContext(context.Background(), sandboxPeer(t, "sandbox.test")), bundle
}

func TestNativeWriteGrantAndReadBindMTLSRootAndRequest(t *testing.T) {
	f, content, ctx, b := nativeRPCFixture(t)
	publish := func(grant []byte) error {
		_, err := content.PublishSandboxBundle(ctx, &runtimev1.PublishSandboxBundleRequestV1{Kind: nativeBundle, Root: b.Digest(), SignedGrant: grant, BundleJson: b.native})
		return err
	}
	get := func(grant []byte) ([]byte, error) {
		response, err := content.GetSandboxBundle(ctx, &runtimev1.GetSandboxBundleRequestV1{Kind: nativeBundle, Root: b.Digest(), SignedGrant: grant})
		return response.GetBundleJson(), err
	}
	require.Error(t, publish(f.grant(t, nil)))
	for _, file := range b.files {
		var data []byte
		if file.Bytes != 0 {
			data = []byte("{\"version\":\"5\"}\n")
		}
		require.NoError(t, f.store.PutFile(context.Background(), f.scope, b, file.Name, bytes.NewReader(data)))
	}
	require.NoError(t, publish(f.grant(t, nil)))
	requireContentCode(t, publish(f.grant(t, func(c *runtimev1.SandboxJobGrantClaimsV1) { c.RequestDigest = bytes.Repeat([]byte{7}, 32) })), codes.PermissionDenied)
	read, err := get(f.grant(t, func(c *runtimev1.SandboxJobGrantClaimsV1) { c.RequestDigest = bytes.Repeat([]byte{7}, 32) }))
	require.NoError(t, err)
	require.Equal(t, b.native, read)
	_, err = get(f.grant(t, func(c *runtimev1.SandboxJobGrantClaimsV1) { c.ExpiresAtUnixMillis = 1 }))
	requireContentCode(t, err, codes.PermissionDenied)
	_, err = get(f.grant(t, func(c *runtimev1.SandboxJobGrantClaimsV1) { c.DependencyBundleSha256 = bytes.Repeat([]byte{7}, 32) }))
	requireContentCode(t, err, codes.PermissionDenied)
	// The Python kind never reads a native root.
	_, err = content.GetSandboxBundle(ctx, &runtimev1.GetSandboxBundleRequestV1{Kind: pythonBundle, Root: b.Digest(), SignedGrant: f.grant(t, nil)})
	require.Error(t, err)
}

func TestNativeUploadRejectsWrongPreparationBeforeStorage(t *testing.T) {
	f, content, ctx, bundle := nativeRPCFixture(t)
	file := bundle.files[0]
	require.Zero(t, file.Bytes)
	call := func(grant []byte) error {
		stream := newScriptedClientStream[runtimev1.UploadSandboxBundleFileRequestV1, runtimev1.UploadSandboxBundleFileResponseV1](ctx,
			&runtimev1.UploadSandboxBundleFileRequestV1{Part: &runtimev1.UploadSandboxBundleFileRequestV1_Header{Header: &runtimev1.UploadSandboxBundleFileHeaderV1{Kind: nativeBundle, Root: bundle.Digest(), Name: file.Name, SignedGrant: grant, BundleJson: bundle.native}}})
		return content.UploadSandboxBundleFile(stream)
	}
	denied := call(f.grant(t, func(claims *runtimev1.SandboxJobGrantClaimsV1) {
		claims.RequestDigest = bytes.Repeat([]byte{7}, 32)
	}))
	requireContentCode(t, denied, codes.PermissionDenied)
	require.Contains(t, denied.Error(), "grant is invalid")
	require.NotContains(t, denied.Error(), "Retry")
	require.Empty(t, f.backend.objects)

	require.NoError(t, call(f.grant(t, nil)))
	require.Len(t, f.backend.objects, 1)
}

func TestNativeCargoFixtureKeepsRecordArchiveOrderAndBounds(t *testing.T) {
	raw, err := os.ReadFile("testdata/native-cargo-v2.json")
	require.NoError(t, err)
	var record nativeRecord
	require.NoError(t, json.Unmarshal(raw, &record))
	bundle, err := ParseNativeSandboxBundle(raw, record.Digest)
	require.NoError(t, err)
	require.Len(t, bundle.files, 2)
	var payload struct{ Objects []struct{ Name string } }
	require.NoError(t, json.Unmarshal(record.Payload, &payload))
	require.Equal(t, payload.Objects[0].Name, bundle.files[0].Name)
	require.Equal(t, payload.Objects[1].Name, bundle.files[1].Name)
	var value map[string]any
	require.NoError(t, json.Unmarshal(raw, &value))
	objects := value["payload"].(map[string]any)["objects"].([]any)
	objects[0].(map[string]any)["bytes"] = 8*1024*1024 + 1
	changed := nativeRehash(t, value)
	require.NoError(t, json.Unmarshal(changed, &record))
	_, err = ParseNativeSandboxBundle(changed, record.Digest)
	require.ErrorIs(t, err, ErrContentRejected)
}

// A bundle another toolchain prepared is served, so the worker can see it is
// stale and prepare again; only a malformed release or a broken digest is
// rejected as tampered content.
func TestNativeCargoBundleFromAnotherToolchainIsStaleNotRejected(t *testing.T) {
	raw, err := os.ReadFile("testdata/native-cargo-v2.json")
	require.NoError(t, err)
	withRust := func(t *testing.T, rust string, rehash bool) ([]byte, string) {
		t.Helper()
		var v map[string]any
		require.NoError(t, json.Unmarshal(raw, &v))
		v["payload"].(map[string]any)["profile"].(map[string]any)["rust_revision"] = rust
		if !rehash {
			changed, err := sandboxJSON(v)
			require.NoError(t, err)
			return changed, v["digest"].(string)
		}
		changed := nativeRehash(t, v)
		return changed, v["digest"].(string)
	}
	for _, rust := range []string{"1.97.1", "1.100.0", "2.0.0"} {
		t.Run(rust, func(t *testing.T) {
			changed, root := withRust(t, rust, true)
			_, err := ParseNativeSandboxBundle(changed, root)
			require.NoError(t, err)
			store, backend, scope, _, _ := sandboxTestStore(t)
			ref, err := NewPlatformObjectRef(sandboxBundleBucket, scope.key+"/native-v2/"+root+"/elitea-native-bundle-v2.json")
			require.NoError(t, err)
			backend.objects[ref] = changed
			opened, err := store.OpenNativeBundle(context.Background(), scope, root)
			require.NoError(t, err)
			require.Equal(t, changed, opened.native)
		})
	}
	for _, rust := range []string{"", "1.99", "1.99.1-nightly", "01.99.1", "1..1", "latest"} {
		t.Run("malformed "+rust, func(t *testing.T) {
			changed, root := withRust(t, rust, true)
			_, err := ParseNativeSandboxBundle(changed, root)
			require.ErrorIs(t, err, ErrContentRejected)
		})
	}
	changed, root := withRust(t, "1.97.1", false)
	_, err = ParseNativeSandboxBundle(changed, root)
	require.ErrorIs(t, err, ErrContentRejected, "the digest still covers rust_revision")
}

// #3490: Deno caches per registry host. Without a registries record only
// the public hosts pass; with one (mirror mode) any registry host does.
func TestNativeDenoPathAdmitsMirrorHostsOnlyWithARegistriesRecord(t *testing.T) {
	digest := strings.Repeat("0a", 32)
	for _, public := range []string{
		"elitea-javascript-lock.json",
		"deno-cache/npm/registry.npmjs.org/lodash/registry.json",
		"deno-cache/remote/https/jsr.io/" + digest,
	} {
		require.True(t, nativeDenoPath(public, false), public)
		require.True(t, nativeDenoPath(public, true), public)
	}
	for _, mirror := range []string{
		"elitea-javascript-registries.json",
		"deno-cache/npm/npm.mirror.example/api/npm/lodash/4.17.21/package.json",
		"deno-cache/remote/https/jsr.mirror.example/" + digest,
	} {
		require.False(t, nativeDenoPath(mirror, false), mirror)
		require.True(t, nativeDenoPath(mirror, true), mirror)
	}
	for _, refused := range []string{
		"deno-cache/npm/npm.mirror.example",
		"deno-cache/npm/npm.mirror.example/",
		"deno-cache/npm/npm.mirror.example_8443/lodash/registry.json",
		"deno-cache/npm/10.0.0.1/lodash/registry.json",
		"deno-cache/remote/https/Mirror.example/" + digest,
		"deno-cache/remote/https/jsr.mirror.example/abc",
		"deno-cache/remote/http/jsr.mirror.example/" + digest,
		"deno-cache/gen/file/x.js",
	} {
		require.False(t, nativeDenoPath(refused, true), refused)
	}
}

func nativeNodeMap(language, arch, nodeRevision string) map[string]any {
	prepHash := strings.Repeat("e7", 32)
	declHash := strings.Repeat("d3", 32)
	prepImage := "sha256:" + strings.Repeat("a", 64)
	execImage := "sha256:" + strings.Repeat("b", 64)
	recHash := strings.Repeat("e", 64)
	arcHash := strings.Repeat("f", 64)
	return map[string]any{
		"revision":                  float64(2),
		"kind":                      "node",
		"language":                  language,
		"platform":                  map[string]any{"os": "linux", "arch": arch, "abi": "gnu"},
		"preparation_sha256":        prepHash,
		"source_sha256":             declHash,
		"execution_image_digest":    execImage,
		"execution_policy_revision": "node-native-v1",
		"payload": map[string]any{
			"revision":           float64(1),
			"preparation_sha256": prepHash,
			"declaration_sha256": declHash,
			"profile": map[string]any{
				"preparation_image": prepImage,
				"execution_image":   execImage,
				"node_revision":     nodeRevision,
				"os":                "linux",
				"arch":              arch,
				"policy_revision":   "node-native-v1",
			},
			"objects": []any{
				map[string]any{"role": "record", "name": recHash + ".blob", "bytes": float64(1024), "sha256": recHash},
				map[string]any{"role": "archive", "name": arcHash + ".blob", "bytes": float64(4096), "sha256": arcHash},
			},
		},
	}
}

func TestNativeNodeBundleValidLanguagesRevisionsAndBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		language string
		arch     string
		revision string
		recBytes float64
		arcBytes float64
	}{
		{"js amd64 26.0.0", "javascript", "amd64", "26.0.0", 1, 1},
		{"ts arm64 26.1.0", "typescript", "arm64", "26.1.0", 1024, 4096},
		{"js amd64 max bounds", "javascript", "amd64", "26.12.34", 8 * 1024 * 1024, 128 * 1024 * 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := nativeNodeMap(tc.language, tc.arch, tc.revision)
			objects := v["payload"].(map[string]any)["objects"].([]any)
			objects[0].(map[string]any)["bytes"] = tc.recBytes
			objects[1].(map[string]any)["bytes"] = tc.arcBytes
			raw := nativeRehash(t, v)
			bundle, err := ParseNativeSandboxBundle(raw, v["digest"].(string))
			require.NoError(t, err)
			require.Equal(t, raw, bundle.native)
			require.Len(t, bundle.files, 2)
			require.Equal(t, int64(tc.recBytes), bundle.files[0].Bytes)
			require.Equal(t, int64(tc.arcBytes), bundle.files[1].Bytes)
			store, backend, scope, _, _ := sandboxTestStore(t)
			ref, err := NewPlatformObjectRef(sandboxBundleBucket, scope.key+"/native-v2/"+v["digest"].(string)+"/elitea-native-bundle-v2.json")
			require.NoError(t, err)
			backend.objects[ref] = raw
			opened, err := store.OpenNativeBundle(context.Background(), scope, v["digest"].(string))
			require.NoError(t, err)
			require.Equal(t, raw, opened.native)
		})
	}
}

func TestNativeNodeBundleRejectsInvalidSchemaRevisionAndObjects(t *testing.T) {
	cases := map[string]func(map[string]any){
		"rust language":   func(v map[string]any) { v["language"] = "rust" },
		"python language": func(v map[string]any) { v["language"] = "python" },
		"node 24": func(v map[string]any) {
			v["payload"].(map[string]any)["profile"].(map[string]any)["node_revision"] = "24.14.0"
		},
		"node 25": func(v map[string]any) {
			v["payload"].(map[string]any)["profile"].(map[string]any)["node_revision"] = "25.0.0"
		},
		"node 27": func(v map[string]any) {
			v["payload"].(map[string]any)["profile"].(map[string]any)["node_revision"] = "27.0.0"
		},
		"node 260": func(v map[string]any) {
			v["payload"].(map[string]any)["profile"].(map[string]any)["node_revision"] = "260.0.0"
		},
		"leading zero major": func(v map[string]any) {
			v["payload"].(map[string]any)["profile"].(map[string]any)["node_revision"] = "026.0.0"
		},
		"leading zero minor": func(v map[string]any) {
			v["payload"].(map[string]any)["profile"].(map[string]any)["node_revision"] = "26.01.0"
		},
		"prerelease": func(v map[string]any) {
			v["payload"].(map[string]any)["profile"].(map[string]any)["node_revision"] = "26.1.0-rc.1"
		},
		"short semver": func(v map[string]any) {
			v["payload"].(map[string]any)["profile"].(map[string]any)["node_revision"] = "26.1"
		},
		"empty revision": func(v map[string]any) {
			v["payload"].(map[string]any)["profile"].(map[string]any)["node_revision"] = ""
		},
		"payload revision 2": func(v map[string]any) { v["payload"].(map[string]any)["revision"] = float64(2) },
		"prep hash mismatch": func(v map[string]any) { v["payload"].(map[string]any)["preparation_sha256"] = strings.Repeat("11", 32) },
		"decl hash mismatch": func(v map[string]any) { v["payload"].(map[string]any)["declaration_sha256"] = strings.Repeat("11", 32) },
		"exec image mismatch": func(v map[string]any) {
			v["payload"].(map[string]any)["profile"].(map[string]any)["execution_image"] = "sha256:" + strings.Repeat("c", 64)
		},
		"policy mismatch": func(v map[string]any) {
			v["payload"].(map[string]any)["profile"].(map[string]any)["policy_revision"] = "deno-native-v2"
		},
		"profile os mismatch":   func(v map[string]any) { v["payload"].(map[string]any)["profile"].(map[string]any)["os"] = "darwin" },
		"profile arch mismatch": func(v map[string]any) { v["payload"].(map[string]any)["profile"].(map[string]any)["arch"] = "arm64" },
		"bad prep image prefix": func(v map[string]any) {
			v["payload"].(map[string]any)["profile"].(map[string]any)["preparation_image"] = strings.Repeat("a", 64)
		},
		"bad prep image digest": func(v map[string]any) {
			v["payload"].(map[string]any)["profile"].(map[string]any)["preparation_image"] = "sha256:short"
		},
		"unknown profile field": func(v map[string]any) {
			v["payload"].(map[string]any)["profile"].(map[string]any)["target"] = "x86_64-unknown-linux-gnu"
		},
		"unknown payload field": func(v map[string]any) { v["payload"].(map[string]any)["extra"] = true },
		"one object": func(v map[string]any) {
			p := v["payload"].(map[string]any)
			p["objects"] = p["objects"].([]any)[:1]
		},
		"three objects": func(v map[string]any) {
			p := v["payload"].(map[string]any)
			h := strings.Repeat("9", 64)
			p["objects"] = append(p["objects"].([]any), map[string]any{"role": "extra", "name": h + ".blob", "bytes": float64(1), "sha256": h})
		},
		"swapped roles": func(v map[string]any) {
			objs := v["payload"].(map[string]any)["objects"].([]any)
			objs[0].(map[string]any)["role"] = "archive"
			objs[1].(map[string]any)["role"] = "record"
		},
		"zero record bytes": func(v map[string]any) {
			v["payload"].(map[string]any)["objects"].([]any)[0].(map[string]any)["bytes"] = float64(0)
		},
		"record too large": func(v map[string]any) {
			v["payload"].(map[string]any)["objects"].([]any)[0].(map[string]any)["bytes"] = float64(8*1024*1024 + 1)
		},
		"archive too large": func(v map[string]any) {
			v["payload"].(map[string]any)["objects"].([]any)[1].(map[string]any)["bytes"] = float64(128*1024*1024 + 1)
		},
		"name mismatch": func(v map[string]any) {
			v["payload"].(map[string]any)["objects"].([]any)[0].(map[string]any)["name"] = "wrong.blob"
		},
		"duplicate object name": func(v map[string]any) {
			objs := v["payload"].(map[string]any)["objects"].([]any)
			objs[1].(map[string]any)["name"] = objs[0].(map[string]any)["name"]
			objs[1].(map[string]any)["sha256"] = objs[0].(map[string]any)["sha256"]
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			v := nativeNodeMap("javascript", "amd64", "26.1.0")
			mutate(v)
			raw := nativeRehash(t, v)
			_, err := ParseNativeSandboxBundle(raw, v["digest"].(string))
			require.ErrorIs(t, err, ErrContentRejected)
		})
	}
	t.Run("unrehashed node_revision change", func(t *testing.T) {
		v := nativeNodeMap("javascript", "amd64", "26.0.0")
		_ = nativeRehash(t, v)
		v["payload"].(map[string]any)["profile"].(map[string]any)["node_revision"] = "26.1.0"
		raw, err := sandboxJSON(v)
		require.NoError(t, err)
		_, err = ParseNativeSandboxBundle(raw, v["digest"].(string))
		require.ErrorIs(t, err, ErrContentRejected)
	})
}
