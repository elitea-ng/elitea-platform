# Unquoted YAML `missing: null` parity in Web shaping admission and forms (2026-12-01)

## Context & Business Behaviour

- **Worker behavior (not changed):** `services/elitea-worker-rust/src/agents/graph/data_shaping.rs` (`MissingPolicy::deserialize`, lines 195–204) deserializes an optional string via `Option::<String>::deserialize`, accepting both quoted `'null'` (`Some("null")`) and unquoted YAML `missing: null` (`None`) as `MissingPolicy::Null`.
- **Web defect discovered during Point 5 ETL acceptance:** When `apps/elitea-web` parses pipeline YAML with `js-yaml`, unquoted `missing: null` parses as JavaScript `null`.
  - `graphShapingAdmission.helpers.ts` (`validateSelection` and `selectedFieldIssues`) passed raw `null` to `validateExtensionEnum`, which requires `typeof value === 'string'`, causing valid Worker-admitted nodes (such as `silver_batch`'s `tags_regroup` `missing: null` and `reject_summary` `missing: null`) to fail save-time admission in the Web Flow Editor.
  - `AggregateGrouping.tsx`, `AggregateOperations.tsx`, and `SplitRetentionFields.tsx` passed raw `extensionText(field['missing'])` into `<ExtensionChoice>`, which fell back to `'error'` when given JS `null` instead of displaying `'null'`.
- **Deliberately scoped:** Only `missing` policy selectors (`split_out` `retain.fields[].missing`, `aggregate` `group_by[].missing`, `aggregate` `operations[].field.missing`) treat JS `null` as `'null'`. `NullPolicy` (`operations[].field.null` in `data_shaping.rs:211-216`), `missing_list`, and `null_list` remain strictly string-enumerated (`'error' | 'keep' | 'skip'` and `'error' | 'empty'`).

## Changed Paths

- `apps/elitea-web/src/features/pipelines/lib/graphExtensions.helpers.ts`
- `apps/elitea-web/src/features/pipelines/lib/graphShapingAdmission.helpers.ts`
- `apps/elitea-web/src/features/pipelines/lib/graphShapingAdmission.helpers.test.ts`
- `apps/elitea-web/src/features/pipelines/ui/settings/graph-extensions/AggregateGrouping.tsx`
- `apps/elitea-web/src/features/pipelines/ui/settings/graph-extensions/AggregateOperations.tsx`
- `apps/elitea-web/src/features/pipelines/ui/settings/graph-extensions/SplitRetentionFields.tsx`
- `apps/elitea-web/src/features/pipelines/ui/nodes/AggregateNode.test.tsx`
- `services/elitea-worker-rust/docs/source-mapping/shaping-missing-null-yaml-20261201.md`
- `services/elitea-worker-rust/docs/source-mapping/README.md`

## Properties (Performance / Durability / Resilience / Security)

- **Performance:** Pure O(1) value check (`extensionMissingPolicy` in `apps/elitea-web/src/features/pipelines/lib/graphExtensions.helpers.ts:11-13`) with zero allocations or extra iterations. Verified in targeted Vitest unit suite.
- **Durability:** Preserves authored YAML representation (`missing: null` stays readable and saveable without mutating unrelated fields unless the user explicitly changes the dropdown). Recovery/execution semantics are unchanged (UI/admission parity only).
- **Resilience:** Strictly scoped to `missing` fields via `extensionMissingPolicy` (`graphShapingAdmission.helpers.ts:34,85`); `null:` policy, `missing_list`, `null_list`, and non-string/non-null values (`true`, objects, numbers) still fail closed (`graphShapingAdmission.helpers.test.ts`).
- **Security:** UI-only normalization of enum display/admission (`null` -> `'null'`); zero HTML/DOM sinks, zero storage/API/auth changes, zero secrets. Verified via `npm audit --omit=dev` (0 vulnerabilities), static gates, and diff secret scan.

## Recovery Guarantees

Not applicable for runtime execution (this change affects Web client-side save-time validation and form display only; Worker and Main execution paths are untouched).

## Verification & Browser Evidence

- Automated checks run in PR verification:
  - Targeted Vitest (`graphShapingAdmission.helpers.test.ts`, `AggregateNode.test.tsx`, `GraphExtensionsAdmission.test.tsx`, `SplitOutNode.test.tsx`): **4 files, 84 tests passed**.
  - `npm run typecheck`, `npm run lint` (`oxlint`: 0 warnings, 0 errors), `node scripts/check-budgets.mjs` (`7831` files OK), `node scripts/i18n-backfill.mjs --check` OK, `npm audit --omit=dev` (**0 vulnerabilities**), secret scan clean, and clean-context Focused UI Security Pass (**PASS**, `0` findings).
- **Real-browser evidence (`p5etl`, production-profile `:etl-fix3` Web image):**
  - Image: `ghcr.io/elitea-ng/elitea-web:etl-fix3` (`sha256:b0f4cdcab06256608c708608ab8079b76ed0de3d12bb17001df4075fefa5a8e6`; `#1160` `/usr/share/nginx/html` check verified; stacked with `:etl-fix2` `elitea-main` and `elitea-worker-rust`; `verify-profile`: `50 passed, 0 failed`).
  - Flow Editor (`silver_batch`, `app 4, version 4`, `/app/pipelines/all/4?name=silver_batch`): hard-reload confirmed zero admission errors on `tags_regroup` and `reject_summary` (`missing: null` admitted cleanly); `tags_regroup` `Missing value 3` dropdown displayed `'null'` rather than `'error'`; saved cleanly (`PUT /api/v2/elitea_core/version/prompt_lib/1/4/4` -> `201`) and persisted cleanly across `page.reload()` (`0` failed requests, `0` admission banners).

## Follow-ups

- Wait for full PR CI run after final doc push and mark PR #3169 Ready for Review.
