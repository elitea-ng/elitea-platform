//! `ParseOptions::exact_offsets`: names and positions after a multi-byte
//! character, per language.
//!
//! The Python engines read C++ and TypeScript node text, and Java, C# and
//! JavaScript positions, with byte offsets on code points. Every file below
//! has non-ASCII text before its symbols. With the option, each symbol's name
//! is its source text and its range starts on the line it is on. Without it,
//! the output is the Python engine's, shift included; the crate's goldens
//! hold that output unchanged.

use elitea_code_parsers::model::{ParseResult, Symbol};
use elitea_code_parsers::{ParseOptions, Sources, parser_for};
use std::collections::BTreeMap;

/// One file of `language` parsed from memory, with or without the option.
fn parse(language: &str, path: &str, text: &str, exact: bool) -> ParseResult {
    let parser = parser_for(language).unwrap_or_else(|| panic!("no parser for {language}"));
    let files = BTreeMap::from([(path.to_owned(), text.as_bytes())]);
    let paths = vec![path.to_owned()];
    let options = if exact {
        ParseOptions::default().with_exact_offsets()
    } else {
        ParseOptions::default()
    };
    let mut results = parser.parse_with(&paths, Sources::Memory(&files), options);
    results
        .remove(path)
        .unwrap_or_else(|| panic!("{path} not parsed"))
}

fn names(result: &ParseResult) -> Vec<&str> {
    result.symbols.iter().map(|s| s.name.as_str()).collect()
}

/// The line a symbol named `name` starts on.
fn line_of(result: &ParseResult, name: &str) -> u32 {
    let symbol: &Symbol = result
        .symbols
        .iter()
        .find(|s| s.name == name)
        .unwrap_or_else(|| panic!("no symbol {name}: {:?}", names(result)));
    symbol.range.start.line
}

/// The 1-based line of `text` that holds the first `needle`.
fn line_in(text: &str, needle: &str) -> u32 {
    let at = text
        .find(needle)
        .unwrap_or_else(|| panic!("{needle} not in the text"));
    u32::try_from(text[..at].matches('\n').count() + 1).unwrap_or(u32::MAX)
}

const CPP: &str = "// déjà vu: ééééééééééé\nstruct Café { int été; };\nclass Widget {\npublic:\n  int label() const { return 1; }\n};\n";

#[test]
fn cpp_names_are_their_source_text() {
    let exact = parse("cpp", "unicode.cpp", CPP, true);
    for name in ["Café", "été", "Widget", "label"] {
        assert!(names(&exact).contains(&name), "{name}: {:?}", names(&exact));
    }
    let python = parse("cpp", "unicode.cpp", CPP, false);
    assert!(
        !names(&python).contains(&"Widget"),
        "without the option the Python engine's shifted names stay: {:?}",
        names(&python)
    );
}

const TS: &str = "// Größe — ééééééééééé\nexport class Panel {\n  render(): string { return 'é'; }\n}\nexport function helper(): number { return 1; }\n";

#[test]
fn typescript_names_are_their_source_text() {
    let exact = parse("typescript", "panel.ts", TS, true);
    for name in ["Panel", "render", "helper"] {
        assert!(names(&exact).contains(&name), "{name}: {:?}", names(&exact));
    }
    let python = parse("typescript", "panel.ts", TS, false);
    assert!(
        !names(&python).contains(&"helper"),
        "without the option the Python engine's shifted names stay: {:?}",
        names(&python)
    );
}

/// Enough multi-byte characters on the first line that a byte offset read as
/// a code-point index runs past the next newlines.
const PAD: &str = "éééééééééééééééééééééééééééééééééééééééé";

#[test]
fn java_ranges_start_on_their_line() {
    let text = format!("// {PAD}\nclass A {{\n  void m() {{}}\n\n  void n() {{}}\n}}\n");
    let exact = parse("java", "A.java", &text, true);
    assert_eq!(line_of(&exact, "m"), line_in(&text, "void m"));
    assert_eq!(line_of(&exact, "n"), line_in(&text, "void n"));
    let python = parse("java", "A.java", &text, false);
    assert_ne!(
        line_of(&python, "n"),
        line_in(&text, "void n"),
        "the Python engine's line"
    );
}

