#!/usr/bin/env bash
# e2e-lane-filter.sh — which ci-web-e2e.yml lanes a pull request reaches.
#
# Reads the pull request's changed paths on stdin, one per line, and prints
# two lines for $GITHUB_OUTPUT:
#
#   reaches-stack=true|false   the stack lanes (E2E, chat/index on Rust,
#                              DeepWiki, conformance, visual) run
#   reaches-model=true|false   the real-model lane runs
#
# A third line, reaches-handoff=true|false, says whether the pull request
# touches what the desktop <-> cloud handoff journey (the `handoff-journey`
# lane, ADR-0034) exercises: the desktop host's handoff code, the shared
# crates it links, Main's handoff services and routes, and the lane's own
# files. It is decided on EVERY changed path, desktop included, which the
# stack lanes skip: a change to apps/elitea-desktop/src-tauri/src/handoff*.rs
# must still reach the one lane that runs that code against a real Main.
#
# A fourth line, reaches-sandbox=true|false, says whether the pull request
# touches what the `code-sandbox` lane (#2206, #2208) exercises: the agent
# `run_code` tool against the real Docker code sandbox. Its subjects are the
# worker, the agent runtime, the runner images and the supervisor, the sandbox
# compose files and their material script, the lane's journeys and wrapper.
# It is decided on every changed path, and an empty list reaches it.
#
# A fifth line, reaches-webkit=true|false, says whether the pull request can
# change what the WEBKIT legs observe: the web app's source, the E2E harness and
# its Playwright config, the package set (Playwright's own version), the shared
# client package the app compiles, and this filter and workflow. A change to the
# backend, a Rust crate or the chart does not change how WebKit lays out the app,
# and chromium still runs the same journeys against it; the nightly run on main
# runs the webkit legs unconditionally (`reaches-webkit` is true off a pull
# request), so a WebKit-only regression from such a change is caught there.
# Decided on every changed path, and an empty list reaches it.
#
# ── WHAT IS SKIPPED, AND WHY EACH IS SAFE ───────────────────────────────────
#
# Measured 2026-10-20: Web E2E ran on 97% of pull-request SHAs, because its
# `paths:` names whole trees (`deploy/**`, `apps/elitea-web/**`, every
# service) and a README or a chart edit under them starts six stack lanes. A
# changed path is OUTSIDE the stack, and does not count, when it is:
#
#   deploy/helm/**     the chart. No stack lane renders it; helm-lint.yml and
#                      helm-install-smoke.yml do. EXCEPT every path under it
#                      that a deploy/*.yml compose file references (today
#                      ./helm/elitea/files/nats-bootstrap.sh, bind-mounted
#                      by the standalone stacks). That list is READ from the
#                      compose files on every run, never written here, so a
#                      new bind mount reaches the stack without editing this.
#   apps/elitea-desktop/**
#                      the Tauri host. No stack lane runs it, nothing under
#                      apps/elitea-web or deploy imports it; ci-desktop.yml
#                      builds it.
#   apps/elitea-docs/**
#                      the docs site (Astro Starlight). No journey exercises
#                      it and nothing in the stack imports it; ci-docs.yml
#                      builds and checks it. The web image copies its static
#                      output, which changes no behaviour a lane observes.
#   *.md at the repository root, or under docs/ or .github/
#                      prose. NOT a .md anywhere else: services/** and
#                      libs/** embed some (`//go:embed templates/README.md`
#                      in elitea-main's brandpackage), apps/elitea-web imports
#                      some with `?raw`, and fixtures are test input.
#
# NOT skipped, with the reason:
#   apps/elitea-web/src/entries/desktop/**  the main app imports from it
#       (useLocalCodingAgent.ts imports its .md with `?raw`).
#
# Anything else reaches the stack. An EMPTY list (a failed diff, an empty pull
# request) reaches everything: "nothing changed" must never read as "nothing
# to test". scripts/ci/e2e-lane-filter-test.sh drives every arm.
#
# COMPOSE_DIR (default deploy) is where the compose files are read; the test
# points it at a fixture.
set -euo pipefail

