#!/usr/bin/env bash
# check-rust-toolchain-test.sh — the Rust toolchain gate is proved red.
#
# Each case copies the tracked files the gate reads into a throwaway git tree,
# breaks ONE thing, and requires check-rust-toolchain.sh to fail with the
# message that names it. A gate that cannot be shown to fail measures nothing.
# The first case is the unbroken copy, which must pass: otherwise every red
# below could be the copy, not the breakage.
#
#   bash scripts/ci/check-rust-toolchain-test.sh
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
GATE="${REPO_ROOT}/scripts/ci/check-rust-toolchain.sh"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/rust-toolchain-gate.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT

# The inputs the gate reads, from the real tree.
inputs="$(cd "$REPO_ROOT" && git ls-files --cached --others --exclude-standard \
  'rust-toolchain.toml' '*/rust-toolchain.toml' '*Containerfile*' '*Dockerfile*' '*.hcl' '*Cargo.toml'
  # Assertion (e) scans the tracked tree for release literals; copy the files
  # that carry them (and so would carry a new one in the same place).
  git grep -lE 'rust_revision|Profile\.Rust|RUST_RELEASE|release: [0-9]|rustc [0-9]' -- ':!*.md' ':!*.lock' ':!*/vendor/*' ':!scripts/ci/*')"
[ -n "$inputs" ] || { echo "ERROR: found no gate inputs to copy" >&2; exit 1; }

passed=0
failed=0

fresh() {
  rm -rf "$WORK/tree"
  mkdir -p "$WORK/tree"
  (cd "$REPO_ROOT" && printf '%s\n' "$inputs" | while IFS= read -r f; do
    mkdir -p "$WORK/tree/$(dirname "$f")"
    cp "$f" "$WORK/tree/$f"
  done)
  git -C "$WORK/tree" init -q
  git -C "$WORK/tree" add -A
}

# expect <name> <pass|fail> <message substring or ''>
expect() {
  local name="$1" want="$2" needle="$3" output status
  set +e
  output="$(RUST_TOOLCHAIN_ROOT="$WORK/tree" bash "$GATE" 2>&1)"
  status=$?
  set -e
  if [ "$want" = pass ] && [ "$status" -eq 0 ]; then
    echo "ok   ${name}"; passed=$((passed + 1)); return
  fi
  if [ "$want" = fail ] && [ "$status" -ne 0 ] && printf '%s' "$output" | grep -qF -- "$needle"; then
    echo "ok   ${name}"; passed=$((passed + 1)); return
  fi
  echo "FAIL ${name}: wanted ${want} (message: ${needle:-none}), got exit ${status}:" >&2
  printf '%s\n' "$output" | tail -8 | sed 's/^/       /' >&2
  failed=$((failed + 1))
}

put() { # put <file> <content printf format>: write and stage a file in the copy
  mkdir -p "$WORK/tree/$(dirname "$1")"
  printf '%b' "$2" > "$WORK/tree/$1"
  git -C "$WORK/tree" add -A
}

edit() { # edit <file> <sed expression>
  sed -i.bak -E "$2" "$WORK/tree/$1" && rm -f "$WORK/tree/$1.bak"
  git -C "$WORK/tree" add -A
}

fresh; expect "the unbroken tree passes" pass ""

# (a) toolchain files
fresh; edit services/elitea-vector/rust-toolchain.toml 's/1\.99\.1/1.96.0/'
expect "(a) a subtree channel that differs" fail "services/elitea-vector/rust-toolchain.toml: channel 1.96.0"
fresh; edit libs/rust/rust-toolchain.toml 's/^channel.*$/# channel removed/'
expect "(a) a subtree file with no channel" fail "libs/rust/rust-toolchain.toml: read no"
fresh; git -C "$WORK/tree" rm -qf rust-toolchain.toml
expect "(a)(d) no root pin" fail "rust-toolchain.toml is missing at the repository root"
fresh; edit rust-toolchain.toml 's/1\.99\.1/stable/'
expect "(a)(d) a root pin that is not an exact version" fail "read no exact"
fresh; git -C "$WORK/tree" rm -qf services/elitea-vector/rust-toolchain.toml services/elitea-doc-extractor/rust-toolchain.toml
expect "(a)(d) toolchain files below the floor" fail "rust-toolchain file(s), expected at least"