#[test]
fn csharp_ranges_start_on_their_line() {
    let text = format!("// {PAD}\nclass A {{\n  void M() {{}}\n\n  void N() {{}}\n}}\n");
    let exact = parse("csharp", "A.cs", &text, true);
    assert_eq!(line_of(&exact, "M"), line_in(&text, "void M"));
    assert_eq!(line_of(&exact, "N"), line_in(&text, "void N"));
    let python = parse("csharp", "A.cs", &text, false);
    assert_ne!(
        line_of(&python, "N"),
        line_in(&text, "void N"),
        "the Python engine's line"
    );
}

#[test]
fn javascript_ranges_start_on_their_line() {
    let text = format!(
        "// {PAD}\nconst a = 1;\n\nfunction first() {{ return a; }}\n\nfunction second() {{ return 2; }}\n"
    );
    let exact = parse("javascript", "a.js", &text, true);
    assert_eq!(line_of(&exact, "first"), line_in(&text, "function first"));
    assert_eq!(line_of(&exact, "second"), line_in(&text, "function second"));
    let python = parse("javascript", "a.js", &text, false);
    assert_ne!(
        line_of(&python, "second"),
        line_in(&text, "function second"),
        "the Python engine's line"
    );
}

/// The column with the option counts UTF-8 bytes from the line's start, as
/// tree-sitter's points do: the declaration after `/* é */` starts at its
/// byte column, which is one more than its code-point column.
#[test]
fn columns_count_bytes() {
    for (language, path, line, needle) in [
        ("java", "A.java", "  /* é */ void m() {}", "void m"),
        ("csharp", "A.cs", "  /* é */ void M() {}", "void M"),
        (
            "javascript",
            "a.js",
            "/* é */ function first() { return 1; }",
            "function first",
        ),
    ] {
        let text = if language == "javascript" {
            format!("// {PAD}\n{line}\n")
        } else {
            format!("// {PAD}\nclass A {{\n{line}\n}}\n")
        };
        let at = line.find(needle).unwrap_or_else(|| panic!("{needle}"));
        let bytes = u32::try_from(at).unwrap_or(u32::MAX);
        let chars = u32::try_from(line[..at].chars().count()).unwrap_or(u32::MAX);
        assert_ne!(bytes, chars, "the case needs a multi-byte character before");
        let exact = parse(language, path, &text, true);
        let name = needle.rsplit(' ').next().unwrap_or(needle);
        let symbol = exact
            .symbols
            .iter()
            .find(|s| s.name == name)
            .unwrap_or_else(|| panic!("{language}: no {name}: {:?}", names(&exact)));
        assert_eq!(
            symbol.range.start.line,
            line_in(&text, needle),
            "{language}"
        );
        assert_eq!(
            symbol.range.start.column, bytes,
            "{language}: columns in bytes"
        );
    }
}

/// One file of `language` parsed from memory as raw bytes.
fn parse_bytes(language: &str, path: &str, bytes: &[u8], exact: bool) -> ParseResult {
    let parser = parser_for(language).unwrap_or_else(|| panic!("no parser for {language}"));
    let files = BTreeMap::from([(path.to_owned(), bytes)]);
    let paths = vec![path.to_owned()];
    let options = if exact {
        ParseOptions::default().with_exact_offsets()
    } else {
        ParseOptions::default()
    };
    let mut results = parser.parse_with(&paths, Sources::Memory(&files), options);
    results
        .remove(path)
        .unwrap_or_else(|| panic!("{path} not parsed"))
}

