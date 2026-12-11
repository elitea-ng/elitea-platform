## Summary

<!-- What changes and why. Write in ASD-STE100 (AGENTS.md). -->

## Checks

<!-- The commands you ran and their results. -->

## Checklist

- [ ] A user-facing client feature changed: I updated `docs/client-feature-parity.md` for web, desktop and mobile (`shipped`, `planned (#issue)` or `n-a: reason`).
- [ ] Logic that two clients need is in `libs/ts/client-core` when it is pure and the same on both, not copied into each app.
- [ ] A `libs/rust/code-parsers` extractor changed: structure comes from tree-sitter node kinds and fields (never string-parsing compound node text), any new text site is in `tests/ast_text_allowlist.toml` with reason and test, and `names_not_text` passes.
