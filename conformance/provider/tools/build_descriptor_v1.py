#!/usr/bin/env python3
"""Derive DeepWiki descriptor revision legacy-v1 from legacy-v0.

TWO ARGUMENTS, ON TWO TOOLS. `ask` and `deep_research` gain:

    chat_history    already sent on every wiki-chat turn and never declared
    context_paths   NEW: the wiki pages a reader attached to the question
    context_wiki_version_id
                    NEW: the wiki version that selection was made in

`chat_history` is the same class of gap the Inventory legacy-v1 revision
closed: the legacy plugin READ it (methods/invoke.py passes it straight into
the engine's keyword set) and never declared it, which worked only because
the legacy UI called the provider's own routes. Under ADR-0022/0023 the
admission plane reads the descriptor to know a tool's argument shape, so an
undeclared argument is an undocumented one — and adding `context_paths`
beside a still-undeclared `chat_history` would ship the new gap next to the
old one.

The invoke `parameters` object is an `x-elitea-passthrough`
additionalProperties passthrough, so NO api/v2.yaml edit is needed and none
is made: this is about what the descriptor ADVERTISES, not about what the
HTTP schema permits.

THREE TOOLS, ON THE QUERY TOOLKIT (issue #3991; `search_symbols` is issue
#3994 L4: the code symbol search the ask agents have, for the web palette).
`wikis_query` gains `search_wiki`, `read_wiki_page` and `search_symbols`,
appended after its two tools: they read the index a generation publishes,
without a model. The first two name every section by the marker an answer
cites it with (`<wiki_page: page_key#slug>`).

ONE MORE, IN THE SAME REVISION (issue #4015). `search_code`, after the
first two (`search_symbols` stays last):
the search of the wiki's indexed code that deep research's
`search_codebase` runs, without a model, so an agent with the toolkit can
look up code the wiki describes.

TWO TOOLS FOR #3994. `read_source` (L1) reads one file of the wiki's
repository at the wiki's commit, on demand: on `Wikis` (the reader's code
peek) and on `wikis_query` (agents), read-only on both. `generate_page`
(L7) writes one page of the newest wiki version again: on `Wikis` only,
the toolkit that generates.

Generated rather than hand-edited so the diff against legacy-v0 is exactly
these insertions and nothing else — a hand edit of a 17 KB document cannot
be reviewed for what it did NOT change.

    python tools/build_descriptor_v1.py            rewrite the v1 fixture
    python tools/build_descriptor_v1.py --check    verify it is current
"""

from __future__ import annotations

import argparse
import collections
import json
import sys
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[3]
FIXTURES = REPO_ROOT / "conformance" / "provider" / "fixtures" / "deepwiki" / "descriptor"
V0 = FIXTURES / "legacy-v0" / "provider_descriptor.json"
V1 = FIXTURES / "legacy-v1" / "provider_descriptor.json"

#: The host serves this document; it is a byte copy with the service
#: location substituted, pinned by a conformance test.
SERVED = (
    REPO_ROOT
    / "services"
    / "elitea-subapp-host"
    / "internal"
    / "apps"
    / "deepwiki"
    / "descriptor.json"
)

#: The tools that take a question, and so can take context in front of it.
#: generate_wiki has no question; the wiki_query family resolves WHICH wiki
#: only after the model has answered, so a selection made before that would
#: be a selection against an unknown wiki.
TOOLS = ("ask", "deep_research")


def _od(pairs):
    return collections.OrderedDict(pairs)


def _arg(type_, required, description, default=...):
    pairs = [("type", type_), ("required", required), ("description", description)]
    if default is not ...:
        pairs.append(("default", default))
    return _od(pairs)


#: Appended to each tool's args_schema, in this order.
NEW_ARGS = _od(
    [
        (
            "chat_history",
            _arg(
                "JSON",
                False,
                "Prior turns as [{role: 'user'|'assistant', content: str}]; "
                "the engine folds the last four into the retrieval question",
                [],
            ),
        ),
        (
            "context_paths",
            _arg(
                "JSON",
                False,
                "Wiki page ids the reader attached to this question, as "
                "published in the pinned version's manifest. Identifiers "
                "only: page content is resolved server-side from this wiki's "
                "own artifacts, and an id that is not published in that "
                "version is refused. Repository paths and URLs are not "
                "selectable.",
                [],
            ),
        ),
        (
            "context_wiki_version_id",
            _arg(
                "String",
                False,
                "The wiki version context_paths was selected in. Required "
                "whenever context_paths is given, so a question asked "
                "against the version on screen cannot silently resolve "
                "against a newer one.",
            ),
        ),
    ]
)


#: The toolkit that gains the wiki section tools, and the tools, in order.
QUERY_TOOLKIT = "wikis_query"


def _single_message(name, description, args):
    return _od(
        [
            ("name", name),
            ("args_schema", args),
            ("description", description),
            (
                "tool_metadata",
                _od(
                    [
                        ("result_composition", "single_object"),
                        (
                            "result_objects",
                            [
                                _od(
                                    [
                                        ("object_type", "message"),
                                        ("result_target", "response"),
                                        ("result_encoding", "plain"),
                                    ]
                                )
                            ],
                        ),
                    ]
                ),
            ),
            ("tool_result_type", "String"),
            ("sync_invocation_supported", True),
            ("async_invocation_supported", True),
        ]
    )