SKIP_TREE='^(deploy/helm/|apps/elitea-desktop/|apps/elitea-docs/)'
# A .md is prose only here: the repository root, docs/, .github/.
MD_PROSE='^([^/]+|docs/.+|\.github/.+)\.md$'
COMPOSE_DIR="${COMPOSE_DIR:-deploy}"

# What the handoff journey runs, in the desktop and in Main. Keep it a
# superset of the files the lane builds and runs from: the whole desktop host
# crate (not just handoff*.rs), every shared Rust crate it links, the stack
# wrapper, compose files and image actions the lane brings up,
# and Main's handoff packages. It is only ever too wide, never too narrow, because a miss is a lane that stops gating.
HANDOFF='^('\
'apps/elitea-desktop/src-tauri/|'\
'libs/(rust|proto)/|rust-toolchain\.toml$|scripts/ci/assert-rust-toolchain\.sh$|'\
'apps/elitea-web/scripts/lib/(compose-detect|stack-backend)\.sh$|'\
'deploy/native/|scripts/e2e/|'\
'deploy/(scripts/(standalone-stack|handoff-live)\.sh|scripts/lib/|docker-compose\.(standalone-full|standalone-rust-agent|handoff-live)\.yml)|'\
'\.github/(actions/(stack-images|build-stack-images|pull-stack-images)/|workflows/ci-(web-e2e|web-e2e-native|build-once)\.yml)|'\
'scripts/ci/(e2e-lane-filter|stack-image)|'\
'services/elitea-main/(cmd/handoff-live-cloudturn/|migrations/|'\
'internal/(application/(workspacehandoff|workspacestore|workspacechanges|workspaceruntime|workspaceexecutor|nativeauth)/|'\
'api/v2/workspacehandoff|nativeauth|transport/runtimegrpc/workspace|platformconfig/|infra/db/repos/workspace_))'\
')'

# What the code-sandbox lane runs. Only ever too wide, never too narrow: a miss
# is a lane that stops gating.
SANDBOX='^('\
'services/(elitea-worker-rust|elitea-code-runner)/|'\
'libs/(rust|proto)/|rust-toolchain\.toml$|'\
'services/elitea-main/(internal/(runtimecomposition|domain/codesandbox|api/v2/toolkits)/|cmd/elitea-main/)|ci/|\\.github/actions/(npm-cache|go-cache)/|'\
'deploy/(docker-compose\.(standalone-full|standalone-rust-agent|sandbox|sandbox-postgres-tls|sandbox-code-owner)\.yml|runtime/(worker-runtime\.rust\.json|postgres-tls-entrypoint\.sh|install-material\.sh)|scripts/(standalone-stack|sandbox-compose-material|gen-sandbox-certs|gen-runtime-certs)\.sh|scripts/lib/|mock-llm/)|'\
'apps/elitea-web/(scripts/(chat-stream-e2e|code-sandbox-e2e)\.sh|scripts/lib/(compose-detect|stack-backend)\.sh|playwright\.config\.ts|e2e/(fixtures/|streaming/code-sandbox\.))|'\
'\.github/(actions/(stack-images|build-stack-images|pull-stack-images|code-runner-images|ci-scripts-deps)/|workflows/ci-(web-e2e|web-e2e-native|build-once)\.yml)|'\
'scripts/ci/(e2e-lane-filter|stack-image|check-e2e-paths\.mjs$)'\
')'

