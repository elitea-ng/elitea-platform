# Code parsers: relative JavaScript imports among the files passed in (`Sources::MemoryOnly`)

Branch `wp/code-parsers-memory-imports`. The base is `origin/main` `0c868acea`; `libs/rust/code-parsers` is unchanged
there since `2b72df86`. Opt-in: no caller of the platform changes behaviour.

## 1. Business behaviour

**Where it comes from.** The JavaScript parser ports DeepWiki's `javascript_visitor_parser.py`.
`_resolve_import_path` turns a relative specifier (`./x`, `../x`) into the file it names: the path itself, then
`.js`, `.jsx`, `.mjs` or `.cjs` in place of its suffix, then `index.js` or `index.jsx` when it is a directory. Python
asks the file system. The port asks it with `lstat`, inside the common directory of the pass's absolute paths, never
through a symlink (`resolve.rs`, "Deliberate difference").

**The gap.** A caller that parses from memory with relative paths has no common directory (`common_directory` is
`None` for a relative path), so no relative import resolves by path.
- Only a name exported by exactly one file of the pass is found, through the global export index.
- A default import (`export default X` is exported as `<default>`) and an import through a barrel (`index.js`) are not
  found.
- Measured on a real repository parsed this way (4,077 JavaScript files): 1,049 relationships (796 imports,
  180 references, 61 calls) got no or a wrong `target_file`, against the same parse from disk.
- The EKG engine parses this way: its parse child gets the bytes from the store, keyed by relative path.

**The change.** `Sources::MemoryOnly(&files)` reads bytes as `Sources::Memory` does, and its paths are all the files
there are:
- a module exists when it is one of the paths passed in;
- a directory exists when a path passed in lies under it;
- `..` collapses by name for a relative path too, since the listed paths never hold `..`.

The disk is never asked.

**Not ported.** Python's `..` quirk: the joined path keeps `..`, so on disk `../x` names no file of the pass and
resolves only through the global export index. With `MemoryOnly`, `../x` finds its file. Without a `..`, the answer is
the one the disk gives for the same files.

**Unchanged.** `Sources::Disk`, `Sources::Memory` and `Sources::MemoryUntil` behave exactly as before. That includes
`inventory-core`'s in-memory parse with absolute checkout paths, which still lets the disk say which modules exist.

## 2. Changed paths

- `libs/rust/code-parsers/src/input.rs`: the variant `Sources::MemoryOnly`, `Sources::listing`, docs.
- `libs/rust/code-parsers/src/javascript/resolve.rs`:
  - `Exists` (the disk inside its root, or the listed paths) replaces `Index::root`;
  - `resolve_import_path` takes `&Exists`;
  - new `collapse_relative`;
  - unit tests.
- `libs/rust/code-parsers/src/javascript/mod.rs`: passes `sources.listing()` to the cross-file pass.
- `libs/rust/code-parsers/src/javascript/tests.rs`: the two existing resolver tests use `Exists::Disk`; new
  `memory_only_imports_resolve_as_the_disk_does`.
- This file, and its line in `README.md`.

## 3. Tests

**Not run yet.** Written without a build; they run in the next build slot, and their counts go here.
- `javascript::resolve::tests::parent_segments_collapse_by_name`, extended: `collapse_relative`, including a path
  climbing above its start.
- `javascript::resolve::tests::listed_paths_are_all_that_exist`: a listed file, a directory with a listed path under
  it, a name prefix that is no directory, and a file on disk that is not listed.
- `javascript::tests::memory_only_imports_resolve_as_the_disk_does`: the same five files, parsed from disk (absolute
  paths) and with `MemoryOnly` (relative paths).
  - Both give the same `imports` targets: a default import, a named import through a barrel, and a `../` import.
  - `Memory` with relative paths resolves none by path. This is the red case, and the reason the variant is opt-in.
- Existing:
  - `relative_specifiers_resolve_through_the_file_system` and `imports_do_not_leave_the_repository_or_follow_symlinks`,
    unchanged in meaning;
  - the JavaScript and TypeScript goldens;
  - `every_parser_parses_the_bytes_passed_in_as_it_parses_the_disk`.

**Red run, to record.** With `listing` forced to `None` in `mod.rs`, `memory_only_imports_resolve_as_the_disk_does`
fails.

## 4. Performance

A listed lookup is a `BTreeMap` lookup or range scan: O(log n), no system call. Per import it is at most 2 path forms
× (1 + 4 suffixes + 1 directory check + 2 `index` files), that is 16 lookups, against as many `lstat` walks on disk.
No allocation per file beyond the joined paths, as before.

## 5. Durability and recovery

The parser is a pure function of its inputs: no state, no effect, no checkpoint. No (component × phase) row of the
recovery matrix changes.

## 6. Resilience

- **Bounds.** No new input and no new limit: the listed paths are the ones being parsed, bounded by the caller's own
  limits on files and bytes.
- **Path climbing.** A specifier that climbs above the listed paths' top (`collapse_relative` returns `None`) is not
  found. It falls back to the global export index exactly as an unresolvable import did before.

## 7. Security

- **No disk.** `MemoryOnly` never touches the file system, so neither a symlink swapped in after the caller's listing
  nor a file outside the caller's set can be found.
- **No escape.** A specifier cannot reach a path outside the passed set: a module is found only by equality with a
  listed key, and `..` above the top is refused.
- **Disk confinement unchanged.** Inside the common directory, `lstat` without following links.
- **No secret, no egress, no new parser of untrusted structure.**

`security-review` on the branch: to run with the build.

## 8. Evidence and follow-ups

- **Browser.** A library without a screen. The behaviour reaches users through the EKG engine's code graph once EKG
  bumps the revision and passes `MemoryOnly`; that check is recorded on the EKG side.
- **Follow-ups**, on the same opt-in principle:
  - the call receiver and local binding facts;
  - JavaScript and TypeScript scopes and source ranges;
  - `raises` and `catches`.