ADDED_TOOLS = [
    _single_message(
        "search_wiki",
        "Search the referenced wiki's pages, split into heading sections, by "
        "keywords and meaning. Returns the best sections with a snippet and "
        "the marker that cites each one (<wiki_page: page_key#slug>). The "
        "referenced Wikis toolkit must have a wiki already generated.",
        _od(
            [
                ("query", _arg("String", True, "What to look for in the wiki")),
                (
                    "k",
                    _arg(
                        "Integer",
                        False,
                        "Maximum number of sections to return (1 to 20)",
                        8,
                    ),
                ),
            ]
        ),
    ),
    _single_message(
        "read_wiki_page",
        "Read one page of the referenced wiki, or one section of it, as "
        "markdown (bounded in size). Take the page_key from a search_wiki "
        "result.",
        _od(
            [
                (
                    "page_key",
                    _arg(
                        "String",
                        True,
                        "The page key a search_wiki result named; a marker "
                        "body (page_key#slug) reads that section",
                    ),
                ),
                (
                    "section",
                    _arg(
                        "String",
                        False,
                        "Optional section slug, to read only that section",
                    ),
                ),
            ]
        ),
    ),
    _single_message(
        "search_code",
        "Search the referenced wiki's indexed source code (the repository the "
        "wiki was generated from) by keywords and meaning. Returns the best "
        "matching symbols and documents with their file, lines and code. The "
        "referenced Wikis toolkit must have a wiki already generated.",
        _od(
            [
                ("query", _arg("String", True, "What code to look for")),
                (
                    "k",
                    _arg(
                        "Integer",
                        False,
                        "Maximum number of results to return (1 to 20)",
                        8,
                    ),
                ),
            ]
        ),
    ),
    _single_message(
        "search_symbols",
        "Search the referenced wiki's code index for symbols (classes, "
        "functions, modules) by name and text. Returns each symbol with "
        "its kind, the file and line range it lives at, and how many "
        "references it has. The referenced Wikis toolkit must have a wiki "
        "already generated.",
        _od(
            [
                ("query", _arg("String", True, "What symbol to look for")),
                (
                    "k",
                    _arg(
                        "Integer",
                        False,
                        "Maximum number of symbols to return (1 to 20)",
                        10,
                    ),
                ),
            ]
        ),
    ),
]


READ_SOURCE = _single_message(
    "read_source",
    "Read lines of one file of the wiki's repository at the commit the wiki "
    "was generated at (read on demand with the source toolkit's credential; "
    "nothing is stored). Use it to check the code a wiki page or a "
    "<code_source: path:Lx-Ly> citation points to.",
    _od(
        [
            (
                "path",
                _arg(
                    "String",
                    True,
                    "The file's path in the repository; a citation form "
                    "(path:L12-L30) carries its line range",
                ),
            ),
            ("start_line", _arg("Integer", False, "First line to read (from 1)")),
            ("end_line", _arg("Integer", False, "Last line to read")),
            (
                "context_lines",
                _arg(
                    "Integer",
                    False,
                    "Lines to add on each side of the range (at most 200)",
                    0,
                ),
            ),
            (
                "commit_hash",
                _arg(
                    "String",
                    False,
                    "The commit to read at; the wiki's own commit when omitted",
                ),
            ),
        ]
    ),
)

GENERATE_PAGE = _single_message(
    "generate_page",
    "Write one page of the newest wiki version again (a failed or stale "
    "page), at the version's commit, and re-index its sections. The rest of "
    "the version is unchanged.",
    _od(
        [
            (
                "page_key",
                _arg(
                    "String",
                    True,
                    "The page's key as the newest version's manifest lists it",
                ),
            ),
            (
                "wiki_version_id",
                _arg(
                    "String",
                    True,
                    "The version the page belongs to; only the newest version "
                    "is accepted",
                ),
            ),
        ]
    ),
)

#: The generating toolkit, which gains both #3994 tools.
MAIN_TOOLKIT = "Wikis"


def build() -> str:
    document = json.loads(V0.read_text(encoding="utf-8"), object_pairs_hook=collections.OrderedDict)
    for toolkit in document["provided_toolkits"]:
        for tool in toolkit.get("provided_tools", []):
            if tool["name"] not in TOOLS:
                continue
            schema = tool.setdefault("args_schema", collections.OrderedDict())
            for name, spec in NEW_ARGS.items():
                schema[name] = spec
        if toolkit.get("name") == QUERY_TOOLKIT:
            toolkit["provided_tools"].extend(ADDED_TOOLS)
            toolkit["provided_tools"].append(READ_SOURCE)
        if toolkit.get("name") == MAIN_TOOLKIT:
            toolkit["provided_tools"].extend([READ_SOURCE, GENERATE_PAGE])
    return json.dumps(document, indent=2, ensure_ascii=False) + "\n"


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true")
    args = parser.parse_args()
    built = build()
    if args.check:
        if V1.read_text(encoding="utf-8") != built:
            print("legacy-v1 is not what this tool builds; re-run it", file=sys.stderr)
            return 1
        if SERVED.read_text(encoding="utf-8") != built:
            print(
                f"{SERVED} has drifted from the legacy-v1 fixture; re-run this tool",
                file=sys.stderr,
            )
            return 1
        print("ok")
        return 0
    V1.parent.mkdir(parents=True, exist_ok=True)
    V1.write_text(built, encoding="utf-8")
    SERVED.write_text(built, encoding="utf-8")
    print(f"wrote {V1} and {SERVED}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