# What only the container stack proves (reaches-images, the sixth line). On
# the self-hosted pool the E2E legs run the stack as processes
# (ci-web-e2e-native.yml) from binaries built on the pool, so a Containerfile,
# a compose file, the web image's nginx and entrypoint, the bake and image
# actions, and the compose half of the stack scripts are exercised on a pull
# request only by ci-web-e2e.yml's compose smoke leg, which this line starts.
# The nightly run on main runs the full compose matrix whatever it says. Only
# ever too wide, never too narrow: a miss is an image change no pull-request
# lane builds.
#
# The sealed break-glass journey (ADR-0059 R2.7c) runs ONLY on the compose
# smoke leg: it stops oidc-mock, and the native supervisor cannot stop one
# service. So the files it proves start that leg too: the spec, the sealed
# sign-in page, its session and middleware, the credential store and CLI,
# and the administration surface that decides 200 versus 401.
#
# The SAML journeys (issue 3459) run there too, for the same reason
# (`e2e-stack.sh saml` recreates elitea-main with secure cookies and starts
# the profiled saml-idp mock): their specs, the mock, the SAML plane and
# the session step-up they prove.
#
# The administration MCP conformance client (issue 3819) runs there as well,
# after the SAML step: its Go module, its journey and the endpoint's own
# goldens it holds the tool list to. So does the real approval journey of a
# critical plan (issues 3836 and 3837), and its per-role twin (issue 3839).
IMAGES='(^|/)(Containerfile|Dockerfile)(\.[^/]+)?$|(^|/)\.dockerignore$|'\
'^apps/elitea-web/e2e/journeys/admin/break-glass\.sealed\.spec\.ts$|'\
'^apps/elitea-web/e2e/(journeys/admin/saml/|fixtures/samlProvider\.ts$)|^conformance/nativeclient/samlidp/|'\
'^apps/elitea-web/e2e/journeys/admin/admin\.agent-mcp-(reads|writes)\.spec\.ts$|^conformance/adminmcp/|'\
'^services/elitea-main/internal/api/v2/adminmcp/testdata/tools/|^deploy/e2e-native-clients/|'\
'^apps/elitea-web/e2e/journeys/admin/admin\.agent-(plan-approval\.real|mcp-full)\.spec\.ts$|'\
'^services/elitea-main/internal/(api/v2/auth/saml(_hop|_providers)?\.go|auth/browsersession/stepup\.go)$|'\
'^services/elitea-main/(cmd/elitea-main/(sealed_signin|break_glass_sealed)\.go|internal/api/sealed_signin\.go|internal/api/browserauth/(sealed[^/]*|templates/sealed\.[a-z]+)|internal/api/middleware/auth_sealed\.go|internal/auth/browsersession/sealed\.go|internal/adminaccess/(sealed[^/]*\.go|administration_surface[^/]*))$|'\
'^deploy/(docker-compose[^/]*\.ya?ml$|ci/|scripts/(standalone-stack|embedding-path-check|handoff-live|native-conformance)\.sh$)|^docker-bake\.hcl$|'\
'^apps/elitea-web/(nginx/|docker-entrypoint\.sh$|scripts/((e2e-stack|chat-stream-e2e|deepwiki-e2e|index-stream-e2e)\.sh|lib/(stack-backend|compose-detect|container-lookup)\.sh)$)|'\
'^\.github/(actions/(stack-images|build-stack-images|pull-stack-images)/|workflows/ci-(web-e2e|build-once)\.yml$)|'\
'^scripts/ci/(e2e-lane-filter|stack-image|pull-third-party-images)'

# What the webkit legs observe. Only ever too wide, never too narrow.
WEBKIT='^('\
'apps/elitea-web/(src/|e2e/|public/|nginx/|Containerfile$|docker-entrypoint\.sh$|index\.html$|playwright[^/]*\.ts$|package(-lock)?\.json$|vite\.config\.ts$|tsconfig[^/]*\.json$|scripts/lib/|scripts/[^/]*e2e[^/]*)|'\
'libs/ts/client-core/|brand/|deploy/native/|scripts/e2e/|'\
'\.github/(actions/(npm-cache|stack-images|build-stack-images|pull-stack-images)/|workflows/ci-(web-e2e|web-e2e-native|build-once)\.yml)|'\
'scripts/ci/(e2e-lane-filter|stack-image)'\
')'