/// Hostile text under the option, each case beside its clean twin (the same
/// code without the hostile part): four-byte characters in names and
/// comments (the twin has an ASCII letter for each), bytes that are not UTF-8
/// (C++ and TypeScript drop them, as their twin never had them; Java, C# and
/// JavaScript refuse the file with a decode error), and CRLF line ends (the
/// twin has LF). Each parses without a panic and gives its twin's number of
/// symbols, relationships and errors: the option changes where a name is
/// read, never how much is parsed. Where the twin's text is the same after
/// decoding, the names are the twin's too.
#[test]
#[allow(clippy::too_many_lines)] // one table of cases
fn hostile_text_parses_like_its_clean_twin() {
    let wide = "\u{1d518}".repeat(64);
    let plain = "x".repeat(64);
    let cases: Vec<(&str, &str, Vec<u8>, String, bool)> = vec![
        (
            "cpp",
            "w.cpp",
            format!("// {wide}\nstruct S{wide} {{ int v{wide}; }};\nint f() {{ return 1; }}\n")
                .into_bytes(),
            format!("// {plain}\nstruct S{plain} {{ int v{plain}; }};\nint f() {{ return 1; }}\n"),
            false,
        ),
        (
            "typescript",
            "w.ts",
            format!("// {wide}\nexport class C{wide} {{ m(): number {{ return 1; }} }}\n")
                .into_bytes(),
            format!("// {plain}\nexport class C{plain} {{ m(): number {{ return 1; }} }}\n"),
            false,
        ),
        (
            "java",
            "W.java",
            format!("// {wide}\nclass W {{ void m{wide}() {{}} }}\n").into_bytes(),
            format!("// {plain}\nclass W {{ void m{plain}() {{}} }}\n"),
            false,
        ),
        (
            "csharp",
            "W.cs",
            format!("// {wide}\nclass W {{ void M{wide}() {{}} }}\n").into_bytes(),
            format!("// {plain}\nclass W {{ void M{plain}() {{}} }}\n"),
            false,
        ),
        (
            "javascript",
            "w.js",
            format!("// {wide}\nfunction f{wide}() {{ return 1; }}\n").into_bytes(),
            format!("// {plain}\nfunction f{plain}() {{ return 1; }}\n"),
            false,
        ),
        (
            "cpp",
            "x.cpp",
            b"// \xff\xfe\xc3\nstruct S { int v; };\nint f() { return 1; }\n".to_vec(),
            "// \nstruct S { int v; };\nint f() { return 1; }\n".to_owned(),
            true,
        ),
        (
            "typescript",
            "x.ts",
            b"// \xff\xc3\nexport function f(): number { return 1; }\n".to_vec(),
            "// \nexport function f(): number { return 1; }\n".to_owned(),
            true,
        ),
        (
            "cpp",
            "r.cpp",
            b"// \xc3\xa9\r\nstruct S { int v; };\r\nint f() { return 1; }\r\n".to_vec(),
            "// \u{e9}\nstruct S { int v; };\nint f() { return 1; }\n".to_owned(),
            true,
        ),
        (
            "typescript",
            "r.ts",
            b"// \xc3\xa9\r\nexport function f(): number {\r\n  return 1;\r\n}\r\n".to_vec(),
            "// \u{e9}\nexport function f(): number {\n  return 1;\n}\n".to_owned(),
            true,
        ),
        (
            "java",
            "R.java",
            b"// \xc3\xa9\r\nclass R {\r\n  void m() {}\r\n}\r\n".to_vec(),
            "// \u{e9}\nclass R {\n  void m() {}\n}\n".to_owned(),
            true,
        ),
        (
            "csharp",
            "R.cs",
            b"// \xc3\xa9\r\nclass R {\r\n  void M() {}\r\n}\r\n".to_vec(),
            "// \u{e9}\nclass R {\n  void M() {}\n}\n".to_owned(),
            true,
        ),
        (
            "javascript",
            "r.js",
            b"// \xc3\xa9\r\nfunction f() {\r\n  return 1;\r\n}\r\n".to_vec(),
            "// \u{e9}\nfunction f() {\n  return 1;\n}\n".to_owned(),
            true,
        ),
    ];
    for (language, path, bytes, twin, same_names) in &cases {
        let hostile = parse_bytes(language, path, bytes, true);
        let clean = parse_bytes(language, path, twin.as_bytes(), true);
        assert!(
            !clean.symbols.is_empty(),
            "{language} {path}: the twin parses"
        );
        assert_eq!(
            hostile.symbols.len(),
            clean.symbols.len(),
            "{language} {path}: symbols"
        );
        assert_eq!(
            hostile.relationships.len(),
            clean.relationships.len(),
            "{language} {path}: relationships"
        );
        assert_eq!(
            hostile.errors.len(),
            clean.errors.len(),
            "{language} {path}: errors"
        );
        if *same_names {
            assert_eq!(names(&hostile), names(&clean), "{language} {path}: names");
        }
    }
    // Java, C# and JavaScript refuse bytes that are not UTF-8, with the option
    // as without it: an error, never a panic.
    for (language, path) in [
        ("java", "X.java"),
        ("csharp", "X.cs"),
        ("javascript", "x.js"),
    ] {
        let bytes = b"// \xff\nclass X { void m() {} }\n";
        let exact = parse_bytes(language, path, bytes, true);
        let python = parse_bytes(language, path, bytes, false);
        assert!(!exact.errors.is_empty(), "{language}: a decode error");
        assert_eq!(exact.errors, python.errors, "{language}: the same error");
    }
}