# (b) images
fresh; edit services/elitea-vector/Containerfile 's/^FROM rust:1\.99\.1-trixie@sha256:[0-9a-f]+ AS toolchain/FROM rust:1.99.1-trixie AS toolchain/'
expect "(b) an image without the digest" fail "services/elitea-vector/Containerfile:36: rust:1.99.1-trixie, expected"
fresh; edit services/elitea-worker-rust/Containerfile 's/^FROM rust:1\.99\.1-trixie@/FROM rust:1.96.0-trixie@/'
expect "(b) an image on another version" fail "rust:1.96.0-trixie@"
fresh; edit services/elitea-doc-extractor/Containerfile 's/@sha256:767c7159[0-9a-f]+ AS runtime-libraries/@sha256:0000000000000000000000000000000000000000000000000000000000000000 AS runtime-libraries/'
# The stage's line comes from the file's content, not a fixed number: a comment
# edit above it must not break this case.
runtime_libraries_line="$(grep -n ' AS runtime-libraries$' "$WORK/tree/services/elitea-doc-extractor/Containerfile" | cut -d: -f1)"
expect "(b) a runtime-libraries stage with another digest" fail "services/elitea-doc-extractor/Containerfile:${runtime_libraries_line}:"
fresh; edit services/elitea-code-runner/Containerfile 's/^FROM rust:[^ ]+ AS builder/FROM rust:1.99.1-bookworm AS builder/'
expect "(b) another Debian variant" fail "rust:1.99.1-bookworm"
fresh; edit services/elitea-vector/Containerfile 's/^FROM rust:[^ ]+ AS toolchain/FROM docker.io\/library\/rust:1.96-trixie AS toolchain/'
expect "(b) a docker.io/library/ prefixed image" fail "docker.io/library/rust:1.96-trixie, expected exactly"
fresh; edit services/elitea-vector/Containerfile 's/^FROM rust:[^ ]+ AS toolchain/FROM index.docker.io\/library\/rust:1.99.1-trixie@sha256:767c71592f7d1f3f242292000f8efd4e67b6732363da176772f4d220332e264f AS toolchain/'
expect "(b) an index.docker.io/ prefix, even with the right tag and digest" fail "index.docker.io/library/rust:1.99.1-trixie@"
fresh; edit services/elitea-vector/Containerfile 's/^FROM rust:[^ ]+ AS toolchain/FROM library\/rust:1.99.1-trixie AS toolchain/'
expect "(b) a library/ namespace without a registry" fail "library/rust:1.99.1-trixie, expected exactly"
fresh; edit services/elitea-vector/Containerfile 's/^FROM rust:[^ ]+ AS toolchain/FROM rust AS toolchain/'
expect "(b) an untagged image" fail "services/elitea-vector/Containerfile:36: rust, expected exactly"
fresh; edit services/elitea-vector/Containerfile 's/^FROM rust:[^ ]+ AS toolchain/FROM rust@sha256:767c71592f7d1f3f242292000f8efd4e67b6732363da176772f4d220332e264f AS toolchain/'
expect "(b) a digest-only image" fail "services/elitea-vector/Containerfile:36: rust@sha256:767c7159"
fresh; edit services/elitea-vector/Containerfile 's#^FROM rust:[^ ]+ AS toolchain#FROM --platform=linux/amd64 rust:1.96-trixie AS toolchain#'
expect "(b) FROM --platform= before the image" fail "rust:1.96-trixie, expected exactly"
fresh; edit services/elitea-code-runner/Containerfile 's#^COPY adapters/rust ./adapters/rust#COPY --from=rust:1.96-trixie /usr/local/cargo/bin/cargo /tmp/cargo\nCOPY adapters/rust ./adapters/rust#'
expect "(b) a COPY --from= image" fail "rust:1.96-trixie, expected exactly"
fresh; printf 'target "x" {\n  contexts = { toolchain = "docker-image://rust:1.96-trixie" }\n}\n' > "$WORK/tree/deploy/ci/extra.hcl"; git -C "$WORK/tree" add -A
expect "(b) a bake docker-image:// context" fail "deploy/ci/extra.hcl:2: rust:1.96-trixie"
fresh; put services/elitea-vector/Containerfile.extra 'FROM \\\n    rust:1.96-trixie AS b\n'
expect "(b) FROM with the image on a continuation line" fail "services/elitea-vector/Containerfile.extra:1: rust:1.96-trixie"
fresh
# shellcheck disable=SC2016 # ${...} is Dockerfile text for the gate to resolve, not shell
put services/elitea-vector/Containerfile.extra 'ARG RUST_IMAGE=rust:1.96-trixie\nFROM ${RUST_IMAGE} AS b\n'
expect "(b) an ARG default used in FROM" fail "services/elitea-vector/Containerfile.extra:2: rust:1.96-trixie"
fresh
# shellcheck disable=SC2016 # ${...} is Dockerfile text for the gate to resolve, not shell
put services/elitea-vector/Containerfile.extra 'ARG BASE\nFROM ${BASE:-rust:1.96-trixie} AS b\n'
expect "(b) a \${VAR:-default} in FROM" fail "Containerfile.extra:2: rust:1.96-trixie"
fresh; put services/elitea-vector/Containerfile.extra 'FROM scratch\nRUN --mount=type=cache,from=rust:1.96-trixie,target=/x true\n'
expect "(b) RUN --mount=...,from=" fail "Containerfile.extra:2: rust:1.96-trixie"
fresh; put services/elitea-vector/Containerfile.extra 'FROM mirror.gcr.io/library/rust:1.99.1-trixie AS b\n'
expect "(b) a mirror.gcr.io prefix" fail "mirror.gcr.io/library/rust:1.99.1-trixie, expected exactly"
fresh; put services/elitea-vector/Containerfile.extra 'FROM public.ecr.aws/docker/library/rust:1.99.1-trixie AS b\n'
expect "(b) a public.ecr.aws prefix" fail "public.ecr.aws/docker/library/rust:1.99.1-trixie"
fresh; put services/elitea-vector/Containerfile.extra 'FROM ghcr.io/someone/rust:1.99.1-trixie AS b\n'
expect "(b) another registry's rust" fail "ghcr.io/someone/rust:1.99.1-trixie"
fresh; put deploy/docker-compose.extra.yml 'services:\n  build:\n    image: docker.io/library/rust:1.96-trixie\n'
expect "(b) a compose image: key" fail "deploy/docker-compose.extra.yml:3: docker.io/library/rust:1.96-trixie"
fresh; put .github/workflows/extra.yml 'on: push\njobs:\n  j:\n    runs-on: ubuntu-latest\n    container:\n      image: rust:1.96\n    steps:\n      - run: true\n'
expect "(b) a workflow container image" fail ".github/workflows/extra.yml:6: rust:1.96"
fresh; put .github/workflows/extra.yml 'on: push\njobs:\n  j:\n    runs-on: ubuntu-latest\n    container: rust:1.96\n    steps:\n      - run: true\n'
expect "(b) a workflow container: shorthand" fail ".github/workflows/extra.yml:5: rust:1.96"
fresh; put deploy/helm/elitea/templates/extra.yaml 'spec:\n  template:\n    spec:\n      containers:\n        - name: b\n          image: {{ .Values.x | default "rust:1.96-trixie" }}\n          {{- if .Values.y }}\n        - image: "rust:1.96-trixie"\n          {{- end }}\n'
expect "(b) a Helm template that does not parse is read line by line" fail "deploy/helm/elitea/templates/extra.yaml:8: rust:1.96-trixie"
fresh; put deploy/docker-compose.extra.yml 'services:\n  a:\n    image: debian:trixie\n---\nservices:\n  b:\n    image: rust:1.96\n'
expect "(b) the second document of a multi-document file" fail "deploy/docker-compose.extra.yml:7: rust:1.96"
fresh; put services/new-service/Containerfile 'FROM rust:1.99.1-trixie@sha256:767c71592f7d1f3f242292000f8efd4e67b6732363da176772f4d220332e264f AS builder\n'
expect "(b) a NEW file with a correct rust image must be listed" fail "services/new-service/Containerfile: references the rust image (1x) but is not in RUST_IMAGE_FILES"
fresh; edit services/elitea-vector/Containerfile 's/^FROM rust:[^ ]+ AS runtime-libraries/FROM debian:trixie AS runtime-libraries/'
expect "(b) a listed file that lost a rust reference" fail "services/elitea-vector/Containerfile: found 1 rust image reference(s), expected at least 2"
fresh; edit services/elitea-vector/Containerfile 's/^FROM rust:([^ ]+) AS toolchain$/FROM rust:\1 AS rust/; s/^FROM toolchain AS/FROM rust AS/'; printf 'COPY --from=rust /x /y\nFROM rust AS again\n' >> "$WORK/tree/services/elitea-vector/Containerfile"; git -C "$WORK/tree" add -A
expect "(b) a stage named rust is a stage, not an image" pass ""
fresh; put deploy/docker-compose.extra.yml 'services:\n  a:\n    image: docker.io/rustfs/rustfs:1.0.0\n  b:\n    image: ghcr.io/elitea-ng/elitea-rustfs:1\n  c:\n    image: trust:1\n  d:\n    image: ghcr.io/elitea-ng/elitea-worker-rust:standalone\n'
expect "(b) rustfs, elitea-rustfs, trust and elitea-worker-rust are not rust" pass ""
fresh; for f in services/elitea-vector/Containerfile services/elitea-inventory-engine/Containerfile; do edit "$f" 's/^FROM rust:/FROM docker.io\/library\/rustlang:/'; done
expect "(b)(d) image references below the floor" fail "services/elitea-inventory-engine/Containerfile: found 0 rust image reference(s), expected at least 2"

