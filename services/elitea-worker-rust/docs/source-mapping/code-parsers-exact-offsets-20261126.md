# Code parsers: names and positions after a multi-byte character (`ParseOptions::exact_offsets`)

Branch `wp/code-parsers-char-slicing`, on `origin/main` `90e6fbc49`. Opt-in: no caller of the platform changes
behaviour.

## 1. Business behaviour

**The quirk.** The ported parsers reproduce the DeepWiki engines' text handling exactly, including one byte/code-point
quirk. The engines parse the UTF-8 bytes, then read tree-sitter's *byte* offsets against the decoded string, which is
indexed by *code point*:
- **C++** (`_get_node_text`) and **TypeScript** (`_get_node_text`) slice node text that way. After the file's first
  multi-byte character, every name is shifted: `struct Café { int été; }` is a struct named `{ int`.
- **Java**, **C#** and **JavaScript** (`_byte_to_line_col`) count lines and columns that way. Names are right, but
  lines run ahead and columns mix bytes and code points.

The ports keep the quirk on purpose, for byte parity with the engines (`cpp/source.rs`, `typescript/source.rs`,
`java/source.rs`, shared by C# and JavaScript).

**Measured on real trees** with the engines' parsers, which the ports equal:
- TypeScript (a 7,505-file web app): 62.5 % of symbol names hold source text; in files with non-ASCII text 75.2 %, and
  0 % in ASCII-only files.
- C++ (fmtlib): 14.5 % of names.
- JavaScript: in a stored graph of a 4,077-file web app, 924 symbols in 141 files sit up to 15 lines below their
  code.

**The change.** `ParseOptions { exact_offsets }` is a new options struct, default off, with
`LanguageParser::parse_with(files, sources, options)` as a new trait method, defaulted. With `exact_offsets`:
- node text is the bytes tree-sitter's offsets name (C++, TypeScript);
- positions count lines and columns in bytes, as tree-sitter's points do (Java, C#, JavaScript).

**The column's unit, with the option:** UTF-8 bytes from the start of the line, in all five languages, as
tree-sitter's points give them, over the decoded text (newlines normalised and, for C++ and TypeScript,
the bytes that are not UTF-8 dropped). It is never a count of code points or UTF-16 units. Lines are 1-based, columns
0-based. The unit is stated on `ParseOptions::exact_offsets` and on `model::Position`. A consumer that needs code
points or editor columns converts per line from the line's text. EKG and its agents read line spans only.

The five parsers take it through `parse_with`. `parse_sources` is `parse_with` with the default options, so existing
callers and every golden are byte-identical.

**Not ported.** The quirk itself, when the option is on.

## 2. Changed paths

- `libs/rust/code-parsers/src/lib.rs`: `ParseOptions`, `LanguageParser::parse_with`.
- `libs/rust/code-parsers/src/model.rs`: the column's unit on `Position`.
- `libs/rust/code-parsers/src/cpp/source.rs`, `typescript/source.rs`:
  - `decode_with(bytes, exact)`; with `exact` there is no code-point index, so slices are by byte;
  - the byte slice uses `str::get`, empty off a character boundary, never a panic;
  - unit tests.
- `libs/rust/code-parsers/src/java/source.rs`: `decode_with(bytes, exact)`; with `exact`, a byte newline index and the
  byte length; unit test.
- `libs/rust/code-parsers/src/{cpp,typescript,java,csharp,javascript}/mod.rs`: `parse_with`, with `parse_path` taking
  the options.
- `libs/rust/code-parsers/tests/exact_offsets.rs`: new.
- This file, and its line in `README.md`.

## 3. Tests

Run on 28 November, head `c948348c2` (platform main `158b11f94` merged): `cargo test -p elitea-code-parsers`,
**153 passed, 0 failed, 1 ignored** (the tree test, run separately below). `cargo clippy -p elitea-code-parsers
--all-targets --all-features -- -D warnings`: clean.

- **Unit tests:**
  - `cpp::source::tests::exact_slices_are_the_bytes_the_offsets_name`;
  - `typescript::source::tests::exact_slices_are_the_bytes_the_offsets_name`;
  - `java::source::tests::exact_positions_read_bytes_as_bytes`.
