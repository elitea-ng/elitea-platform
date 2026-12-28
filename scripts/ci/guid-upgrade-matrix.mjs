#!/usr/bin/env node
// The legs of ci-guid-upgrade.yml for the event that started the run, written
// as `kind=<json>` and `compose=<json>` lines to $GITHUB_OUTPUT (and to stdout
// when there is none). The workflow's matrices are `fromJSON` of these, so the
// list lives in one place: matrix() in guid-upgrade-lib.mjs.
//
//   node scripts/ci/guid-upgrade-matrix.mjs <github event name>

import { appendFileSync } from "node:fs";

import { matrix } from "./guid-upgrade-lib.mjs";

const event = process.argv[2] ?? process.env.GITHUB_EVENT_NAME ?? "pull_request";
const legs = matrix(event);
const lines = [`kind=${JSON.stringify(legs.kind)}`, `compose=${JSON.stringify(legs.compose)}`];
if (process.env.GITHUB_OUTPUT) appendFileSync(process.env.GITHUB_OUTPUT, lines.join("\n") + "\n");
else console.log(lines.join("\n"));
