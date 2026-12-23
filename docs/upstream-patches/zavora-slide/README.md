# Upstream submissions: zavora-slide 0.2.0

## Why this directory exists

`libs/rust/vendor/README.md` lists three patched copies of the 0.2.0 slide
crates (`zavora-slide`, `zavora-slide-render`, `zavora-slide-pdf`). A vendored
copy makes us the maintainer of that code. Each change below ends part of one
copy when upstream (https://github.com/zavora-ai/zavora-slide) takes it. The
maintainer took all three earlier zip 9 pull requests of ours
(`docs/upstream-patches/zip-9/`), so these are written as pull requests.

Nothing here was sent yet. Send each one, record the URL in the table, and
delete the matching change from the vendored copy when the release carries it.

## The submissions

| # | Crate | Change | What goes when it ships |
| --- | --- | --- | --- |
| 1 | `zavora-slide-render`, `zavora-slide-pdf` | A cargo feature `system-fonts` (on by default), so a host can build without reading the machine's installed fonts | The three removed `load_system_fonts()` calls, and the two copies of the render and PDF crates |
| 2 | `zavora-slide` | `Slide::table_set_cell_paragraphs`: set a cell's text as one paragraph per line | The method in `src/slide.rs` |
| 3 | `zavora-slide` | `push_table` in `src/from_dom.rs` adds and multiplies sizes the file states with checked arithmetic | The saturating arithmetic in `src/from_dom.rs` |

When 1, 2 and 3 are all in a release, `zavora-slide` comes from the registry
unpatched and `libs/rust/office-core/tests/vendor_patches.rs` loses its patch
tests (it keeps the lock test, which then has nothing to check).

### 1. System fonts

Both crates build a font database with the bundled Liberation Sans and then
call `load_system_fonts()`. A render, a PDF and the measuring of text then
depend on the machine they ran on: a deck that names a font the machine has is
drawn and measured with it, and the same deck on another machine falls back to
the bundled face. A service that previews decks (or compares previews) needs the
same picture on every host.

Proposal: `system-fonts` feature, default on, that gates the call. A build with
`default-features = false` and `bundled-fonts` draws with the bundled faces
only. Default behaviour does not change.

### 2. A multi-paragraph table cell

`Slide::table_set_cell_text` replaces a cell's text body with a single
paragraph. A cell that holds several paragraphs (a list in a cell, a line
break kept as a paragraph) loses its structure on any edit of that cell.
`table_set_cell_paragraphs(shape, row, col, &[String])` writes one paragraph per
entry (an empty entry stays an empty paragraph), each copied from the first so
it keeps the cell's run formatting. About 45 lines over `SlideDom`.

### 3. Sizes taken from the file

`push_table` computes column widths, row heights and cell offsets from numbers in
the slide XML with plain `+` and `*` on `i64`. The change uses saturating
arithmetic. (The
`gridSpan` walk is not changed here; our own gate bounds it before the file
reaches the library, but the library could bound it too.)