/// The parsers without the quirk (Python, Go, Rust, Kotlin, Swift) read
/// tree-sitter's bytes and points already: the option changes nothing for
/// them, on a file with multi-byte text before its symbols.
#[test]
fn languages_without_the_quirk_ignore_the_option() {
    for (language, path, text) in [
        (
            "python",
            "a.py",
            "# déjà vu ééé\ndef caf\u{e9}():\n    return helper()\n\ndef helper():\n    return 1\n",
        ),
        (
            "go",
            "a.go",
            "// déjà vu ééé\npackage a\n\nfunc Café() int { return helper() }\n\nfunc helper() int { return 1 }\n",
        ),
        (
            "rust",
            "a.rs",
            "// déjà vu ééé\nfn café() -> u32 { helper() }\n\nfn helper() -> u32 { 1 }\n",
        ),
        (
            "kotlin",
            "A.kt",
            "// déjà vu ééé\nclass Café {\n    fun m(): Int = helper()\n}\n\nfun helper(): Int = 1\n",
        ),
        (
            "swift",
            "a.swift",
            "// déjà vu ééé\nclass Café {\n    func m() -> Int { return helper() }\n}\n\nfunc helper() -> Int { return 1 }\n",
        ),
    ] {
        let exact = parse(language, path, text, true);
        let python = parse(language, path, text, false);
        assert!(!exact.symbols.is_empty(), "{language}: parsed");
        assert_eq!(exact.symbols, python.symbols, "{language}");
        assert_eq!(exact.relationships, python.relationships, "{language}");
        assert_eq!(exact.errors, python.errors, "{language}");
    }
}

/// An ASCII file parses the same with or without the option.
#[test]
fn ascii_files_are_unchanged() {
    for (language, path, text) in [
        ("cpp", "a.cpp", "class W { int f() const { return 1; } };\n"),
        (
            "typescript",
            "a.ts",
            "export function f(): number { return 1; }\n",
        ),
        ("java", "A.java", "class A { void m() {} }\n"),
        ("csharp", "A.cs", "class A { void M() {} }\n"),
        ("javascript", "a.js", "function f() { return 1; }\n"),
    ] {
        let exact = parse(language, path, text, true);
        let python = parse(language, path, text, false);
        assert_eq!(exact.symbols, python.symbols, "{language}");
        assert_eq!(exact.relationships, python.relationships, "{language}");
    }
}