# (c) MSRV
fresh; edit services/elitea-vector/Cargo.toml 's/^rust-version = "1\.99"/rust-version = "1.98"/'
expect "(c) a crate with another MSRV" fail "services/elitea-vector/Cargo.toml: rust-version 1.98 (stated)"
fresh; edit libs/rust/Cargo.toml 's/^rust-version = "1\.99"/rust-version = "1.98"/'
expect "(c) the workspace MSRV moves under its members" fail "libs/rust/agent-runtime/Cargo.toml: rust-version 1.98 (inherited"
fresh; edit services/elitea-worker-rust/Cargo.toml '/^rust-version/d'
expect "(c)(d) a crate with no rust-version" fail "services/elitea-worker-rust/Cargo.toml: no readable rust-version"
fresh; edit libs/rust/vendor/leiden-rs/Cargo.toml 's/^rust-version = "[^"]*"/rust-version = "1.100"/'
expect "(c) a vendored crate above the pin" fail "libs/rust/vendor/leiden-rs/Cargo.toml: vendored crate needs rust 1.100"
fresh; edit libs/rust/vendor/zavora-slide/Cargo.toml '/^rust-version/d'
expect "(c)(d) a vendored crate with no rust-version" fail "libs/rust/vendor/zavora-slide/Cargo.toml: vendored crate with no readable"