# Every deploy/helm path a compose file references, as a repository path.
# A compose file names it relative to deploy/ (`./helm/...`).
helm_used=()
while IFS= read -r ref; do
  [ -n "$ref" ] && helm_used+=("deploy/${ref#./}")
done < <(cat "$COMPOSE_DIR"/*.yml "$COMPOSE_DIR"/*.yaml 2>/dev/null | grep -oE '\./helm/[^[:space:]:"'"'"']+' | sort -u)

used_by_compose() {
  local f="$1" u
  for u in ${helm_used[@]+"${helm_used[@]}"}; do
    # A file, or anything under a referenced directory.
    if [ "$f" = "$u" ] || [[ "$f" == "$u"/* ]]; then
      return 0
    fi
  done
  return 1
}
MODEL='^(services/elitea-llm-gateway/|services/elitea-worker-rust/|libs/rust/llm-wire/|libs/rust/agent-runtime/|libs/rust/connectors/|services/elitea-main/internal/api/v2/executions/|services/elitea-main/internal/llmproxy/|services/elitea-main/internal/runtimecomposition/|apps/elitea-web/src/features/chat-|apps/elitea-web/e2e/|apps/elitea-web/scripts/chat-stream-e2e\.sh|apps/elitea-web/playwright\.config\.ts|deploy/docker-compose\.standalone-(full|rust-agent)\.yml|deploy/scripts/|deploy/ci/|\.github/actions/|\.github/workflows/ci-(web-e2e|web-e2e-native|build-once)\.yml)'

total=0
reaching=()
handoff=false
sandbox=false
webkit=false
images=false
while IFS= read -r f; do
  [ -n "$f" ] || continue
  total=$((total + 1))
  if [[ "$f" =~ $WEBKIT ]]; then webkit=true; fi
  if [[ "$f" =~ $IMAGES ]]; then images=true; fi
  if [[ "$f" =~ $HANDOFF ]]; then handoff=true; fi
  if [[ "$f" =~ $SANDBOX ]]; then sandbox=true; fi
  if [[ "$f" =~ $SKIP_TREE ]] && ! used_by_compose "$f"; then
    continue
  fi
  if [[ "$f" =~ $MD_PROSE ]]; then
    continue
  fi
  reaching+=("$f")
done

if [ "$total" -eq 0 ]; then
  echo "::warning::no changed path was read; every lane runs" >&2
  echo "reaches-stack=true"
  echo "reaches-model=true"
  echo "reaches-handoff=true"
  echo "reaches-sandbox=true"
  echo "reaches-webkit=true"
  echo "reaches-images=true"
  exit 0
fi

if [ "${#reaching[@]}" -eq 0 ]; then
  echo "all ${total} changed path(s) are outside the stack (docs, desktop, helm): stack lanes skipped" >&2
  echo "reaches-stack=false"
  echo "reaches-model=false"
  echo "reaches-handoff=${handoff}"
  echo "reaches-sandbox=${sandbox}"
  echo "reaches-webkit=${webkit}"
  echo "reaches-images=${images}"
  exit 0
fi

echo "${#reaching[@]} of ${total} changed path(s) reach the stack, e.g.:" >&2
printf '  %s\n' "${reaching[@]:0:20}" >&2
echo "reaches-stack=true"
if printf '%s\n' "${reaching[@]}" | grep -qE "$MODEL"; then
  echo "model path touched:" >&2
  printf '%s\n' "${reaching[@]}" | grep -E "$MODEL" | sed 's/^/  /' >&2
  echo "reaches-model=true"
else
  echo "no model-path file changed; the real-model lane is skipped" >&2
  echo "reaches-model=false"
fi
echo "reaches-handoff=${handoff}"
echo "reaches-sandbox=${sandbox}"
echo "reaches-webkit=${webkit}"
echo "reaches-images=${images}"