/// The name-equals-slice check on a real tree, for evidence: every symbol of
/// `CODE_PARSERS_EXACT_TREE` (a directory) of `CODE_PARSERS_EXACT_LANGUAGE`
/// parsed with the option has a name that is a substring of the lines its
/// range spans, and holds no source text (no newline, brace, parenthesis or
/// semicolon; C++ `operator` names aside). Prints the counts.
#[test]
#[ignore = "evidence on a local tree: set CODE_PARSERS_EXACT_TREE and CODE_PARSERS_EXACT_LANGUAGE"]
#[allow(clippy::too_many_lines, reason = "tree-level parity diagnostic test")]
fn names_equal_their_source_on_a_tree() {
    let (Ok(root), Ok(language)) = (
        std::env::var("CODE_PARSERS_EXACT_TREE"),
        std::env::var("CODE_PARSERS_EXACT_LANGUAGE"),
    ) else {
        return;
    };
    let extensions: &[&str] = match language.as_str() {
        "cpp" => &[
            "h", "hpp", "hh", "hxx", "ipp", "inl", "tcc", "cc", "cpp", "cxx",
        ],
        "typescript" => &["ts", "tsx"],
        "java" => &["java"],
        "csharp" => &["cs"],
        "javascript" => &["js", "jsx", "mjs"],
        other => panic!("no extensions for {other}"),
    };
    let mut paths = Vec::new();
    let mut stack = vec![std::path::PathBuf::from(&root)];
    while let Some(dir) = stack.pop() {
        for entry in std::fs::read_dir(&dir).into_iter().flatten().flatten() {
            let path = entry.path();
            let name = entry.file_name();
            let skip = [
                "node_modules",
                ".git",
                "dist",
                "build",
                "target",
                "bin",
                "obj",
            ];
            if path.is_dir() && !skip.iter().any(|s| name == *s) {
                stack.push(path);
            } else if path
                .extension()
                .and_then(|e| e.to_str())
                .is_some_and(|e| extensions.contains(&e))
            {
                paths.push(path.to_string_lossy().into_owned());
            }
        }
    }
    paths.sort();
    let parser = parser_for(&language).unwrap_or_else(|| panic!("no parser for {language}"));
    let options = ParseOptions::default().with_exact_offsets();
    let results = parser.parse_with(&paths, Sources::Disk, options);
    let python = parser.parse_with(&paths, Sources::Disk, ParseOptions::default());
    // Evidence only: per file, the names with the option that the default
    // mode does not give (as multisets, so the order of symbols is no part).
    let changed: usize = results
        .iter()
        .map(|(path, exact)| {
            let mut old: BTreeMap<&str, usize> = BTreeMap::new();
            for symbol in python.get(path).map_or(&[][..], |r| r.symbols.as_slice()) {
                *old.entry(symbol.name.as_str()).or_default() += 1;
            }
            exact
                .symbols
                .iter()
                .filter(|symbol| match old.get_mut(symbol.name.as_str()) {
                    Some(left) if *left > 0 => {
                        *left -= 1;
                        false
                    }
                    _ => true,
                })
                .count()
        })
        .sum();
    // Evidence only: symbols the default mode loses or gains, and in how
    // many files its count differs.
    let default_symbols: usize = python.values().map(|r| r.symbols.len()).sum();
    let exact_symbols: usize = results.values().map(|r| r.symbols.len()).sum();
    let count_differs = results
        .iter()
        .filter(|(path, exact)| {
            python.get(*path).map(|r| r.symbols.len()) != Some(exact.symbols.len())
        })
        .count();
    let (mut symbols, mut off_line, mut source_text) = (0_usize, Vec::new(), Vec::new());
    for (path, result) in &results {
        let Ok(text) = std::fs::read_to_string(path) else {
            continue;
        };
        let lines: Vec<&str> = text.lines().collect();
        for symbol in &result.symbols {
            if symbol.name.is_empty() {
                continue;
            }
            symbols += 1;
            let name = symbol.name.as_str();
            if !name.starts_with("operator") && name.contains(['\n', '{', '}', '(', ')', ';']) {
                source_text.push(format!("{path}:{} {name:?}", symbol.range.start.line));
                continue;
            }
            let first = usize::try_from(symbol.range.start.line)
                .unwrap_or(0)
                .saturating_sub(1);
            let last = usize::try_from(symbol.range.end.line)
                .unwrap_or(0)
                .min(lines.len());
            let spanned = lines.get(first..last.max(first)).unwrap_or(&[]).join("\n");
            // A synthetic name (`<anonymous_enum:member>`) is checked by the
            // source name it wraps.
            let bare = name.trim_start_matches('<').trim_end_matches('>');
            if !spanned.contains(bare.rsplit(['.', ':']).next().unwrap_or(bare)) {
                off_line.push(format!("{path}:{} {name:?}", symbol.range.start.line));
            }
        }
    }
    eprintln!(
        "{language} {root}: files {}, symbols {symbols}, names changed by the option {changed}, names holding source text {}, names not on their lines {}; all symbols with the option {exact_symbols}, in the default mode {default_symbols}, files whose count differs {count_differs}",
        results.len(),
        source_text.len(),
        off_line.len()
    );
    for example in source_text.iter().chain(&off_line).take(20) {
        eprintln!("  {example}");
    }
    assert!(source_text.is_empty(), "names holding source text");
    assert!(off_line.is_empty(), "names not on their lines");
}