# (e) release literals
fresh; edit services/elitea-worker-rust/src/sandbox/cargo_dependency_bundle.rs 's/rust_revision == "1\.99\.1"/rust_revision == "1.96.0"/'
expect "(e) the worker's current release states another release" fail "cargo_dependency_bundle.rs:79: toolchain release 1.96.0"
fresh; put services/elitea-main/internal/infra/storage/probe.go 'package storage\n\nvar _ = p.Profile.Rust != "1.98.0"\n'
expect "(e) Main pins an off-pin release again" fail "storage/probe.go:3: toolchain release 1.98.0"
fresh; edit scripts/runtime/rust_compiled_release_manifest.py 's/^RUST_RELEASE = "1\.99\.1"/RUST_RELEASE = "1.96.0"/'
expect "(e) the release audit states another release" fail "rust_compiled_release_manifest.py:22: toolchain release 1.96.0"
fresh; edit services/elitea-code-runner/fixtures/cargo-native-v2.json 's/"rust_revision":"1\.99\.1"/"rust_revision":"1.96.0"/'
expect "(e) a native bundle fixture records another release" fail "cargo-native-v2.json:1: toolchain release 1.96.0"
fresh; printf 'fn probe() { let _ = "rustc 1.98.0 (abc 2026-09-01)"; }\n' > "$WORK/tree/services/elitea-code-runner/new_probe.rs"; git -C "$WORK/tree" add -A
expect "(e) a NEW file with an off-pin rustc line" fail "services/elitea-code-runner/new_probe.rs:1: toolchain release 1.98.0"
fresh; put services/elitea-code-runner/probe.py "if profile['rust_revision'] == '1.98.0':\n    pass\n"
expect "(e) a single-quoted Python release" fail "services/elitea-code-runner/probe.py:1: toolchain release 1.98.0"
fresh; put services/elitea-code-runner/probe.yaml 'profile:\n  rust_revision: 1.98.0\n'
expect "(e) an unquoted YAML release" fail "services/elitea-code-runner/probe.yaml:2: toolchain release 1.98.0"
fresh; edit services/elitea-worker-rust/src/sandbox/cargo_dependency_bundle.rs 's/rust_revision == "1\.99\.1"/"1.98.0" == rust_revision/'
expect "(e) a reversed Rust comparison" fail "cargo_dependency_bundle.rs:79: toolchain release 1.98.0"
fresh; edit services/elitea-worker-rust/src/sandbox/cargo_dependency_bundle.rs 's/rust_revision == "1\.99\.1"/rust_revision == RUST_RELEASE/'
expect "(e) a checker literal moved to a constant (test data cannot stand in)" fail "cargo_dependency_bundle.rs: carries no toolchain release literal on its comparison line"
fresh; edit scripts/runtime/rust_compiled_release_manifest.py 's/profile\["rust_revision"\] == RUST_RELEASE/profile["rust_revision"] == OTHER/'
expect "(e) the audit stops comparing its constant" fail "rust_compiled_release_manifest.py: no longer checks"
fresh; edit services/elitea-worker-rust/src/sandbox/cargo_dependency_bundle.rs 's/^    rust_revision == "1\.99\.1"$/    revision_is(rust_revision, "1.99.1")/'
expect "(e) a validator whose literal moved out of sight" fail "cargo_dependency_bundle.rs: carries no toolchain release literal"
fresh; for f in services/elitea-worker-rust/src/sandbox/cargo_dependency_bundle.rs scripts/runtime/test_rust_compiled_release_manifest.py services/elitea-code-runner/fixtures/cargo-native-v2.json services/elitea-main/internal/infra/storage/testdata/native-cargo-v2.json services/elitea-worker-rust/src/sandbox/native-cargo-v2.json; do git -C "$WORK/tree" rm -qf "$f"; done
expect "(e)(d) release literals below the floor" fail "toolchain release literal(s), expected at least 6"

