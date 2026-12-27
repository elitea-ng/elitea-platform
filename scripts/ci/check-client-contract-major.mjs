#!/usr/bin/env node
// The server and the two native apps name the same client contract major version.
//
// The server says which contract it speaks (discovery's `client_contract`);
// the desktop and mobile apps each accept one major version only. When the
// server moves to the next major and an app does not, that app refuses every
// server of the release (issue 4791), and nothing in either app's own tests
// shows it. This fails, with the places and the numbers, when any of these
// differ:
//
//   * the server's `ClientContract` (internal/api/v2/discovery/document.go);
//   * the `x-elitea-client-contract` of the API file (v2.yaml), which the
//     contract lock tests pin to the document;
//   * the contract lock of that major (api/openapi/client-contract/v<major>.lock.json);
//   * the discovery document the server's tests write for the apps
//     (internal/api/v2/discovery/testdata/discovery.golden.json);
//   * the desktop app's `SUPPORTED_CONTRACT_MAJOR` (apps/elitea-desktop/src-tauri/src/discovery.rs);
//   * the mobile app's `SUPPORTED_CONTRACT_MAJOR` (apps/elitea-mobile/src/api/discovery.ts).
//
// A source that cannot be read, or holds no number, is a failure: "found
// nothing, therefore equal" is how a guard stops guarding. Standard library only.
//
// Usage: node scripts/ci/check-client-contract-major.mjs [repository root]
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

export const SOURCES = {
  server: {
    label: "the server (discovery document.go, ClientContract)",
    file: "services/elitea-main/internal/api/v2/discovery/document.go",
    read: (text) => /\bconst\s+ClientContract\s*=\s*"(\d+)\.\d+"/.exec(text)?.[1],
  },
  spec: {
    label: "the API file (v2.yaml, x-elitea-client-contract)",
    file: "services/elitea-main/api/openapi/v2.yaml",
    read: (text) => /^\s*x-elitea-client-contract:\s*"?(\d+)\.\d+"?\s*$/m.exec(text)?.[1],
  },
  golden: {
    label: "the discovery document the server's tests write (discovery.golden.json)",
    file: "services/elitea-main/internal/api/v2/discovery/testdata/discovery.golden.json",
    read: (text) => /"client_contract"\s*:\s*"(\d+)\.\d+"/.exec(text)?.[1],
  },
  desktop: {
    label: "the desktop app (discovery.rs, SUPPORTED_CONTRACT_MAJOR)",
    file: "apps/elitea-desktop/src-tauri/src/discovery.rs",
    read: (text) => /\bconst\s+SUPPORTED_CONTRACT_MAJOR\s*:\s*u64\s*=\s*(\d+)\s*;/.exec(text)?.[1],
  },
  mobile: {
    label: "the mobile app (discovery.ts, SUPPORTED_CONTRACT_MAJOR)",
    file: "apps/elitea-mobile/src/api/discovery.ts",
    read: (text) => /\bconst\s+SUPPORTED_CONTRACT_MAJOR\s*=\s*(\d+)\s*;/.exec(text)?.[1],
  },
};

const LOCK_DIR = "services/elitea-main/api/openapi/client-contract";

/** The contract majors found, as `{ id, label, file, major | null, problem? }` rows. */
export function collect(root) {
  const rows = [];
  for (const [id, source] of Object.entries(SOURCES)) {
    const row = { id, label: source.label, file: source.file, major: null };
    try {
      const found = source.read(fs.readFileSync(path.join(root, source.file), "utf8"));
      if (found === undefined) row.problem = "holds no contract major version where it should";
      else row.major = Number(found);
    } catch (error) {
      row.problem = `cannot be read (${error.code ?? error.message})`;
    }
    rows.push(row);
  }
  // The lock of the server's own major: it must exist and say the same.
  const server = rows.find((row) => row.id === "server");
  if (server?.major != null) {
    const lockFile = `${LOCK_DIR}/v${server.major}.lock.json`;
    const row = { id: "lock", label: `the contract lock of major ${server.major} (${path.basename(lockFile)})`, file: lockFile, major: null };
    try {
      const found = /"client_contract"\s*:\s*"(\d+)\.\d+"/.exec(fs.readFileSync(path.join(root, lockFile), "utf8"))?.[1];
      if (found === undefined) row.problem = "holds no contract major version where it should";
      else row.major = Number(found);
    } catch (error) {
      row.problem = `cannot be read (${error.code ?? error.message}); a server of major ${server.major} needs its lock`;
    }
    rows.push(row);
  }
  return rows;
}

/** The failure lines for the rows, empty when every source names one major. */
export function problems(rows) {
  const out = [];
  for (const row of rows) if (row.problem) out.push(`${row.file}: ${row.problem}`);
  const majors = new Set(rows.filter((row) => row.major !== null).map((row) => row.major));
  if (majors.size > 1) {
    out.push(
      "the client contract major version is not the same everywhere. A server of another major is refused by an app that still " +
        "accepts the old one, so a person could not connect. Change them together:",
      ...rows.map((row) => `  ${row.major ?? "?"}  ${row.label}  [${row.file}]`),
    );
  }
  return out;
}

export function run(root) {
  return problems(collect(root));
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const root = process.argv[2] ?? path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..");
  const rows = collect(root);
  const found = problems(rows);
  if (found.length > 0) {
    for (const line of found) console.error(`::error::${line}`);
    process.exit(1);
  }
  console.log(`client contract major ${rows[0].major}: ${rows.map((row) => row.id).join(", ")} agree`);
}
