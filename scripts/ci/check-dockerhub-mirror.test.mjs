// Scenarios for check-dockerhub-mirror.mjs (#4000).

import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

import { poolEmptyImage } from "./check-runner-routing.mjs";
import {
  BUILDKITD_CONFIG_INLINE,
  MIRROR_ACTION,
  check,
  isBareDockerHub,
  main,
  mirrored,
  poolProblems,
  registryOf,
} from "./check-dockerhub-mirror.mjs";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..");
const CHECKOUT = { uses: "actions/checkout@v7" };
const MIRROR_STEP = { uses: MIRROR_ACTION };
const BUILDX = { uses: "docker/setup-buildx-action@v4", with: { "buildkitd-config-inline": BUILDKITD_CONFIG_INLINE } };

function tree(files = {}) {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "dockerhub-mirror-"));
  for (const [name, text] of Object.entries(files)) {
    fs.mkdirSync(path.dirname(path.join(root, name)), { recursive: true });
    fs.writeFileSync(path.join(root, name), text);
  }
  return root;
}

const run = (job, { actions = {}, root = tree() } = {}) => check({ root, workflows: { "w.yml": { jobs: { j: job } } }, actions });
const errors = (job, opts) => run(job, opts).errors;

test("Docker Hub references are told apart from every other registry", () => {
  for (const ref of ["postgres:18", "library/postgres:18", "qdrant/qdrant:v1.19.2", "docker.io/library/postgres:18", "index.docker.io/x/y", "kindest/node:v1.37.0@sha256:abc", "debian:trixie-slim@sha256:${D}"]) {
    assert.equal(isBareDockerHub(ref), true, ref);
  }
  for (const ref of ["mirror.gcr.io/library/postgres:18", "ghcr.io/elitea-ng/buildkit@sha256:x", "quay.io/openbao/openbao:2.4.1", "localhost:5000/x:y", "mcr.microsoft.com/playwright:v${V}-noble", "", "${{ matrix.image }}", "$IMAGE", "${REF}"]) {
    assert.equal(isBareDockerHub(ref), false, ref);
  }
  assert.equal(registryOf("registry:5000/x"), "registry:5000");
});

test("the mirror spelling puts official images under library/", () => {
  assert.equal(mirrored("postgres:18"), "mirror.gcr.io/library/postgres:18");
  assert.equal(mirrored("docker.io/library/postgres:18"), "mirror.gcr.io/library/postgres:18");
  assert.equal(mirrored("qdrant/qdrant:v1.19.2"), "mirror.gcr.io/qdrant/qdrant:v1.19.2");
});

test("a bare services image fails, plain or inside the pool-empty expression (the 2026-12-16 failure)", () => {
  for (const image of ["postgres:18", poolEmptyImage("postgres:18")]) {
    const got = errors({ "runs-on": "ubuntu-latest", services: { postgres: { image } }, steps: [CHECKOUT] });
    assert.equal(got.length, 1, image);
    assert.match(got[0], /service postgres image postgres:18 pulls from Docker Hub.*mirror\.gcr\.io\/library\/postgres:18/);
  }
});

test("a mirrored or non-Docker-Hub services image passes; an opaque expression does not", () => {
  for (const image of ["mirror.gcr.io/library/postgres:18", poolEmptyImage("mirror.gcr.io/library/nats:2.12.0-alpine"), "quay.io/openbao/openbao:2.4.1"]) {
    assert.deepEqual(errors({ services: { s: { image } }, steps: [] }), [], image);
  }
  assert.match(errors({ services: { s: { image: "${{ matrix.db }}" } }, steps: [] }).join(), /cannot see through/);
});

test("a job container and a docker:// step name the mirror too", () => {
  assert.match(errors({ container: "node:26", steps: [] }).join(), /container image node:26/);
  assert.match(errors({ container: { image: "node:26" }, steps: [] }).join(), /container image node:26/);
  assert.deepEqual(errors({ container: { image: "mirror.gcr.io/library/node:26" }, steps: [] }), []);
  assert.match(errors({ steps: [{ uses: "docker://alpine:3" }] }).join(), /docker:\/\/ image alpine:3/);
});

test("every buildx builder carries the mirror, in a workflow or a composite action", () => {
  assert.match(errors({ steps: [{ uses: "docker/setup-buildx-action@v4" }] }).join(), /builds without the Docker Hub mirror/);
  assert.match(errors({ steps: [{ uses: "docker/setup-buildx-action@v4", with: { "buildkitd-config-inline": '[registry."ghcr.io"]\n  mirrors = ["mirror.gcr.io"]\n' } }] }).join(), /without the Docker Hub mirror/);
  assert.deepEqual(errors({ steps: [BUILDX] }), []);
  const actions = { ".github/actions/b": { runs: { using: "composite", steps: [{ uses: "docker/setup-buildx-action@v4" }] } } };
  assert.match(check({ root: tree(), workflows: {}, actions }).errors.join(), /^\.github\/actions\/b: step 1/);
});

