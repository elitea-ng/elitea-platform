# Code parsers: call receivers and local binding facts (`ParseOptions::call_receivers`)

Branch `wp/code-parsers-call-receivers`. It is stacked on `wp/code-parsers-char-slicing` (`3b86d2c5a`, which brings
`ParseOptions`), from `origin/main` `90e6fbc49`. Opt-in: no caller of the platform changes behaviour. Merge after the
exact-offsets change.

## 1. Business behaviour

**The gap.** The ported Python, TypeScript and Java parsers record a call the way the DeepWiki engines do.
- Python and TypeScript record the called name alone: `x.get()`, `self.get()`, `super().get()` and `get()` are one
  relationship to `get`.
- Java records `Type.method` when the receiver identifier is a known local or field (with a file-wide local table),
  and the bare name otherwise.

A graph cannot tell a call on an unrelated object from a call of the caller's own function. On a real Python
repository this sends 13.8 % of production calls to test helpers, through a by-name lookup.

**The change.** `ParseOptions::call_receivers`, default off, adds facts and removes or renames nothing.
- **Python** (`python/facts.rs`, a pass after the cross-file pass):
  - every `calls` and `creates` relationship gets `receiver`: `none`, `self`, `cls`, `super`, `name` with
    `receiver_name`, `attribute` with `receiver_path`, `call`, `subscript` or `other`;
  - every local or constant assigned from a call gets `assigned_from`, the callee as written, beside its declared
    type in `return_type`.
- **Java** (`java/visitor.rs`): every `calls` relationship gets `receiver` (`none`, `this`, `super`, `name`,
  `attribute`, `call`, `subscript`, `other`). It also gets `receiver_type` when the receiver is a local of an
  enclosing scope (innermost first, each method's own locals, unlike the engine's file-wide table) or a field (`x`,
  `this.x`).
- **TypeScript** (`typescript/relations.rs`): every `calls` relationship gets `receiver`, with `receiver_name` or
  `receiver_path`.

**Not ported.** The engines record no receivers at all.

## 2. Changed paths

- `libs/rust/code-parsers/src/lib.rs`: `ParseOptions::call_receivers`, `with_call_receivers`.
- `libs/rust/code-parsers/src/python/facts.rs`: new, with unit tests. `python/mod.rs`: `parse_with`, `link` with the
  options.
- `libs/rust/code-parsers/src/java/visitor.rs`: `parse_source_with`, `Visitor::receiver`, `local_type`,
  `scoped_locals`. `java/mod.rs`, `java/tests.rs`.
- `libs/rust/code-parsers/src/typescript/relations.rs`: `RelationshipExtractor::receiver`. `typescript/mod.rs`,
  `typescript/tests.rs`.
- This file, and its line in `README.md`.

## 3. Tests

Written without a build; they run in the next build slot, and their counts go here.
- **`python::facts::tests`:**
  - `calls_carry_their_receiver`, on the shapes of the EKG code-calls corpus's receiver gaps: `super().to_json()`,
    `super().__init__()`, `self._rows.get()`, `session.get()`, `query.update()` after `query = session.query(...)`,
    `cs.diff()` through a module alias, plus `self.get()`, `make().run()`, `changed[0].keys()` and `helper()`;
  - `locals_carry_what_they_were_assigned_from`;
  - `off_by_default_adds_nothing`.
- **`java::tests::calls_carry_their_receiver`:** a local's type, a field through `this.`, `super`, a bare call, call
  chains, and a same-named local of another method resolving to its own type. Off by default.
- **`typescript::tests::calls_carry_their_receiver`:** `this.repo.find()`, `this.save()`, `super.close()`,
  `helper()`, `items[0].check()`, `make().go()`, `client.send()`. Off by default.
- **Existing goldens** and the Python parity gate (`tests/python_parser.rs`) must stay unchanged: the option is off
  by default.

## 4. Performance

- Python: one breadth-first walk of each file's tree and two hash maps per file, only with the option on.
- Java: one more map of locals by scope, only with the option on.
- No allocation without the option.

## 5. Durability and recovery

A pure function of its inputs. No (component × phase) row of the recovery matrix changes.

## 6. Resilience

No new input or limit. A call the pass cannot match keeps the engine's relationship without the annotation; nothing
fails.

## 7. Security

No new input or parser. The annotations hold names and dotted paths from the source, the same text the symbols
already carry; no source text beyond those. `security-review` runs on the branch with the build.

## 8. Follow-ups

- **TypeScript locals' declared and inferred types** (`const x: Foo`, `const x = new Foo()`): the relationship
  extractor tracks no declarators today.
- **C++, Go and C#:** their parsers already resolve some receivers by type. Measure on the code-calls corpus before
  adding annotations.
- **EKG S6** uses the annotations for its resolution rules once it bumps the revision.
