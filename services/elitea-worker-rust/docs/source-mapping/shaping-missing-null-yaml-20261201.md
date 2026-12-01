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

- Automated tests, typecheck, oxlint, budget check, i18n check, and `npm audit --omit=dev` run in PR verification (results recorded in PR description).
- Fixtures / live browser verification of saving `silver_batch` cleanly in Flow Editor happens alongside Point 5 ETL acceptance browser verification after UI deployment.