test("a job that pulls through the daemon must run the mirror action first, unconditionally", () => {
  const docker = { name: "pull", run: "docker pull postgres:18" };
  assert.match(errors({ steps: [CHECKOUT, docker] }).join(), /step 2 \(pull\) runs `docker pull postgres:18`, but the job never runs/);
  assert.match(errors({ steps: [CHECKOUT, docker, MIRROR_STEP] }).join(), /before step 3 runs .*move the mirror step up/);
  assert.match(errors({ steps: [CHECKOUT, { ...MIRROR_STEP, if: "always()" }, docker] }).join(), /must run unconditionally/);
  const ok = run({ steps: [CHECKOUT, MIRROR_STEP, docker] });
  assert.deepEqual(ok.errors, []);
  assert.deepEqual(ok.daemonJobs, ["w.yml j"]);
});

test("each way a step reaches the daemon is recognised", () => {
  const steps = [
    { run: "docker compose -f deploy/x.yml up -d" },
    { run: "set -e\n  x=$(docker run --rm img true)" },
    { run: "docker build -t x ." },
    { run: "docker-compose up" },
    { run: "kind load docker-image x" },
    { run: "docker buildx bake -f docker-bake.hcl" },
    { uses: "docker/build-push-action@v7" },
    { uses: "docker/bake-action@v7" },
    { uses: "helm/kind-action@v1", with: { node_image: "mirror.gcr.io/kindest/node:v1@sha256:x" } },
    { run: "bash ./e2e.sh", env: { COMPOSE_BIN: "docker compose" } },
  ];
  for (const step of steps) assert.match(errors({ steps: [CHECKOUT, step] }).join(), /never runs/, JSON.stringify(step));
  assert.match(errors({ env: { KIND_ENGINE: "docker" }, steps: [CHECKOUT, { run: "bash x.sh" }] }).join(), /job's docker COMPOSE_BIN/);
});

test("commands that pull nothing through the daemon are not daemon steps", () => {
  for (const step of [
    { run: "docker login ghcr.io -u x --password-stdin" },
    { run: "docker buildx imagetools inspect ghcr.io/x" },
    { run: "docker buildx bake --print > /dev/null" },
    { run: "# docker pull postgres:18 (a comment)" },
    { run: "cat deploy/docker-compose.yml" },
    { run: "kind=$(grep -m1 '^kind:' f)" },
  ]) {
    assert.deepEqual(run({ steps: [CHECKOUT, step] }).daemonJobs, [], JSON.stringify(step));
  }
  // After setup-buildx, a buildx build runs on the mirrored builder (rule 2), not the daemon.
  for (const step of [{ uses: "docker/build-push-action@v7" }, { run: "docker buildx bake -f docker-bake.hcl" }]) {
    assert.deepEqual(run({ steps: [CHECKOUT, BUILDX, step] }).daemonJobs, [], JSON.stringify(step));
  }
});

test("a local composite action and a repo script carry their docker use to the job", () => {
  const actions = {
    ".github/actions/pulls": { runs: { using: "composite", steps: [{ run: "echo hi" }, { run: "docker compose pull" }] } },
    ".github/actions/self-mirrored": { runs: { using: "composite", steps: [MIRROR_STEP, { run: "docker pull x" }] } },
  };
  assert.match(errors({ steps: [CHECKOUT, { uses: "./.github/actions/pulls" }] }, { actions }).join(), /uses \.\/\.github\/actions\/pulls, which runs `docker compose pull`/);
  assert.deepEqual(run({ steps: [CHECKOUT, { uses: "./.github/actions/self-mirrored" }] }, { actions }).daemonJobs, []);

  const root = tree({
    "scripts/stack.sh": 'set -e\n. "$(dirname "$0")/lib/engine.sh"\n',
    "scripts/lib/engine.sh": '"$COMPOSE_BIN" up -d\n',
    "scripts/lists.sh": 'expect "deploy/scripts/stack.sh"\nfiles="scripts/stack.sh"\n',
  });
  assert.match(errors({ steps: [CHECKOUT, { run: "bash scripts/stack.sh up" }] }, { root }).join(), /runs scripts\/stack\.sh, which pulls through the daemon/);
  assert.match(errors({ steps: [CHECKOUT, { run: 'bash "${GITHUB_WORKSPACE}/scripts/stack.sh"' }] }, { root }).join(), /scripts\/stack\.sh/);
  // A script that only NAMES another (a path list, a test table) does not run it.
  assert.deepEqual(run({ steps: [CHECKOUT, { run: "bash scripts/lists.sh" }] }, { root }).daemonJobs, []);
});

test("a node or Python script that runs docker carries it to the job, docker.io/ prefix or not (#4000 helm-lint)", () => {
  const root = tree({
    // otel-collector-mtls.mjs: a container-CLI variable that defaults to docker, then `run docker.io/...`.
    "scripts/ci/otel.mjs": 'const CLI = process.env.OTEL_MTLS_CONTAINER_CLI || "docker";\nspawnSync(CLI, ["run", "docker.io/otel/opentelemetry-collector-contrib:0.166.0"]);\n',
    "scripts/runtime/probe.py": 'subprocess.run(["docker", "compose", "-f", "x.yml", "up"])\n',
    // Quoting a command in a message, or in a test fixture, runs nothing.
    "scripts/ci/message.mjs": 'report.fail(where, "a `docker buildx bake` run inherits the cache");\n// docker run x\n',
    "scripts/ci/fixture.test.mjs": 'spawnSync("docker", ["run", "x"]);\n',
  });
  for (const run of ["node scripts/ci/otel.mjs", "python3 scripts/runtime/probe.py"]) {
    assert.match(errors({ steps: [CHECKOUT, { run }] }, { root }).join(), /which pulls through the daemon, but the job never runs/, run);
  }
  for (const run of ["node scripts/ci/message.mjs", "node --test scripts/ci/fixture.test.mjs"]) {
    assert.deepEqual(run_({ steps: [CHECKOUT, { run }] }, root).daemonJobs, [], run);
  }
  // An explicit docker.io/ reference is a Docker Hub pull like any other: the daemon mirror covers it, and
  // the job without that mirror fails.
  assert.match(errors({ steps: [CHECKOUT, { run: "docker run --rm docker.io/otel/opentelemetry-collector-contrib:0.166.0 validate" }] }).join(), /never runs/);
  assert.equal(isBareDockerHub("docker.io/otel/opentelemetry-collector-contrib:0.166.0"), true);
});

const run_ = (job, root) => run(job, { root });

test("kind's node image is named through the mirror", () => {
  assert.match(errors({ steps: [CHECKOUT, MIRROR_STEP, { uses: "helm/kind-action@v1" }] }).join(), /kind's default node image from Docker Hub/);
  assert.match(errors({ steps: [CHECKOUT, MIRROR_STEP, { uses: "helm/kind-action@v1", with: { node_image: "kindest/node:v1.37.0" } }] }).join(), /kindest\/node/);
  assert.deepEqual(errors({ steps: [CHECKOUT, MIRROR_STEP, { uses: "helm/kind-action@v1", with: { node_image: "mirror.gcr.io/kindest/node:v1.37.0@sha256:x" } }] }), []);
});

test("the eng-runner pool's own images never come from Docker Hub", () => {
  const root = tree({
    "values.yaml": "containers:\n  - name: runner\n    image: ghcr.io/actions/actions-runner:latest # ok\n  - name: sidecar\n    image: busybox:1\n",
    "Containerfile": "FROM mcr.microsoft.com/playwright:v${V}-noble@${D} AS playwright\nFROM playwright\nFROM scratch\nFROM debian:trixie-slim\n",
  });
  assert.deepEqual(poolProblems(root, ["values.yaml", "Containerfile"]), [
    "values.yaml:5: busybox:1 comes from Docker Hub; the eng-runner pool's images come from ghcr.io or mcr.microsoft.com",
    "Containerfile:4: debian:trixie-slim comes from Docker Hub; the eng-runner pool's images come from ghcr.io or mcr.microsoft.com",
  ]);
  assert.match(poolProblems(root, ["gone.yaml"]).join(), /gone\.yaml: missing/);
});

test("too few workflows, daemon jobs or builders fails rather than passes", () => {
  const lines = [];
  assert.equal(main({ root: ROOT, err: (l) => lines.push(l), out: () => {}, minimumWorkflows: 10_000, minimumDaemonJobs: 10_000, minimumBuildx: 10_000 }), 1);
  assert.match(lines.join("\n"), /expected at least 10000 — the reader stopped/);
  assert.match(lines.join("\n"), /daemon.*expected at least 10000/);
  assert.match(lines.join("\n"), /setup-buildx-action step\(s\), expected at least 10000/);
});

test("this repository holds the rule", () => {
  const lines = [];
  assert.equal(main({ root: ROOT, err: (l) => lines.push(l), out: () => {} }), 0, lines.join("\n"));
});