# (f) distroless runtime bases
fresh; edit services/elitea-vector/Containerfile 's/^FROM gcr\.io\/distroless\/base-nossl-debian13:nonroot@sha256:[0-9a-f]+ AS runtime-base/FROM gcr.io\/distroless\/base-nossl-debian13:nonroot AS runtime-base/'
expect "(f) a floating distroless base" fail "services/elitea-vector/Containerfile:33: gcr.io/distroless/base-nossl-debian13:nonroot, expected exactly"
fresh; edit services/elitea-worker-rust/Containerfile 's/^FROM gcr\.io\/distroless\/cc-debian13:nonroot@sha256:[0-9a-f]+ AS runtime-cc/FROM gcr.io\/distroless\/cc-debian13:nonroot@sha256:0000000000000000000000000000000000000000000000000000000000000000 AS runtime-cc/'
expect "(f) a distroless cc base on another digest" fail "gcr.io/distroless/cc-debian13:nonroot@sha256:0000"
fresh; put services/elitea-new/Containerfile 'FROM gcr.io/distroless/base-nossl-debian13:nonroot@sha256:a6d287ece9070d33e24682f426e24c95f3ee30ca5a5ffc0826d6be87aba0441b\n'; git -C "$WORK/tree" add -A
expect "(f) a new file on the distroless base" fail "services/elitea-new/Containerfile: references a distroless Rust runtime base"
fresh; put services/elitea-new/Containerfile 'FROM gcr.io/distroless/base-debian13:nonroot\n'; git -C "$WORK/tree" add -A
expect "(f) an unpinned distroless Debian base of another kind" fail "base-debian13:nonroot is a distroless Debian base with no pin"
fresh; put deploy/new-compose.yml 'services:\n  x:\n    image: gcr.io/distroless/cc-debian13:nonroot\n'; git -C "$WORK/tree" add -A
expect "(f) a floating distroless base in a YAML image" fail "deploy/new-compose.yml:3: gcr.io/distroless/cc-debian13:nonroot, expected exactly"
fresh; put services/elitea-new/Containerfile 'FROM gcr.io/distroless/static-debian13:nonroot\n'; git -C "$WORK/tree" add -A
expect "(f) distroless static is out of scope" pass ''

# (d) nothing to read
fresh; git -C "$WORK/tree" rm -qf -r --cached .
expect "(d) an empty tree is refused" fail "there is nothing to check"

total=$((passed + failed))
expected_cases="$(grep -cE '^fresh(;|$)' "$0")"
echo "${passed}/${total} gate cases behave (${expected_cases} declared)"
if [ "$failed" -ne 0 ] || [ "$total" -ne "$expected_cases" ] || [ "$total" -lt 50 ]; then
  echo "ERROR: the Rust toolchain gate did not behave in every case" >&2
  exit 1
fi
