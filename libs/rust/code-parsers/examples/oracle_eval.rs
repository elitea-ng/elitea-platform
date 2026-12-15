#![allow(
    clippy::unwrap_used,
    clippy::expect_used,
    clippy::too_many_lines,
    clippy::print_stdout,
    clippy::print_stderr,
    reason = "oracle benchmark CLI"
)]

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::time::Instant;

use elitea_code_parsers::contract::{ContractedEdge, ContractionStats, contract_repository};
use elitea_code_parsers::linkers::{LinkerStats, link_repository};
use elitea_code_parsers::model::ParseResult;
use elitea_code_parsers::{ParseOptions, Sources, parser_for};
use serde::Serialize;

#[derive(Serialize)]
struct EvalOutput {
    mode: String,
    language: String,
    file_count: usize,
    parse_ms: u128,
    include_cap_truncated_files: usize,
    files: BTreeMap<String, ParseResult>,
    linker_stats: Option<LinkerStats>,
    contract_stats: Option<ContractionStats>,
    contracted_edges: Vec<ContractedEdge>,
}

fn lang_for_ext(path: &Path) -> Option<&'static str> {
    let ext = path.extension()?.to_str()?.to_ascii_lowercase();
    match ext.as_str() {
        "py" => Some("python"),
        "ts" | "tsx" => Some("typescript"),
        "js" | "jsx" | "mjs" | "cjs" => Some("javascript"),
        "java" => Some("java"),
        "go" => Some("go"),
        "cpp" | "cc" | "cxx" | "c" | "h" | "hpp" | "ipp" | "inl" | "tcc" | "hh" | "hxx" => {
            Some("cpp")
        }
        "rs" => Some("rust"),
        "cs" => Some("csharp"),
        _ => None,
    }
}

fn is_text_sidecar(path: &Path) -> bool {
    path.extension().and_then(|e| e.to_str()).is_some_and(|e| {
        e.eq_ignore_ascii_case("sql")
            || e.eq_ignore_ascii_case("ddl")
            || e.eq_ignore_ascii_case("proto")
            || e.eq_ignore_ascii_case("graphql")
            || e.eq_ignore_ascii_case("gql")
    })
}

fn collect_files(root: &Path, dir: &Path, out: &mut Vec<PathBuf>) {
    let Ok(entries) = std::fs::read_dir(dir) else {
        return;
    };
    let mut sorted: Vec<_> = entries.filter_map(Result::ok).collect();
    sorted.sort_by_key(std::fs::DirEntry::file_name);
    for entry in sorted {
        let p = entry.path();
        let name = entry.file_name();
        let name_str = name.to_string_lossy();
        if p.is_dir() {
            if matches!(
                name_str.as_ref(),
                "target"
                    | ".git"
                    | "bin"
                    | "obj"
                    | "node_modules"
                    | "__pycache__"
                    | ".venv"
                    | "venv"
                    | "dist"
                    | ".next"
                    | ".pytest_cache"
                    | ".mypy_cache"
            ) {
                continue;
            }
            collect_files(root, &p, out);
        } else if p.is_file() {
            let rel = p.strip_prefix(root).unwrap_or(&p);
            let _ = rel;
            out.push(p);
        }
    }
}

fn main() {
    let args: Vec<String> = std::env::args().collect();
    if args.len() < 4 {
        eprintln!("Usage: oracle_eval <baseline|ekg_v2> <language|polyglot> <corpus_dir>");
        std::process::exit(2);
    }
    let mode = args[1].as_str();
    let target_lang = args[2].as_str();
    let root = PathBuf::from(&args[3]);
    let with_linkers = args.iter().skip(4).any(|a| a == "--with-linkers");
    let enhanced = match mode {
        "baseline" => false,
        "ekg_v2" => true,
        other => {
            eprintln!("Unknown mode: {other}");
            std::process::exit(2);
        }
    };

    let mut all_paths = Vec::new();
    collect_files(&root, &root, &mut all_paths);

    let mut by_lang: BTreeMap<String, Vec<String>> = BTreeMap::new();
    let mut source_texts: BTreeMap<String, String> = BTreeMap::new();

    for abs in all_paths {
        let rel = abs
            .strip_prefix(&root)
            .unwrap_or(&abs)
            .to_string_lossy()
            .replace('\\', "/");
        let file_name = abs.file_name().and_then(|n| n.to_str());
        let is_cargo = file_name == Some("Cargo.toml");
        let is_gomod = file_name == Some("go.mod");
        let is_json = abs
            .extension()
            .and_then(|e| e.to_str())
            .is_some_and(|e| e.eq_ignore_ascii_case("json"))
            && std::fs::metadata(&abs).is_ok_and(|m| m.len() <= 262_144);
        if target_lang != "polyglot" {
            let keep_manifest = match target_lang {
                "rust" => is_cargo,
                "go" => is_gomod,
                "typescript" | "javascript" => is_json,
                _ => false,
            };
            if lang_for_ext(&abs) != Some(target_lang) && !keep_manifest {
                continue;
            }
        } else if lang_for_ext(&abs).is_none()
            && !is_text_sidecar(&abs)
            && !is_cargo
            && !is_gomod
            && !is_json
        {
            continue;
        }
        let Ok(raw_bytes) = std::fs::read(&abs) else {
            continue;
        };
        let text = String::from_utf8_lossy(&raw_bytes).into_owned();
        source_texts.insert(rel.clone(), text);
        if let Some(lang) = lang_for_ext(&abs) {
            by_lang.entry(lang.to_owned()).or_default().push(rel);
        }
    }

    let bytes_map: BTreeMap<String, &[u8]> = source_texts
        .iter()
        .map(|(k, v)| (k.clone(), v.as_bytes()))
        .collect();
    let opts = if enhanced {
        ParseOptions::ekg_v2()
    } else {
        ParseOptions::default()
    };

    let started = Instant::now();
    let mut parsed: BTreeMap<String, ParseResult> = BTreeMap::new();
    for (lang, mut files) in by_lang {
        files.sort();
        if let Some(parser) = parser_for(&lang) {
            parsed.extend(parser.parse_with(&files, Sources::MemoryOnly(&bytes_map), opts));
        }
    }

    let (files, linker_stats, contract_stats, contracted_edges) = if enhanced {
        let (linked, lstats) = if target_lang == "polyglot" || with_linkers {
            let (l, s) = link_repository(&parsed, &source_texts);
            (l, Some(s))
        } else {
            (parsed, None)
        };
        let contracted = contract_repository(&linked);
        (linked, lstats, Some(contracted.stats), contracted.edges)
    } else {
        (parsed, None, None, Vec::new())
    };
    let parse_ms = started.elapsed().as_millis();

    let include_cap_truncated_files = files
        .values()
        .filter(|res| {
            res.warnings
                .iter()
                .any(|w| w.starts_with("cpp_include_cap_truncated"))
        })
        .count();

    let out = EvalOutput {
        mode: mode.to_owned(),
        language: target_lang.to_owned(),
        file_count: files.len(),
        parse_ms,
        include_cap_truncated_files,
        files,
        linker_stats,
        contract_stats,
        contracted_edges,
    };
    println!(
        "{}",
        serde_json::to_string(&out).expect("serialize eval output")
    );
}