- **`tests/exact_offsets.rs`**, per language, on a file with non-ASCII text before its symbols:
  - C++ and TypeScript: names are their source text with the option. Without it, the engine's shifted names stay, the
    red case.
  - Java, C# and JavaScript: ranges start on their lines with the option; without it, the engine's lines stay.
  - `columns_count_bytes` (Java, C#, JavaScript): a declaration after `/* é */` starts at its byte column, which
    differs from its code-point column.
  - `hostile_text_parses_like_its_clean_twin` (all five): four-byte characters in names and comments, bytes that are
    not UTF-8, and CRLF line ends parse without a panic, with the symbol, relationship and error counts of the same
    code without the hostile part (names equal too, where the decoded text is the same). Java, C# and JavaScript
    refuse bytes that are not UTF-8 with the same error in both modes.
  - `languages_without_the_quirk_ignore_the_option` (Python, Go, Rust, Kotlin, Swift, which use the default
    `parse_with`): identical output with and without the option on a file with multi-byte text.
  - `ascii_files_are_unchanged`: identical output with and without the option.
- **Mid-character slices:** the C++ and TypeScript unit tests read an offset inside `é` as empty, never a panic.
- **`names_equal_their_source_on_a_tree`** (ignored; it needs a local tree): every symbol's name is on the lines its
  range spans and holds no source text. Run it on fmtlib, the web app, petclinic and a JavaScript web app; record the
  counts here.
- **Existing goldens:** the C++ `testdata/expected.txt` (it holds the `struct Café` → `{ int` case), the TypeScript,
  Java, C# and JavaScript goldens, and `every_parser_parses_the_bytes_passed_in_as_it_parses_the_disk`. They must stay
  unchanged: the option is off by default.

### Tree runs (`names_equal_their_source_on_a_tree`, option on)

| Tree | Language | Files | Symbols | Names changed by the option | Names holding source text | Names off their lines |
|---|---|---|---|---|---|---|
| fmtlib at `22b7d55a` | cpp | 74 | 13,816 | 880 | 0 | 0 |
| `apps/elitea-web/src` | typescript | 7,763 | 125,744 | 94,246 | 0 | 0 |
| spring-petclinic | java | 50 | 323 | 0 | 0 | 0 |
| a 2,743-file JavaScript web app | javascript | 2,743 | 27,295 | 0 | 0 | 0 |

Java and JavaScript names are unchanged by the option; their positions move.
The tree runs check names and lines. Columns are proven by `columns_count_bytes` (byte column against code-point
column, Java, C# and JavaScript), not on the trees. "Names changed" counts, per file, the names with the option that the
default mode does not give, as multisets. Synthetic names
(`<anonymous_enum:member>`) are checked by the member name they wrap.

### Red runs (each removes one protection; the crate's tests fail)

| # | Protection removed | Failing test |
|---|---|---|
| R1 | TypeScript ignores the flag (code-point index kept) | `typescript::source::tests::exact_slices_are_the_bytes_the_offsets_name` |
| R2 | C++ ignores the flag | `cpp::source::tests::exact_slices_are_the_bytes_the_offsets_name` |
| R3 | Java's newline index by code point under the flag | `java::source::tests::exact_positions_read_bytes_as_bytes` |
| R4 | the option on by default (C++) | `cpp::tests::the_golden_fixture_matches_the_python_parser` |
| R5 | an indexed slice instead of `str::get` | `typescript::source::tests::exact_slices_are_the_bytes_the_offsets_name` (panic) |
| R6 | JavaScript does not pass the option | `javascript_ranges_start_on_their_line`, `columns_count_bytes`, `hostile_text_parses_like_its_clean_twin` |

### Dependencies

`cargo deny --offline --all-features --manifest-path libs/rust/Cargo.toml check advisories`: **advisories ok**. No
dependency was added or changed. The only note is pre-existing: an ignore entry in `deny.toml` (RUSTSEC-2024-0370)
matches no crate.

## 4. Performance

With the option, no code-point index is built for a non-ASCII file: one `Vec<usize>` per file less in C++ and
TypeScript. Java, C# and JavaScript build the newline index by byte with `match_indices`. No new allocation per node.

## 5. Durability and recovery

A pure function of its inputs: no state, no effect. No (component × phase) row of the recovery matrix changes.

## 6. Resilience

The byte slice cannot panic: `str::get`, empty off a character boundary. No new input, no new limit.

## 7. Security

No new input or parser. Slices stay inside the file's text. No disk, egress or secret.

`security-review` on the branch (28 November): no finding. It checked:
- the byte slices: an offset off a character boundary or out of range reads as empty, never a panic, never outside the
  file's decoded text;
- the byte positions: clamped and saturating;
- the data flow: untrusted bytes in, names and ranges out, with no file read, path, shell, SQL, template or
  deserialization;
- the option: opt-in, off by default, with no production caller yet;
- auth, crypto, secrets and logging: untouched.

`code-review` (high) found four minor points, all fixed:
- the column unit is now stated as bytes of the decoded text;
- a test that the option changes nothing for Python, Go, Rust, Kotlin and Swift;
- changed names are counted as multisets;
- real-tree columns are recorded as covered by `columns_count_bytes`.

## 8. Evidence and follow-ups

- **Browser.** A library without a screen. The behaviour reaches users through the EKG engine's code graph once EKG
  bumps the revision and passes the option; that check is recorded on the EKG side.
- **Follow-ups, on the same opt-in principle:**
  - the call receiver and local binding facts;
  - JavaScript and TypeScript scopes and source ranges;
  - `raises` and `catches`.
