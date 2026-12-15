//! The Python parser: the Python engine's `PythonParser`
//! (`python_parser.py`), which walks the stdlib `ast` module.
//!
//! The Python parser does not use tree-sitter, so this port parses with
//! tree-sitter-python and first rebuilds the tree Python 3.12's `ast`
//! would build (`lower` → `ast`); the visitors (`extract`) are then
//! the Python visitors over that tree, `ast.unparse` included (`unparse`).
//!
//! `parse_multiple_files`, as Python runs it:
//!
//! 1. every file alone (`parse_file`), in parallel: symbols, relationships
//!    with only the file's own classes known, fields, module info, then
//!    `validate_result`;
//! 2. the registries, filled from the files that produced symbols in the
//!    caller's sorted order — a name defined twice resolves to the LAST
//!    file, as Python's dict assignment;
//! 3. for each such file, relationships extracted AGAIN with every class
//!    of the repository known (a call of another file's class becomes
//!    `creates`) and NOT validated — Python quirk: duplicates, orphans and
//!    the field `defines` edges at `0:0` stay — then cross-file `target_file`
//!    for inheritance, calls and references.
//!
//! `_global_symbol_registry` is written but never read by the Python
//! parser, so it is not built here.

mod ast;
mod extract;
mod facts;
mod lower;
pub mod text;
mod unparse;

#[cfg(test)]
mod tests;

use super::LanguageParser;
use super::ParseOptions;
use super::input::Sources;
use super::limits;
use super::model::{ParseResult, Relationship, RelationshipType, SymbolType};
use rayon::prelude::*;
use serde_json::Value;
use std::collections::{BTreeMap, HashMap, HashSet};

/// The Python [`LanguageParser`].
#[derive(Debug, Default, Clone, Copy)]
pub struct PythonParser;

impl LanguageParser for PythonParser {
    fn language(&self) -> &'static str {
        "python"
    }

    fn parse_sources(
        &self,
        files: &[String],
        sources: Sources<'_>,
    ) -> BTreeMap<String, ParseResult> {
        self.parse_with(files, sources, ParseOptions::default())
    }

    fn parse_with(
        &self,
        files: &[String],
        sources: Sources<'_>,
        options: ParseOptions,
    ) -> BTreeMap<String, ParseResult> {
        let run = || {
            let parsed: Vec<Parsed> = files
                .par_iter()
                .map(|path| parse_path(path, sources))
                .collect();
            link(files, parsed, options)
        };
        // Lowering and the visitors recurse once per tree level; files may
        // nest up to `limits::MAX_TREE_DEPTH` levels, more than a default
        // 2 MiB thread stack holds.
        limits::on_worker_pool("Python", STACK_SIZE, run).unwrap_or_else(|error| {
            files
                .iter()
                .map(|path| (path.clone(), failed(path, error.clone())))
                .collect()
        })
    }
}

/// The stack of each parsing thread (address space; only touched pages
/// are committed).
const STACK_SIZE: usize = limits::LARGEST_PARSER_STACK;

/// One file after pass 1, with its tree kept for the re-extraction.
pub(crate) struct Parsed {
    result: ParseResult,
    module: Option<Vec<ast::Stmt>>,
}

/// Read and parse one file as `PythonParser.parse_file`.
fn parse_path(path: &str, sources: Sources<'_>) -> Parsed {
    match read_python_text(path, sources) {
        Ok(source) => {
            limits::with_output_budget(|| parse_source(path, &source)).unwrap_or_else(|error| {
                Parsed {
                    result: failed(path, error),
                    module: None,
                }
            })
        }
        Err(error) => Parsed {
            result: failed(path, format!("Parse error: {error}")),
            module: None,
        },
    }
}

/// `parse_file` on decoded text.
pub(crate) fn parse_source(path: &str, source: &str) -> Parsed {
    match lower::parse_module(source) {
        Ok(module) => {
            if recursion_limit_hit(&module) {
                return Parsed {
                    result: failed(path, "Parse error: maximum recursion depth exceeded"),
                    module: None,
                };
            }
            Parsed {
                result: extract::extract_file(path, source, &module),
                module: Some(module),
            }
        }
        Err(error) if error.too_deep => Parsed {
            result: failed(path, format!("Parse error: {}", error.message)),
            module: None,
        },
        Err(error) => {
            let message = match error.line {
                Some(line) => format!(
                    "Syntax error: {} ({}, line {line})",
                    error.message,
                    basename(path)
                ),
                None => format!("Syntax error: {}", error.message),
            };
            Parsed {
                result: failed(path, message),
                module: None,
            }
        }
    }
}

fn basename(path: &str) -> &str {
    path.rsplit('/').next().unwrap_or(path)
}

fn failed(path: &str, error: impl Into<String>) -> ParseResult {
    let mut result = ParseResult::new(path, "python");
    result.errors.push(error.into());
    result
}

/// Read a file as `open(path, 'r', encoding='utf-8').read()`: STRICT UTF-8
/// (Python quirk: unlike the tree-sitter parsers there is no
/// `errors='replace'`, so a bad byte fails the file) and universal newlines
/// (`\r\n` and a lone `\r` become `\n`, which moves byte columns).
fn read_python_text(path: &str, sources: Sources<'_>) -> Result<String, String> {
    let bytes = sources.read(path).map_err(|error| match error.kind() {
        std::io::ErrorKind::NotFound => {
            format!("[Errno 2] No such file or directory: '{path}'")
        }
        _ => error.to_string(),
    })?;
    let text = match String::from_utf8(bytes.into_owned()) {
        Ok(text) => text,
        Err(error) => {
            let utf8 = error.utf8_error();
            let position = utf8.valid_up_to();
            let byte = error.as_bytes().get(position).copied().unwrap_or(0);
            let reason = match utf8.error_len() {
                None => "unexpected end of data",
                Some(_) if (0x80..0xc2).contains(&byte) || byte >= 0xf5 => "invalid start byte",
                Some(_) => "invalid continuation byte",
            };
            return Err(format!(
                "'utf-8' codec can't decode byte 0x{byte:02x} in position {position}: {reason}"
            ));
        }
    };
    if text.contains('\r') {
        Ok(text.replace("\r\n", "\n").replace('\r', "\n"))
    } else {
        Ok(text)
    }
}

/// Python's visitors recurse, and Python raises `RecursionError` past
/// 1000 frames; `parse_file` reports it as a parse error with no symbols.
/// The deepest frame stack each visitor reaches is modelled here node by
/// node, calibrated on the reference run (`x = 1 + … + 1` passes with 492
/// terms, `return a.b…b` with 326 attributes).
fn recursion_limit_hit(module: &[ast::Stmt]) -> bool {
    let symbols = module
        .iter()
        .map(|s| frames(ast::Node::Stmt(s), Visitor::Symbols))
        .max()
        .unwrap_or(0)
        + 3;
    let relationships = module
        .iter()
        .map(|s| frames(ast::Node::Stmt(s), Visitor::Relationships))
        .max()
        .unwrap_or(0)
        + 2;
    symbols.max(relationships) > MAX_FRAMES
}

/// The visitor whose frames [`frames`] counts.
#[derive(Clone, Copy, PartialEq, Eq)]
enum Visitor {
    Symbols,
    Relationships,
}

/// The most frames visiting `node` stacks: `visit` + `generic_visit` (2),
/// one more for a `visit_X` that calls `generic_visit` (3), `_visit_function`
/// one more again (4); a context or operator object is itself visited (2).
fn frames(node: ast::Node<'_>, visitor: Visitor) -> usize {
    use ast::{ExprKind, Node, StmtKind};
    let (own, leaf) = match node {
        Node::Stmt(stmt) => match (&stmt.kind, visitor) {
            (StmtKind::FunctionDef(_), _) => (4, 0),
            (StmtKind::ClassDef(_), _)
            | (StmtKind::Assign { .. } | StmtKind::AnnAssign { .. }, Visitor::Symbols)
            | (StmtKind::Import(_) | StmtKind::ImportFrom { .. }, Visitor::Relationships) => (3, 2),
            (StmtKind::Import(_) | StmtKind::ImportFrom { .. } | StmtKind::AugAssign { .. }, _) => {
                (2, 2)
            }
            _ => (2, 0),
        },
        Node::Expr(expr) => {
            let own = match (&expr.kind, visitor) {
                (
                    ExprKind::Call { .. } | ExprKind::Attribute { .. } | ExprKind::Name { .. },
                    Visitor::Relationships,
                ) => 3,
                _ => 2,
            };
            let leaf = match &expr.kind {
                ExprKind::Name { .. }
                | ExprKind::Attribute { .. }
                | ExprKind::Subscript { .. }
                | ExprKind::Starred { .. }
                | ExprKind::List { .. }
                | ExprKind::Tuple { .. }
                | ExprKind::BoolOp { .. }
                | ExprKind::BinOp { .. }
                | ExprKind::UnaryOp { .. }
                | ExprKind::Compare { .. } => 2,
                _ => 0,
            };
            (own, leaf)
        }
        _ => (2, 0),
    };
    let mut deepest = leaf;
    ast::for_each_child(node, &mut |child| {
        deepest = deepest.max(frames(child, visitor));
    });
    own + deepest
}

/// The frame budget left to the visitors under the reference run.
const MAX_FRAMES: usize = 991;

/// `_global_class_locations` and `_global_function_locations`: name →
/// index of the defining file (last file in sorted order wins).
#[derive(Default)]
struct Registries {
    classes: HashMap<String, usize>,
    functions: HashMap<String, usize>,
    prod_classes: HashMap<String, usize>,
    prod_functions: HashMap<String, usize>,
    abs_mod_to_files: HashMap<String, Vec<usize>>,
    rel_path_to_files: HashMap<String, Vec<usize>>,
    py_inits: HashSet<String>,
    file_defs: Vec<HashSet<String>>,
    file_classes: Vec<HashSet<String>>,
    file_class_methods: Vec<HashMap<(String, String), String>>,
}

const MAX_REEXPORT_HOPS: usize = 2;

#[derive(Clone)]
struct RawImportBinding {
    orig_name: String,
    level: u32,
    base_mod: Option<String>,
    is_from: bool,
    has_asname: bool,
    line: u32,
}

#[derive(Clone, Default)]
struct ResolvedImport {
    orig_name: String,
    module_files: Vec<usize>,
    origin_files: Vec<usize>,
}

fn strip_py_ext(path: &str) -> &str {
    path.strip_suffix(".py")
        .or_else(|| path.strip_suffix(".pyi"))
        .unwrap_or(path)
}

fn normalized_py_mod_path(path: &str) -> String {
    let no_ext = strip_py_ext(path);
    if no_ext == "__init__" {
        String::new()
    } else if let Some(pkg) = no_ext.strip_suffix("/__init__") {
        pkg.to_owned()
    } else {
        no_ext.to_owned()
    }
}

pub(super) fn canonical_py_module(path: &str) -> String {
    normalized_py_mod_path(path).replace('/', ".")
}

fn index_python_module_paths(files: &[String], registries: &mut Registries) {
    for path in files {
        if path == "__init__.py"
            || path.ends_with("/__init__.py")
            || path == "__init__.pyi"
            || path.ends_with("/__init__.pyi")
        {
            let dir = path_parent_dir(path);
            registries.py_inits.insert(dir.to_owned());
        }
    }
    for (index, path) in files.iter().enumerate() {
        let mod_path = normalized_py_mod_path(path);
        push_mod_file(&mut registries.rel_path_to_files, &mod_path, index);
        if mod_path.is_empty() {
            continue;
        }
        let parts: Vec<&str> = mod_path.split('/').filter(|p| !p.is_empty()).collect();
        for start in 0..parts.len() {
            if start > 0 {
                let prefix = parts[..start].join("/");
                if registries.py_inits.contains(&prefix) {
                    continue;
                }
            }
            push_mod_file(
                &mut registries.abs_mod_to_files,
                &parts[start..].join("."),
                index,
            );
        }
    }
}

fn push_mod_file(map: &mut HashMap<String, Vec<usize>>, key: &str, idx: usize) {
    if key.is_empty() {
        return;
    }
    let list = map.entry(key.to_owned()).or_default();
    if !list.contains(&idx) {
        list.push(idx);
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum FilePick {
    None,
    Unique(usize),
    Ambiguous,
}

fn path_parent_dir(path: &str) -> &str {
    path.rsplit_once('/').map_or("", |(dir, _)| dir)
}

fn is_dir_ancestor(ancestor: &str, path_dir: &str) -> bool {
    ancestor.is_empty()
        || path_dir == ancestor
        || path_dir
            .strip_prefix(ancestor)
            .is_some_and(|rest| rest.starts_with('/'))
}

fn dir_depth(dir: &str) -> usize {
    if dir.is_empty() {
        0
    } else {
        dir.split('/').count()
    }
}

fn candidate_pkg_root<'a>(cand_path: &'a str, lookup_mod: Option<&str>) -> &'a str {
    let no_ext = strip_py_ext(cand_path);
    let cand_mod = no_ext
        .strip_suffix("/__init__")
        .unwrap_or(if no_ext == "__init__" { "" } else { no_ext });
    if let Some(mod_name) = lookup_mod.filter(|m| !m.is_empty()) {
        let mod_slash = mod_name.replace('.', "/");
        if cand_mod == mod_slash {
            return "";
        }
        if let Some(prefix) = cand_mod.strip_suffix(&mod_slash)
            && let Some(root) = prefix.strip_suffix('/')
        {
            return root;
        }
    }
    path_parent_dir(cand_path)
}

fn is_allowed_bare_pkg_root(caller_path: &str, caller_dir: &str, pkg_root: &str) -> bool {
    pkg_root.is_empty()
        || pkg_root == "src"
        || pkg_root.ends_with("/src")
        || (crate::linkers::tests::is_test_path(caller_path) && caller_dir == pkg_root)
}

fn root_proximity_score(caller_dir: &str, pkg_root: &str) -> (u8, usize) {
    if is_dir_ancestor(pkg_root, caller_dir) {
        return (3, dir_depth(pkg_root) + 1);
    }
    let src_proj = if pkg_root == "src" {
        Some("")
    } else {
        pkg_root.strip_suffix("/src")
    };
    if let Some(proj_root) = src_proj
        && is_dir_ancestor(proj_root, caller_dir)
    {
        return (2, dir_depth(proj_root) + 1);
    }
    (0, 0)
}

pub(super) fn pick_unique_file_with(
    caller_path: &str,
    candidates: &[usize],
    files: &[String],
    src_is_test: bool,
    lookup_mod: Option<&str>,
) -> FilePick {
    let mut allowed: Vec<usize> = candidates
        .iter()
        .copied()
        .filter(|&f| {
            files[f] != caller_path
                && (src_is_test || !crate::linkers::tests::is_test_path(&files[f]))
        })
        .collect();
    allowed.sort_unstable();
    allowed.dedup();
    let caller_dir = path_parent_dir(caller_path);
    let bare_mod = lookup_mod.is_some_and(|m| !m.is_empty() && !m.contains('.'));
    match allowed.as_slice() {
        [] => FilePick::None,
        [only] => {
            if let Some(mod_name) = lookup_mod {
                let pkg_root = candidate_pkg_root(&files[*only], Some(mod_name));
                if root_proximity_score(caller_dir, pkg_root).0 == 0
                    || (bare_mod && !is_allowed_bare_pkg_root(caller_path, caller_dir, pkg_root))
                {
                    return FilePick::None;
                }
            }
            FilePick::Unique(*only)
        }
        many => {
            let mut best_score = (0u8, 0usize);
            let mut best: Option<usize> = None;
            let mut tied = false;
            for &fidx in many {
                let pkg_root = candidate_pkg_root(&files[fidx], lookup_mod);
                if bare_mod && !is_allowed_bare_pkg_root(caller_path, caller_dir, pkg_root) {
                    continue;
                }
                let score = root_proximity_score(caller_dir, pkg_root);
                if score > best_score {
                    best_score = score;
                    best = Some(fidx);
                    tied = false;
                } else if score == best_score && score != (0, 0) {
                    tied = true;
                }
            }
            if tied || best_score == (0, 0) {
                FilePick::Ambiguous
            } else {
                best.map_or(FilePick::Ambiguous, FilePick::Unique)
            }
        }
    }
}

struct ImportResolveEnv<'a> {
    files: &'a [String],
    file_modules: &'a [String],
    registries: &'a Registries,
    raw_all_by_file: &'a [HashMap<String, Vec<RawImportBinding>>],
}

fn allowed_candidates(
    candidates: &[usize],
    files: &[String],
    src_is_test: bool,
    extra: impl Fn(usize) -> bool,
) -> Vec<usize> {
    let mut out: Vec<usize> = candidates
        .iter()
        .copied()
        .filter(|&f| (src_is_test || !crate::linkers::tests::is_test_path(&files[f])) && extra(f))
        .collect();
    out.sort_unstable();
    out.dedup();
    out
}

fn resolve_plain_import_binding(
    env: &ImportResolveEnv<'_>,
    src_path: &str,
    src_is_test: bool,
    local: &str,
    raw: &RawImportBinding,
) -> facts::ScopeTypeBinding {
    if !raw.has_asname && raw.orig_name != local {
        return facts::ScopeTypeBinding::PlainPkgHead(local.to_owned());
    }
    let (submod_files, _) = resolve_raw_targets(src_path, raw, env.registries);
    let terminal_name = raw
        .orig_name
        .rsplit('.')
        .next()
        .unwrap_or(&raw.orig_name)
        .to_owned();
    match pick_unique_file_with(
        src_path,
        &submod_files,
        env.files,
        src_is_test,
        Some(&raw.orig_name),
    ) {
        FilePick::Unique(fidx) => facts::ScopeTypeBinding::Import(facts::ImportTypeTarget {
            qualified: env
                .file_modules
                .get(fidx)
                .filter(|m| !m.is_empty())
                .cloned()
                .unwrap_or_else(|| raw.orig_name.clone()),
            terminal_name,
            module_file: Some(fidx),
            symbol_origin_file: None,
            container_module_file: None,
            is_ambiguous: false,
            ambiguous_files: Vec::new(),
        }),
        FilePick::Ambiguous => ambiguous_import_binding(
            terminal_name,
            allowed_candidates(&submod_files, env.files, src_is_test, |_| true),
        ),
        FilePick::None => facts::ScopeTypeBinding::Import(facts::ImportTypeTarget {
            qualified: raw.orig_name.clone(),
            terminal_name,
            module_file: None,
            symbol_origin_file: None,
            container_module_file: None,
            is_ambiguous: false,
            ambiguous_files: Vec::new(),
        }),
    }
}

fn unique_file_pick(
    src_path: &str,
    candidates: &[usize],
    files: &[String],
    src_is_test: bool,
    target_mod: Option<&str>,
) -> Option<usize> {
    match pick_unique_file_with(src_path, candidates, files, src_is_test, target_mod) {
        FilePick::Unique(fidx) => Some(fidx),
        FilePick::None | FilePick::Ambiguous => None,
    }
}

fn fallback_from_binding(
    src_path: &str,
    raw: &RawImportBinding,
    orig: &str,
    container_module_file: Option<usize>,
) -> facts::ScopeTypeBinding {
    let base_mod = if raw.level == 0 {
        raw.base_mod.clone().unwrap_or_default()
    } else {
        relative_base_parts(src_path, raw.level, raw.base_mod.as_deref())
            .map(|parts| parts.join("."))
            .unwrap_or_default()
    };
    let qualified = if base_mod.is_empty() {
        orig.to_owned()
    } else {
        format!("{base_mod}.{orig}")
    };
    facts::ScopeTypeBinding::Import(facts::ImportTypeTarget {
        qualified,
        terminal_name: orig.to_owned(),
        module_file: None,
        symbol_origin_file: None,
        container_module_file,
        is_ambiguous: false,
        ambiguous_files: Vec::new(),
    })
}

fn from_lookup_mods(raw: &RawImportBinding) -> (Option<String>, Option<String>) {
    if raw.level > 0 {
        return (None, None);
    }
    let base = raw.base_mod.as_deref().unwrap_or("");
    let sub = if base.is_empty() {
        raw.orig_name.clone()
    } else {
        format!("{base}.{}", raw.orig_name)
    };
    let orig = (!base.is_empty()).then(|| base.to_owned());
    (Some(sub), orig)
}

enum FromHopOutcome {
    Done(facts::ScopeTypeBinding),
    Next {
        file_idx: usize,
        raw: RawImportBinding,
    },
}

fn resolve_from_reexport_init(
    env: &ImportResolveEnv<'_>,
    src_path: &str,
    src_is_test: bool,
    origin_files: &[usize],
    orig: &str,
    orig_mod: Option<&str>,
) -> Option<FromHopOutcome> {
    let init_cands = allowed_candidates(origin_files, env.files, src_is_test, |f| {
        (env.files[f] == "__init__.py" || env.files[f].ends_with("/__init__.py"))
            && env.raw_all_by_file[f].contains_key(orig)
    });
    match pick_unique_file_with(src_path, &init_cands, env.files, src_is_test, orig_mod) {
        FilePick::Unique(init_idx) => {
            let list = &env.raw_all_by_file[init_idx][orig];
            if list.len() == 1 {
                Some(FromHopOutcome::Next {
                    file_idx: init_idx,
                    raw: list[0].clone(),
                })
            } else {
                Some(FromHopOutcome::Done(facts::ScopeTypeBinding::Ambiguous {
                    short: Some(orig.to_owned()),
                    has_class_candidate: false,
                }))
            }
        }
        FilePick::Ambiguous => Some(FromHopOutcome::Done(facts::ScopeTypeBinding::Ambiguous {
            short: Some(orig.to_owned()),
            has_class_candidate: false,
        })),
        FilePick::None => None,
    }
}

fn ambiguous_import_binding(
    terminal_name: String,
    ambiguous_files: Vec<usize>,
) -> facts::ScopeTypeBinding {
    facts::ScopeTypeBinding::Import(facts::ImportTypeTarget {
        qualified: String::new(),
        terminal_name,
        module_file: None,
        symbol_origin_file: None,
        container_module_file: None,
        is_ambiguous: true,
        ambiguous_files,
    })
}

fn resolved_import_binding(
    qualified: String,
    terminal_name: String,
    module_file: Option<usize>,
    symbol_origin_file: Option<usize>,
) -> facts::ScopeTypeBinding {
    facts::ScopeTypeBinding::Import(facts::ImportTypeTarget {
        qualified,
        terminal_name,
        module_file,
        symbol_origin_file,
        container_module_file: None,
        is_ambiguous: false,
        ambiguous_files: Vec::new(),
    })
}

fn resolve_from_hop(
    env: &ImportResolveEnv<'_>,
    src_path: &str,
    src_is_test: bool,
    cur_file: usize,
    cur_raw: &RawImportBinding,
    can_follow: bool,
) -> FromHopOutcome {
    let (sub_mod, orig_mod) = from_lookup_mods(cur_raw);
    let (submod_files, origin_files) =
        resolve_raw_targets(&env.files[cur_file], cur_raw, env.registries);
    let orig = cur_raw.orig_name.clone();
    match pick_unique_file_with(
        src_path,
        &submod_files,
        env.files,
        src_is_test,
        sub_mod.as_deref(),
    ) {
        FilePick::Unique(fidx) => {
            let mod_str = env.file_modules.get(fidx).map_or("", String::as_str);
            let qualified = if mod_str.is_empty() {
                orig.clone()
            } else {
                mod_str.to_owned()
            };
            return FromHopOutcome::Done(resolved_import_binding(
                qualified,
                orig,
                Some(fidx),
                None,
            ));
        }
        FilePick::Ambiguous => {
            return FromHopOutcome::Done(ambiguous_import_binding(
                orig,
                allowed_candidates(&submod_files, env.files, src_is_test, |_| true),
            ));
        }
        FilePick::None => {}
    }
    let defining = allowed_candidates(&origin_files, env.files, src_is_test, |f| {
        env.registries.file_defs[f].contains(&orig)
    });
    match pick_unique_file_with(
        src_path,
        &defining,
        env.files,
        src_is_test,
        orig_mod.as_deref(),
    ) {
        FilePick::Unique(orig_file) => {
            let mod_str = env.file_modules.get(orig_file).map_or("", String::as_str);
            let qualified = if mod_str.is_empty() {
                orig.clone()
            } else {
                format!("{mod_str}.{orig}")
            };
            return FromHopOutcome::Done(resolved_import_binding(
                qualified,
                orig,
                None,
                Some(orig_file),
            ));
        }
        FilePick::Ambiguous => {
            let has_class_candidate = defining
                .iter()
                .any(|&f| env.registries.file_classes[f].contains(&orig));
            return FromHopOutcome::Done(facts::ScopeTypeBinding::Ambiguous {
                short: Some(orig),
                has_class_candidate,
            });
        }
        FilePick::None => {}
    }
    if can_follow
        && let Some(outcome) = resolve_from_reexport_init(
            env,
            src_path,
            src_is_test,
            &origin_files,
            &orig,
            orig_mod.as_deref(),
        )
    {
        return outcome;
    }
    let container_module_file = unique_file_pick(
        src_path,
        &origin_files,
        env.files,
        src_is_test,
        orig_mod.as_deref(),
    );
    FromHopOutcome::Done(fallback_from_binding(
        &env.files[cur_file],
        cur_raw,
        &orig,
        container_module_file,
    ))
}

fn resolve_stmt_import_binding(
    env: &ImportResolveEnv<'_>,
    caller_idx: usize,
    local: &str,
    raw: &RawImportBinding,
) -> facts::ScopeTypeBinding {
    let src_path = &env.files[caller_idx];
    let src_is_test = crate::linkers::tests::is_test_path(src_path);
    if !raw.is_from {
        return resolve_plain_import_binding(env, src_path, src_is_test, local, raw);
    }
    let mut cur_file = caller_idx;
    let mut cur_raw = raw.clone();
    let mut visited = HashSet::new();
    for hop in 0..=MAX_REEXPORT_HOPS {
        if !visited.insert((cur_file, cur_raw.orig_name.clone(), cur_raw.line)) {
            break;
        }
        match resolve_from_hop(
            env,
            src_path,
            src_is_test,
            cur_file,
            &cur_raw,
            hop < MAX_REEXPORT_HOPS,
        ) {
            FromHopOutcome::Done(binding) => return binding,
            FromHopOutcome::Next { file_idx, raw } => {
                cur_file = file_idx;
                cur_raw = raw;
            }
        }
    }
    fallback_from_binding(&env.files[cur_file], &cur_raw, &cur_raw.orig_name, None)
}

fn resolve_star_import_target(
    env: &ImportResolveEnv<'_>,
    caller_idx: usize,
    raw: &RawImportBinding,
) -> facts::StarImportTarget {
    let src_path = &env.files[caller_idx];
    let src_is_test = crate::linkers::tests::is_test_path(src_path);
    if raw.level > 0 {
        let Some(base_parts) = relative_base_parts(src_path, raw.level, raw.base_mod.as_deref())
        else {
            return facts::StarImportTarget::Ambiguous;
        };
        let origin_key = base_parts.join("/");
        let empty: &[usize] = &[];
        let cands = env
            .registries
            .rel_path_to_files
            .get(&origin_key)
            .map_or(empty, Vec::as_slice);
        let target_mod = base_parts.join(".");
        let target_mod_opt = (!target_mod.is_empty()).then_some(target_mod.as_str());
        return match pick_unique_file_with(src_path, cands, env.files, src_is_test, target_mod_opt)
        {
            FilePick::Unique(fidx) => facts::StarImportTarget::InRepo(fidx),
            FilePick::Ambiguous => facts::StarImportTarget::Ambiguous,
            FilePick::None => facts::StarImportTarget::External,
        };
    }
    let Some(base_mod) = raw.base_mod.as_deref().filter(|s| !s.is_empty()) else {
        return facts::StarImportTarget::External;
    };
    let (_, origin_files) = resolve_raw_targets(src_path, raw, env.registries);
    match pick_unique_file_with(
        src_path,
        &origin_files,
        env.files,
        src_is_test,
        Some(base_mod),
    ) {
        FilePick::Unique(fidx) => facts::StarImportTarget::InRepo(fidx),
        FilePick::Ambiguous => facts::StarImportTarget::Ambiguous,
        FilePick::None => facts::StarImportTarget::External,
    }
}

struct PerStmtImports {
    all_by_name: HashMap<String, Vec<RawImportBinding>>,
    by_loc: Vec<(u32, u32, String, RawImportBinding)>,
    star_by_loc: Vec<(u32, u32, RawImportBinding)>,
}

fn collect_per_stmt_imports(module: &[ast::Stmt]) -> PerStmtImports {
    let mut out = PerStmtImports {
        all_by_name: HashMap::new(),
        by_loc: Vec::new(),
        star_by_loc: Vec::new(),
    };
    ast::walk_module(module, &mut |node| {
        let ast::Node::Stmt(stmt) = node else {
            return;
        };
        match &stmt.kind {
            ast::StmtKind::Import(names) => {
                for alias in names {
                    let local = alias.asname.clone().unwrap_or_else(|| {
                        alias
                            .name
                            .split('.')
                            .next()
                            .unwrap_or(&alias.name)
                            .to_owned()
                    });
                    let raw = RawImportBinding {
                        orig_name: alias.name.clone(),
                        level: 0,
                        base_mod: None,
                        is_from: false,
                        has_asname: alias.asname.is_some(),
                        line: stmt.loc.line,
                    };
                    out.all_by_name
                        .entry(local.clone())
                        .or_default()
                        .push(raw.clone());
                    out.by_loc.push((stmt.loc.line, stmt.loc.col, local, raw));
                }
            }
            ast::StmtKind::ImportFrom {
                module: mod_name,
                level,
                names,
            } => {
                for alias in names {
                    if alias.name == "*" {
                        out.star_by_loc.push((
                            stmt.loc.line,
                            stmt.loc.col,
                            RawImportBinding {
                                orig_name: "*".to_owned(),
                                level: *level,
                                base_mod: mod_name.clone(),
                                is_from: true,
                                has_asname: false,
                                line: stmt.loc.line,
                            },
                        ));
                        continue;
                    }
                    let local = alias.asname.clone().unwrap_or_else(|| alias.name.clone());
                    let raw = RawImportBinding {
                        orig_name: alias.name.clone(),
                        level: *level,
                        base_mod: mod_name.clone(),
                        is_from: true,
                        has_asname: alias.asname.is_some(),
                        line: stmt.loc.line,
                    };
                    out.all_by_name
                        .entry(local.clone())
                        .or_default()
                        .push(raw.clone());
                    out.by_loc.push((stmt.loc.line, stmt.loc.col, local, raw));
                }
            }
            _ => {}
        }
    });
    out
}

struct FileImportTables {
    resolved: Vec<HashMap<String, ResolvedImport>>,
    scope_imports: Vec<HashMap<(u32, u32, String), facts::ScopeTypeBinding>>,
    star_imports: Vec<HashMap<(u32, u32), facts::StarImportTarget>>,
}

fn collect_file_imports_and_type_targets(
    files: &[String],
    file_modules: &[String],
    parsed: &[Parsed],
    registries: &Registries,
    enabled: bool,
) -> FileImportTables {
    if !enabled {
        return FileImportTables {
            resolved: vec![HashMap::new(); files.len()],
            scope_imports: vec![HashMap::new(); files.len()],
            star_imports: vec![HashMap::new(); files.len()],
        };
    }
    let raw_by_file: Vec<HashMap<String, RawImportBinding>> = parsed
        .iter()
        .map(|file| {
            file.module
                .as_deref()
                .map_or_else(HashMap::new, collect_raw_import_bindings)
        })
        .collect();
    let per_stmt_by_file: Vec<PerStmtImports> = parsed
        .iter()
        .map(|file| {
            file.module.as_deref().map_or_else(
                || PerStmtImports {
                    all_by_name: HashMap::new(),
                    by_loc: Vec::new(),
                    star_by_loc: Vec::new(),
                },
                collect_per_stmt_imports,
            )
        })
        .collect();
    let raw_all_by_file: Vec<HashMap<String, Vec<RawImportBinding>>> = per_stmt_by_file
        .iter()
        .map(|p| p.all_by_name.clone())
        .collect();
    let resolved_by_file: Vec<HashMap<String, ResolvedImport>> = raw_by_file
        .iter()
        .enumerate()
        .map(|(index, bindings)| {
            bindings
                .keys()
                .map(|local| {
                    let resolved =
                        resolve_import_binding(files, index, local, &raw_by_file, registries);
                    (local.clone(), resolved)
                })
                .collect()
        })
        .collect();
    let env = ImportResolveEnv {
        files,
        file_modules,
        registries,
        raw_all_by_file: &raw_all_by_file,
    };
    let scope_imports: Vec<HashMap<(u32, u32, String), facts::ScopeTypeBinding>> = per_stmt_by_file
        .iter()
        .enumerate()
        .map(|(index, per_stmt)| {
            per_stmt
                .by_loc
                .iter()
                .map(|(line, col, local, raw)| {
                    let target = resolve_stmt_import_binding(&env, index, local, raw);
                    ((*line, *col, local.clone()), target)
                })
                .collect()
        })
        .collect();
    let star_imports: Vec<HashMap<(u32, u32), facts::StarImportTarget>> = per_stmt_by_file
        .iter()
        .enumerate()
        .map(|(index, per_stmt)| {
            per_stmt
                .star_by_loc
                .iter()
                .map(|(line, col, raw)| {
                    ((*line, *col), resolve_star_import_target(&env, index, raw))
                })
                .collect()
        })
        .collect();
    FileImportTables {
        resolved: resolved_by_file,
        scope_imports,
        star_imports,
    }
}

struct DecoratorLinkTables {
    defs: Vec<HashSet<String>>,
    sm_calls: Vec<HashSet<String>>,
    star_exports: Vec<HashSet<String>>,
    has_unresolved_star: Vec<bool>,
}

/// Passes 2 and 3 over per-file results in `files`' order.
/// With [`ParseOptions::call_receivers`] (or `enhanced_graph`), each file's
/// receiver/assignment facts ([`facts`]) are added before cross-file enhancement.
#[allow(clippy::too_many_lines)]
pub(crate) fn link(
    files: &[String],
    mut parsed: Vec<Parsed>,
    options: ParseOptions,
) -> BTreeMap<String, ParseResult> {
    let mut registries = Registries {
        file_defs: vec![HashSet::new(); files.len()],
        file_classes: vec![HashSet::new(); files.len()],
        file_class_methods: vec![HashMap::new(); files.len()],
        ..Registries::default()
    };
    index_python_module_paths(files, &mut registries);

    for (index, path) in files.iter().enumerate() {
        let file = &parsed[index];
        if file.result.symbols.is_empty() {
            continue;
        }
        let is_test = crate::linkers::tests::is_test_path(path);
        for symbol in &file.result.symbols {
            match symbol.symbol_type {
                SymbolType::Class => {
                    registries.classes.insert(symbol.name.clone(), index);
                    if !is_test {
                        registries.prod_classes.insert(symbol.name.clone(), index);
                    }
                    registries.file_defs[index].insert(symbol.name.clone());
                    registries.file_classes[index].insert(symbol.name.clone());
                }
                SymbolType::Function => {
                    registries.functions.insert(symbol.name.clone(), index);
                    if !is_test {
                        registries.prod_functions.insert(symbol.name.clone(), index);
                    }
                    registries.file_defs[index].insert(symbol.name.clone());
                }
                SymbolType::Method | SymbolType::Constructor => {
                    if let Some(parent) = symbol.parent_symbol.as_deref()
                        && let Some(cls) = parent.rsplit('.').next()
                    {
                        let fq = format!("{cls}.{}", symbol.name);
                        registries.file_class_methods[index]
                            .insert((cls.to_owned(), symbol.name.clone()), fq);
                    }
                }
                _ => {}
            }
        }
    }
    let file_modules: Vec<String> = files.iter().map(|p| canonical_py_module(p)).collect();
    let import_tables = collect_file_imports_and_type_targets(
        files,
        &file_modules,
        &parsed,
        &registries,
        options.enhanced_graph,
    );
    let resolved_imports_by_file = import_tables.resolved;
    let file_scope_imports = import_tables.scope_imports;
    let file_star_imports = import_tables.star_imports;
    let global_classes: HashSet<String> = registries.classes.keys().cloned().collect();
    let star_allows_name = |summary: &facts::ModuleDecoratorSummary, name: &str| {
        if summary.has_dynamic_all {
            !name.starts_with('_')
        } else if let Some(all) = &summary.explicit_all {
            all.contains(name)
        } else {
            !name.starts_with('_')
        }
    };
    let dec_tables = if options.enhanced_graph {
        let summaries: Vec<facts::ModuleDecoratorSummary> = parsed
            .iter()
            .map(|file| {
                file.module
                    .as_deref()
                    .map_or_else(Default::default, facts::collect_module_decorator_summary)
            })
            .collect();
        let mut defs: Vec<HashSet<String>> =
            summaries.iter().map(|s| s.valid_defs.clone()).collect();
        let mut sm_calls: Vec<HashSet<String>> =
            summaries.iter().map(|s| s.sm_callables.clone()).collect();
        let mut bound_names: Vec<HashSet<String>> =
            summaries.iter().map(|s| s.locally_bound.clone()).collect();
        let mut has_unresolved_star: Vec<bool> = summaries
            .iter()
            .enumerate()
            .map(|(f, s)| {
                s.has_dynamic_all
                    || s.module_star_imports.iter().any(|loc| {
                        !matches!(
                            file_star_imports[f].get(loc),
                            Some(facts::StarImportTarget::InRepo(_))
                        )
                    })
            })
            .collect();
        for _ in 0..=MAX_REEXPORT_HOPS {
            for (f, summary) in summaries.iter().enumerate() {
                for &(line, col) in &summary.module_star_imports {
                    if let Some(&facts::StarImportTarget::InRepo(orig)) =
                        file_star_imports[f].get(&(line, col))
                        && orig != f
                        && (has_unresolved_star[orig] || summaries[orig].has_dynamic_all)
                    {
                        has_unresolved_star[f] = true;
                    }
                }
                let mut blocked_star_line: HashMap<String, u32> = HashMap::new();
                for (line, col, local) in &summary.module_from_imports {
                    let Some(facts::ScopeTypeBinding::Import(imp)) =
                        file_scope_imports[f].get(&(*line, *col, local.clone()))
                    else {
                        continue;
                    };
                    let orig_opt = imp.symbol_origin_file.or(imp.container_module_file);
                    if matches!(
                        imp.terminal_name.as_str(),
                        "staticmethod" | "abstractstaticmethod"
                    ) || orig_opt
                        .is_some_and(|orig| sm_calls[orig].contains(imp.terminal_name.as_str()))
                    {
                        sm_calls[f].insert(local.clone());
                        defs[f].remove(local.as_str());
                    } else if !imp.is_ambiguous
                        && !summary.value_rebinds.contains(local.as_str())
                        && !sm_calls[f].contains(local.as_str())
                        && match orig_opt {
                            Some(orig) => {
                                !has_unresolved_star[orig]
                                    && defs[orig].contains(imp.terminal_name.as_str())
                            }
                            None => {
                                imp.module_file.is_none()
                                    && facts::is_known_method_decorator(imp.terminal_name.as_str())
                            }
                        }
                    {
                        defs[f].insert(local.clone());
                    } else {
                        defs[f].remove(local.as_str());
                    }
                }
                for &(line, col) in &summary.module_star_imports {
                    let Some(&facts::StarImportTarget::InRepo(orig)) =
                        file_star_imports[f].get(&(line, col))
                    else {
                        continue;
                    };
                    if orig == f {
                        continue;
                    }
                    let candidates: Vec<String> = bound_names[orig]
                        .iter()
                        .filter(|n| star_allows_name(&summaries[orig], n))
                        .cloned()
                        .collect();
                    for name in candidates {
                        bound_names[f].insert(name.clone());
                        if sm_calls[orig].contains(name.as_str()) {
                            sm_calls[f].insert(name.clone());
                            defs[f].remove(name.as_str());
                        } else if !summary.locally_bound.contains(name.as_str()) {
                            let valid_from_orig = !has_unresolved_star[f]
                                && !has_unresolved_star[orig]
                                && !summaries[orig].has_dynamic_all
                                && !sm_calls[f].contains(name.as_str())
                                && defs[orig].contains(name.as_str())
                                && blocked_star_line
                                    .get(name.as_str())
                                    .is_none_or(|&prev| line > prev);
                            if valid_from_orig {
                                defs[f].insert(name);
                            } else {
                                defs[f].remove(name.as_str());
                                blocked_star_line.insert(name, line);
                            }
                        }
                    }
                }
                if has_unresolved_star[f] {
                    for (_, _, local) in &summary.module_from_imports {
                        if !summary.valid_defs.contains(local.as_str()) {
                            defs[f].remove(local.as_str());
                        }
                    }
                }
            }
        }
        let star_exports = bound_names
            .into_iter()
            .enumerate()
            .map(|(f, names)| {
                names
                    .into_iter()
                    .filter(|n| star_allows_name(&summaries[f], n))
                    .collect()
            })
            .collect();
        DecoratorLinkTables {
            defs,
            sm_calls,
            star_exports,
            has_unresolved_star,
        }
    } else {
        DecoratorLinkTables {
            defs: vec![HashSet::new(); files.len()],
            sm_calls: vec![HashSet::new(); files.len()],
            star_exports: vec![HashSet::new(); files.len()],
            has_unresolved_star: vec![false; files.len()],
        }
    };
    let type_inputs = facts::ModuleTypeInputs {
        files,
        file_modules: &file_modules,
        file_classes: &registries.file_classes,
        file_scope_imports: &file_scope_imports,
        abs_mod_to_files: &registries.abs_mod_to_files,
        file_decorator_defs: &dec_tables.defs,
        file_sm_callables: &dec_tables.sm_calls,
        file_star_imports: &file_star_imports,
        file_star_exports: &dec_tables.star_exports,
        file_has_unresolved_star: &dec_tables.has_unresolved_star,
    };
    let mut all_file_func_returns: Vec<HashMap<String, Option<facts::PyType>>> =
        vec![HashMap::new(); files.len()];
    let mut unique_func_returns: HashMap<String, Option<facts::PyType>> = HashMap::new();
    let mut all_file_class_method_returns: Vec<HashMap<(String, String), Option<facts::PyType>>> =
        vec![HashMap::new(); files.len()];
    let mut all_file_class_field_types: Vec<HashMap<(String, String), Option<facts::PyType>>> =
        vec![HashMap::new(); files.len()];
    let mut all_file_class_bases: Vec<HashMap<String, Vec<facts::PyType>>> =
        vec![HashMap::new(); files.len()];
    if options.enhanced_graph {
        for (index, file) in parsed.iter().enumerate() {
            if let Some(module) = file.module.as_deref() {
                let mut collected = facts::CollectedReturnFieldOutputs {
                    file_func_returns: &mut all_file_func_returns[index],
                    unique_func_returns: &mut unique_func_returns,
                    file_class_method_returns: &mut all_file_class_method_returns[index],
                    file_class_field_types: &mut all_file_class_field_types[index],
                };
                facts::collect_file_return_and_field_facts(
                    module,
                    index,
                    &type_inputs,
                    &mut collected,
                );
                let src_is_test = crate::linkers::tests::is_test_path(&files[index]);
                let empty_tp = HashSet::new();
                let mod_scopes = [facts::TypeScopeFrame::module_for(
                    module,
                    index,
                    &type_inputs,
                )];
                for stmt in module {
                    if let ast::StmtKind::ClassDef(cls) = &stmt.kind {
                        let bases: Vec<facts::PyType> = cls
                            .bases
                            .iter()
                            .filter_map(|b| {
                                facts::py_single_type_expr(b, &empty_tp).map(|ast_ty| {
                                    facts::resolve_ast_type_in_scopes(
                                        &ast_ty,
                                        index,
                                        src_is_test,
                                        &mod_scopes,
                                        &type_inputs,
                                    )
                                })
                            })
                            .collect();
                        if !bases.is_empty() {
                            all_file_class_bases[index].insert(cls.name.clone(), bases);
                        }
                    }
                }
            }
        }
    }
    parsed.par_iter_mut().enumerate().for_each(|(index, file)| {
        let was_empty = file.result.symbols.is_empty();
        if was_empty && !options.enhanced_graph {
            return;
        }
        let Some(module) = file.module.take() else {
            return;
        };
        if options.enhanced_graph && file.result.errors.is_empty() {
            file.result.imports = extract::module_imports_enhanced(&module);
        }
        reextract(
            &files[index],
            &module,
            &mut file.result,
            &global_classes,
            options.enhanced_graph,
        );
        if was_empty {
            file.result.validate();
            return;
        }
        if options.enhanced_graph {
            let ctx = facts::EnhancedFactsContext {
                file_index: index,
                src_is_test: crate::linkers::tests::is_test_path(&files[index]),
                tables: &type_inputs,
                resolved_imports: &resolved_imports_by_file[index],
                all_file_func_returns: &all_file_func_returns,
                unique_func_returns: &unique_func_returns,
                all_file_class_method_returns: &all_file_class_method_returns,
                all_file_class_field_types: &all_file_class_field_types,
                all_file_class_bases: &all_file_class_bases,
            };
            facts::add_enhanced(&module, &mut file.result, &ctx);
        } else if options.call_receivers {
            facts::add(&module, &mut file.result);
        }
        if options.enhanced_graph {
            extend_decorated_symbol_ranges(&module, &mut file.result.symbols);
        }
        enhance(
            files,
            index,
            &mut file.result,
            &registries,
            &resolved_imports_by_file[index],
            options.enhanced_graph,
        );
    });
    files
        .iter()
        .cloned()
        .zip(parsed.into_iter().map(|p| p.result))
        .collect()
}

/// Extend decorated Python function/class start positions to cover leading
/// `@decorator` lines so `ViaHop` provenance encompasses decorator calls.
fn extend_decorated_symbol_ranges(module: &[ast::Stmt], symbols: &mut [crate::model::Symbol]) {
    let mut dec_starts: HashMap<(u32, String), (u32, u32)> = HashMap::new();
    ast::walk_module(module, &mut |node| {
        let ast::Node::Stmt(stmt) = node else {
            return;
        };
        let (name, decorators) = match &stmt.kind {
            ast::StmtKind::FunctionDef(def) => (def.name.as_str(), def.decorators.as_slice()),
            ast::StmtKind::ClassDef(cls) => (cls.name.as_str(), cls.decorators.as_slice()),
            _ => return,
        };
        let Some(min_pos) = decorators.iter().map(|d| (d.loc.line, d.loc.col)).min() else {
            return;
        };
        if min_pos.0 < stmt.loc.line {
            dec_starts.insert((stmt.loc.line, name.to_owned()), min_pos);
        }
    });
    if dec_starts.is_empty() {
        return;
    }
    for sym in symbols {
        if matches!(
            sym.symbol_type,
            SymbolType::Function | SymbolType::Method | SymbolType::Constructor | SymbolType::Class
        ) && let Some(&(dec_line, dec_col)) =
            dec_starts.get(&(sym.range.start.line, sym.name.clone()))
        {
            sym.range.start.line = dec_line;
            sym.range.start.column = dec_col;
        }
    }
}

fn collect_raw_import_bindings(module: &[ast::Stmt]) -> HashMap<String, RawImportBinding> {
    let mut out = HashMap::new();
    ast::walk_module(module, &mut |node| {
        let ast::Node::Stmt(stmt) = node else {
            return;
        };
        match &stmt.kind {
            ast::StmtKind::Import(names) => {
                for alias in names {
                    let local = alias.asname.clone().unwrap_or_else(|| {
                        alias
                            .name
                            .split('.')
                            .next()
                            .unwrap_or(&alias.name)
                            .to_owned()
                    });
                    out.insert(
                        local,
                        RawImportBinding {
                            orig_name: alias.name.clone(),
                            level: 0,
                            base_mod: None,
                            is_from: false,
                            has_asname: alias.asname.is_some(),
                            line: stmt.loc.line,
                        },
                    );
                }
            }
            ast::StmtKind::ImportFrom {
                module: mod_name,
                level,
                names,
            } => {
                for alias in names {
                    if alias.name == "*" {
                        continue;
                    }
                    let local = alias.asname.clone().unwrap_or_else(|| alias.name.clone());
                    out.insert(
                        local,
                        RawImportBinding {
                            orig_name: alias.name.clone(),
                            level: *level,
                            base_mod: mod_name.clone(),
                            is_from: true,
                            has_asname: alias.asname.is_some(),
                            line: stmt.loc.line,
                        },
                    );
                }
            }
            _ => {}
        }
    });
    out
}

fn relative_base_parts<'a>(
    src_path: &'a str,
    level: u32,
    base_mod: Option<&'a str>,
) -> Option<Vec<&'a str>> {
    let src_dir = src_path.rsplit_once('/').map_or("", |(d, _)| d);
    let dir_parts: Vec<&str> = src_dir.split('/').filter(|p| !p.is_empty()).collect();
    let up = usize::try_from(level).unwrap_or(1).saturating_sub(1);
    if up > dir_parts.len() {
        return None;
    }
    let mut base_parts = dir_parts[..dir_parts.len() - up].to_vec();
    if let Some(bm) = base_mod.filter(|s| !s.is_empty()) {
        base_parts.extend(bm.split('.').filter(|s| !s.is_empty()));
    }
    Some(base_parts)
}

fn resolve_raw_targets(
    src_path: &str,
    raw: &RawImportBinding,
    registries: &Registries,
) -> (Vec<usize>, Vec<usize>) {
    if !raw.is_from {
        let mut submod = registries
            .abs_mod_to_files
            .get(&raw.orig_name)
            .cloned()
            .unwrap_or_default();
        if submod.is_empty() && !raw.orig_name.contains('.') {
            let src_dir = src_path.rsplit_once('/').map_or("", |(d, _)| d);
            let dir_has_init = !src_dir.is_empty() && registries.py_inits.contains(src_dir);
            if !dir_has_init {
                let rel_key = if src_dir.is_empty() {
                    raw.orig_name.clone()
                } else {
                    format!("{src_dir}/{}", raw.orig_name)
                };
                if let Some(hits) = registries.rel_path_to_files.get(&rel_key) {
                    submod.clone_from(hits);
                }
            }
        }
        return (submod, Vec::new());
    }

    if raw.level > 0 {
        let Some(mut base_parts) =
            relative_base_parts(src_path, raw.level, raw.base_mod.as_deref())
        else {
            return (Vec::new(), Vec::new());
        };
        let origin_key = base_parts.join("/");
        let origin_files = registries
            .rel_path_to_files
            .get(&origin_key)
            .cloned()
            .unwrap_or_default();
        base_parts.push(raw.orig_name.as_str());
        let submod_key = base_parts.join("/");
        let submod_files = registries
            .rel_path_to_files
            .get(&submod_key)
            .cloned()
            .unwrap_or_default();
        return (submod_files, origin_files);
    }

    let base_mod = raw.base_mod.as_deref().unwrap_or("");
    let submod_key = if base_mod.is_empty() {
        raw.orig_name.clone()
    } else {
        format!("{base_mod}.{}", raw.orig_name)
    };
    let submod_files = registries
        .abs_mod_to_files
        .get(&submod_key)
        .cloned()
        .unwrap_or_default();
    let origin_files = if base_mod.is_empty() {
        Vec::new()
    } else {
        registries
            .abs_mod_to_files
            .get(base_mod)
            .cloned()
            .unwrap_or_default()
    };
    (submod_files, origin_files)
}

fn resolve_raw_targets_filtered(
    src_path: &str,
    src_idx: usize,
    raw: &RawImportBinding,
    files: &[String],
    registries: &Registries,
) -> (Vec<usize>, Vec<usize>) {
    let (mut submod, mut origin) = resolve_raw_targets(src_path, raw, registries);
    if raw.level == 0 {
        let caller_dir = path_parent_dir(src_path);
        let lookup_key = if raw.is_from {
            let base = raw.base_mod.as_deref().unwrap_or("");
            if base.is_empty() {
                raw.orig_name.clone()
            } else {
                format!("{base}.{}", raw.orig_name)
            }
        } else {
            raw.orig_name.clone()
        };
        let bare_top_mod = !lookup_key.contains('.');
        submod.retain(|&fidx| {
            let pkg_root = candidate_pkg_root(&files[fidx], Some(&lookup_key));
            fidx != src_idx
                && root_proximity_score(caller_dir, pkg_root).0 > 0
                && (!bare_top_mod || is_allowed_bare_pkg_root(src_path, caller_dir, pkg_root))
        });
        if let Some(base) = raw.base_mod.as_deref().filter(|b| !b.is_empty()) {
            let bare_base_mod = !base.contains('.');
            origin.retain(|&fidx| {
                let pkg_root = candidate_pkg_root(&files[fidx], Some(base));
                fidx != src_idx
                    && root_proximity_score(caller_dir, pkg_root).0 > 0
                    && (!bare_base_mod || is_allowed_bare_pkg_root(src_path, caller_dir, pkg_root))
            });
        }
    }
    (submod, origin)
}

fn resolve_import_binding(
    files: &[String],
    file_idx: usize,
    local_name: &str,
    raw_imports_by_file: &[HashMap<String, RawImportBinding>],
    registries: &Registries,
) -> ResolvedImport {
    let mut cur_file = file_idx;
    let mut cur_name = local_name.to_owned();
    let mut visited = HashSet::new();
    for hop in 0..=MAX_REEXPORT_HOPS {
        if !visited.insert((cur_file, cur_name.clone())) {
            break;
        }
        let Some(raw) = raw_imports_by_file[cur_file].get(&cur_name) else {
            break;
        };
        let (submod_files, origin_files) =
            resolve_raw_targets_filtered(&files[cur_file], cur_file, raw, files, registries);
        if !submod_files.is_empty()
            || origin_files
                .iter()
                .any(|&fidx| registries.file_defs[fidx].contains(&raw.orig_name))
        {
            return ResolvedImport {
                orig_name: raw.orig_name.clone(),
                module_files: submod_files,
                origin_files,
            };
        }
        if hop < MAX_REEXPORT_HOPS
            && let Some(&init_idx) = origin_files.iter().find(|&&fidx| {
                files[fidx] == "__init__.py" || files[fidx].ends_with("/__init__.py")
            })
            && raw_imports_by_file[init_idx].contains_key(&raw.orig_name)
        {
            cur_file = init_idx;
            cur_name.clone_from(&raw.orig_name);
            continue;
        }
        return ResolvedImport {
            orig_name: raw.orig_name.clone(),
            module_files: submod_files,
            origin_files,
        };
    }
    ResolvedImport::default()
}

/// The re-extraction of `parse_multiple_files`: new relationships replace
/// the validated ones; field symbols are added when their full name is new.
fn reextract(
    path: &str,
    module: &[ast::Stmt],
    result: &mut ParseResult,
    global_classes: &HashSet<String>,
    enhanced_graph: bool,
) {
    let (relationships, fields) = extract::extract_relationships_with_options(
        path,
        module,
        &result.symbols,
        global_classes,
        enhanced_graph,
    );
    let mut known: HashSet<String> = result
        .symbols
        .iter()
        .filter_map(|s| s.full_name.clone().filter(|f| !f.is_empty()))
        .collect();
    for field in fields {
        if let Some(full) = field.full_name.clone().filter(|f| !f.is_empty())
            && known.insert(full)
        {
            result.symbols.push(field);
        }
    }
    result.relationships = relationships;
}

/// The imports map of `_enhance_cross_file_relationships`: the last dotted
/// part (or the whole name) of every `imports` target → the target.
fn imports_map(relationships: &[Relationship]) -> HashMap<String, String> {
    let mut imports = HashMap::new();
    for relationship in relationships {
        if relationship.relationship_type != RelationshipType::Imports {
            continue;
        }
        let target = &relationship.target_symbol;
        let key = target.rsplit('.').next().unwrap_or(target);
        imports.insert(key.to_owned(), target.clone());
    }
    imports
}

struct PyLineSpanTree {
    items: Vec<(u32, u32, usize)>,
    max_end: Vec<u32>,
}

impl PyLineSpanTree {
    fn build(raw: impl IntoIterator<Item = (u32, u32, usize)>) -> Self {
        let mut items: Vec<(u32, u32, usize)> =
            raw.into_iter().filter(|&(s, e, _)| s <= e).collect();
        items.sort_by_key(|&(s, _, idx)| (s, idx));
        let len = items.len();
        let mut tree = Self {
            items,
            max_end: vec![0; len.saturating_mul(4)],
        };
        if len > 0 {
            tree.build_node(0, 0, len);
        }
        tree
    }

    fn build_node(&mut self, node: usize, lo: usize, hi: usize) -> u32 {
        if hi - lo == 1 {
            let end = self.items[lo].1;
            self.max_end[node] = end;
            return end;
        }
        let mid = lo + (hi - lo) / 2;
        let left_max = self.build_node(node * 2 + 1, lo, mid);
        let right_max = self.build_node(node * 2 + 2, mid, hi);
        let max_end = left_max.max(right_max);
        self.max_end[node] = max_end;
        max_end
    }

    fn visit_containing(
        &self,
        node: usize,
        lo: usize,
        hi: usize,
        limit: usize,
        line: u32,
        visit: &mut impl FnMut(u32, usize),
    ) {
        if lo >= hi || lo >= limit || self.max_end[node] < line {
            return;
        }
        if hi - lo == 1 {
            let (start, end, idx) = self.items[lo];
            visit(end.saturating_sub(start), idx);
            return;
        }
        let mid = lo + (hi - lo) / 2;
        self.visit_containing(node * 2 + 1, lo, mid, limit, line, visit);
        if mid < limit {
            self.visit_containing(node * 2 + 2, mid, hi, limit, line, visit);
        }
    }

    fn for_each_containing(&self, line: u32, mut visit: impl FnMut(u32, usize)) {
        if self.items.is_empty() {
            return;
        }
        let limit = self.items.partition_point(|&(start, _, _)| start <= line);
        if limit == 0 {
            return;
        }
        self.visit_containing(0, 0, self.items.len(), limit, line, &mut visit);
    }
}

struct PySymbolIndex<'a> {
    symbols: &'a [crate::model::Symbol],
    class_spans: PyLineSpanTree,
    first_non_class_parent_by_name: HashMap<&'a str, &'a str>,
    callable_spans: PyLineSpanTree,
    nested_by_parent_and_name: HashMap<(&'a str, &'a str), usize>,
    params_by_parent_and_name: HashSet<(&'a str, &'a str)>,
    nested_names_elsewhere: HashSet<&'a str>,
}

fn build_py_symbol_index<'a>(
    symbols: &'a [crate::model::Symbol],
    own_mod: &str,
) -> PySymbolIndex<'a> {
    let mut class_items = Vec::new();
    let mut callable_items = Vec::new();
    let mut first_non_class_parent_by_name: HashMap<&'a str, &'a str> = HashMap::new();
    let mut nested_by_parent_and_name: HashMap<(&'a str, &'a str), usize> = HashMap::new();
    let mut params_by_parent_and_name: HashSet<(&'a str, &'a str)> = HashSet::new();
    let mut nested_names_elsewhere: HashSet<&'a str> = HashSet::new();

    for (idx, sym) in symbols.iter().enumerate() {
        let start = sym.range.start.line;
        let end = sym.range.end.line;
        if sym.symbol_type == SymbolType::Class {
            class_items.push((start, end, idx));
        } else if let Some(tail) = sym
            .parent_symbol
            .as_deref()
            .and_then(|p| p.rsplit('.').next())
            .filter(|&p| p != own_mod)
        {
            first_non_class_parent_by_name
                .entry(sym.name.as_str())
                .or_insert(tail);
        }
        if matches!(
            sym.symbol_type,
            SymbolType::Function | SymbolType::Method | SymbolType::Constructor
        ) && start > 0
        {
            callable_items.push((start, end, idx));
        }
        if matches!(
            sym.symbol_type,
            SymbolType::Function | SymbolType::Method | SymbolType::Class
        ) && let Some(parent) = sym.parent_symbol.as_deref()
        {
            nested_by_parent_and_name
                .entry((parent, sym.name.as_str()))
                .or_insert(idx);
            if parent.contains('.') {
                nested_names_elsewhere.insert(sym.name.as_str());
            }
        }
        if sym.symbol_type == SymbolType::Parameter
            && let Some(parent) = sym.parent_symbol.as_deref()
        {
            params_by_parent_and_name.insert((parent, sym.name.as_str()));
        }
    }

    PySymbolIndex {
        symbols,
        class_spans: PyLineSpanTree::build(class_items),
        first_non_class_parent_by_name,
        callable_spans: PyLineSpanTree::build(callable_items),
        nested_by_parent_and_name,
        params_by_parent_and_name,
        nested_names_elsewhere,
    }
}

fn find_enclosing_py_class<'a>(rel: &Relationship, index: &PySymbolIndex<'a>) -> Option<&'a str> {
    if let Some(line) = rel.source_range.map(|r| r.start.line) {
        let mut best: Option<(u32, usize)> = None;
        index.class_spans.for_each_containing(line, |span, idx| {
            if best.is_none_or(|(b_span, b_idx)| (span, idx) < (b_span, b_idx)) {
                best = Some((span, idx));
            }
        });
        if let Some((_, idx)) = best {
            return Some(index.symbols[idx].name.as_str());
        }
    }
    index
        .first_non_class_parent_by_name
        .get(rel.source_symbol.as_str())
        .copied()
}

fn enhance_nested_or_local_python_call(
    relationship: &mut Relationship,
    target: &str,
    index: &PySymbolIndex<'_>,
    local_syms: &HashSet<String>,
    resolved_imports: &HashMap<String, ResolvedImport>,
) -> bool {
    if !matches!(
        relationship.relationship_type,
        RelationshipType::Calls | RelationshipType::Creates
    ) {
        return false;
    }
    let Some(call_line) = relationship.source_range.map(|r| r.start.line) else {
        return false;
    };
    let mut enclosing: Vec<(u32, usize)> = Vec::new();
    index
        .callable_spans
        .for_each_containing(call_line, |span, idx| {
            enclosing.push((span, idx));
        });
    enclosing.sort_unstable();

    for &(_, enc_idx) in &enclosing {
        let enc = &index.symbols[enc_idx];
        let enc_full = enc.full_name.as_deref().unwrap_or("");
        let hit_full = index
            .nested_by_parent_and_name
            .get(&(enc_full, target))
            .copied();
        let hit_name = index
            .nested_by_parent_and_name
            .get(&(enc.name.as_str(), target))
            .copied();
        let nested_idx = match (hit_full, hit_name) {
            (Some(a), Some(b)) => Some(a.min(b)),
            (a, b) => a.or(b),
        };
        if let Some(idx) = nested_idx {
            if let Some(fq) = index.symbols[idx]
                .full_name
                .as_deref()
                .filter(|f| !f.is_empty())
            {
                fq.clone_into(&mut relationship.target_symbol);
            }
            return true;
        }
    }

    if local_syms.contains(target) || resolved_imports.contains_key(target) {
        return false;
    }
    let shadowed_by_param = enclosing.iter().any(|&(_, enc_idx)| {
        let enc = &index.symbols[enc_idx];
        let enc_full = enc.full_name.as_deref().unwrap_or("");
        index
            .params_by_parent_and_name
            .contains(&(enc_full, target))
            || index
                .params_by_parent_and_name
                .contains(&(enc.name.as_str(), target))
    });
    let nested_elsewhere = index.nested_names_elsewhere.contains(target);
    if shadowed_by_param || nested_elsewhere {
        relationship.target_symbol = format!("<local>.{target}");
        return true;
    }
    false
}

/// `_enhance_cross_file_relationships` / `_enhance_relationship`.
///
/// Python quirks kept for `ParseOptions::default()`: inheritance resolves only a base that is
/// also an imported name, and gets a `target_file` even when that is this file; a call or
/// reference whose target is a class of THIS file is never tried as a function; `creates` is
/// never resolved. Under `enhanced_graph`, enforces package-scoped import/module resolution,
/// prod->test blocking, `self`/`cls`/`super` method qualification, nested scope qualification,
/// and dynamic receiver isolation.
#[allow(clippy::too_many_lines, reason = "cross-file python call resolution")]
fn enhance(
    files: &[String],
    index: usize,
    result: &mut ParseResult,
    registries: &Registries,
    resolved_imports: &HashMap<String, ResolvedImport>,
    enhanced_graph: bool,
) {
    let imports = imports_map(&result.relationships);
    let source_file = &files[index];
    let src_is_test = crate::linkers::tests::is_test_path(source_file);
    let own_mod = extract::stem(source_file);
    let local_syms: HashSet<String> = if enhanced_graph {
        result
            .symbols
            .iter()
            .filter(|s| {
                matches!(s.symbol_type, SymbolType::Class | SymbolType::Function)
                    && s.parent_symbol
                        .as_deref()
                        .is_none_or(|p| p.is_empty() || p == own_mod)
            })
            .map(|s| s.name.clone())
            .collect()
    } else {
        HashSet::new()
    };
    let same_file_bases: HashMap<String, Vec<String>> = if enhanced_graph {
        let mut bases: HashMap<String, Vec<String>> = HashMap::new();
        for r in &result.relationships {
            if r.relationship_type == RelationshipType::Inheritance {
                let sub = r
                    .source_symbol
                    .rsplit('.')
                    .next()
                    .unwrap_or(&r.source_symbol)
                    .to_owned();
                let sup = r
                    .target_symbol
                    .rsplit('.')
                    .next()
                    .unwrap_or(&r.target_symbol)
                    .to_owned();
                bases.entry(sub).or_default().push(sup);
            }
        }
        bases
    } else {
        HashMap::new()
    };
    let sym_index = enhanced_graph.then(|| build_py_symbol_index(&result.symbols, &own_mod));

    for relationship in &mut result.relationships {
        let target = relationship.target_symbol.clone();
        match relationship.relationship_type {
            RelationshipType::Inheritance => {
                if enhanced_graph {
                    if let Some(binding) = resolved_imports.get(target.as_str())
                        && let Some(&file) = binding.origin_files.iter().find(|&&fidx| {
                            (src_is_test || !crate::linkers::tests::is_test_path(&files[fidx]))
                                && registries.file_defs[fidx].contains(&binding.orig_name)
                        })
                    {
                        relationship.target_file = Some(files[file].clone());
                        relationship
                            .annotations
                            .insert("cross_file".to_owned(), Value::Bool(true));
                        if let Some(import_path) = imports.get(target.as_str()) {
                            relationship.annotations.insert(
                                "import_path".to_owned(),
                                Value::String(import_path.clone()),
                            );
                        }
                    }
                } else if let (Some(import_path), Some(&file)) = (
                    imports.get(target.as_str()),
                    registries.classes.get(target.as_str()),
                ) {
                    relationship.target_file = Some(files[file].clone());
                    relationship
                        .annotations
                        .insert("cross_file".to_owned(), Value::Bool(true));
                    relationship
                        .annotations
                        .insert("import_path".to_owned(), Value::String(import_path.clone()));
                }
            }
            RelationshipType::Calls | RelationshipType::References | RelationshipType::Creates => {
                if !enhanced_graph && relationship.relationship_type == RelationshipType::Creates {
                    continue;
                }
                if enhanced_graph {
                    if relationship
                        .annotations
                        .get("local")
                        .and_then(Value::as_bool)
                        == Some(true)
                    {
                        relationship.target_file = None;
                        continue;
                    }
                    let recv = relationship
                        .annotations
                        .get("receiver")
                        .and_then(Value::as_str)
                        .unwrap_or("")
                        .to_owned();
                    let recv_name = relationship
                        .annotations
                        .get("receiver_name")
                        .and_then(Value::as_str)
                        .map(str::to_owned);
                    let recv_path = relationship
                        .annotations
                        .get("receiver_path")
                        .and_then(Value::as_str)
                        .map(str::to_owned);

                    // 1. Handle `self.m()` / `cls.m()` / `super().m()`.
                    if matches!(recv.as_str(), "self" | "cls" | "super") && !target.contains('.') {
                        if let Some(idx) = sym_index.as_ref()
                            && let Some(cls) = find_enclosing_py_class(relationship, idx)
                        {
                            let mut qualified = None;
                            if recv != "super"
                                && let Some(fq) = registries.file_class_methods[index]
                                    .get(&(cls.to_owned(), target.clone()))
                            {
                                qualified = Some((index, fq.clone()));
                            }
                            if qualified.is_none()
                                && let Some(bases) = same_file_bases.get(cls)
                            {
                                for base in bases {
                                    if let Some(fq) = registries.file_class_methods[index]
                                        .get(&(base.clone(), target.clone()))
                                    {
                                        qualified = Some((index, fq.clone()));
                                        break;
                                    }
                                    if let Some(binding) = resolved_imports.get(base.as_str())
                                        && let Some((b_file, fq)) =
                                            binding.origin_files.iter().find_map(|&fidx| {
                                                (src_is_test
                                                    || !crate::linkers::tests::is_test_path(
                                                        &files[fidx],
                                                    ))
                                                .then(|| {
                                                    registries.file_class_methods[fidx]
                                                        .get(&(
                                                            binding.orig_name.clone(),
                                                            target.clone(),
                                                        ))
                                                        .map(|fq| (fidx, fq.clone()))
                                                })
                                                .flatten()
                                            })
                                    {
                                        qualified = Some((b_file, fq));
                                        break;
                                    }
                                }
                            }
                            if let Some((fidx, fq)) = qualified {
                                relationship.target_symbol = fq;
                                if fidx != index {
                                    relationship.target_file = Some(files[fidx].clone());
                                    relationship
                                        .annotations
                                        .insert("cross_file".to_owned(), Value::Bool(true));
                                }
                                continue;
                            }
                        }
                        if matches!(
                            relationship.relationship_type,
                            RelationshipType::Calls | RelationshipType::Creates
                        ) {
                            relationship.target_symbol = format!("{recv}.{target}");
                        }
                        continue;
                    }

                    // 2. Imported module alias / dotted module receiver or same-file Class static call.
                    if recv == "name"
                        && !target.contains('.')
                        && let Some(rname) = recv_name.as_deref()
                    {
                        if let Some(binding) = resolved_imports.get(rname) {
                            if let Some(&fidx) = binding.module_files.iter().find(|&&fidx| {
                                fidx != index
                                    && (src_is_test
                                        || !crate::linkers::tests::is_test_path(&files[fidx]))
                                    && registries.file_defs[fidx].contains(&target)
                            }) {
                                relationship.target_file = Some(files[fidx].clone());
                                relationship
                                    .annotations
                                    .insert("cross_file".to_owned(), Value::Bool(true));
                                continue;
                            }
                            if let Some((cidx, fq)) =
                                binding.origin_files.iter().find_map(|&fidx| {
                                    (fidx != index
                                        && (src_is_test
                                            || !crate::linkers::tests::is_test_path(&files[fidx])))
                                    .then(|| {
                                        registries.file_class_methods[fidx]
                                            .get(&(binding.orig_name.clone(), target.clone()))
                                            .map(|fq| (fidx, fq))
                                    })
                                    .flatten()
                                })
                            {
                                relationship.target_symbol.clone_from(fq);
                                relationship.target_file = Some(files[cidx].clone());
                                relationship
                                    .annotations
                                    .insert("cross_file".to_owned(), Value::Bool(true));
                                continue;
                            }
                            // Imported external/unresolved name: never bleed into another package.
                            if matches!(
                                relationship.relationship_type,
                                RelationshipType::Calls | RelationshipType::Creates
                            ) {
                                relationship.target_symbol = format!("{rname}.{target}");
                            }
                            continue;
                        }
                        // Same-file class static method (`MyClass.create()`).
                        if let Some(fq) = registries.file_class_methods[index]
                            .get(&(rname.to_owned(), target.clone()))
                        {
                            relationship.target_symbol.clone_from(fq);
                            continue;
                        }
                    }

                    // Dotted module import path (`runtime_pkg.core.tools.env.get_var()`).
                    if recv == "attribute"
                        && !target.contains('.')
                        && let Some(rpath) = recv_path.as_deref()
                        && let Some(head) = rpath.split('.').next()
                        && resolved_imports.contains_key(head)
                        && let Some(fidxs) = registries.abs_mod_to_files.get(rpath)
                        && let Some(&fidx) = fidxs.iter().find(|&&fidx| {
                            fidx != index
                                && (src_is_test
                                    || !crate::linkers::tests::is_test_path(&files[fidx]))
                                && registries.file_defs[fidx].contains(&target)
                        })
                    {
                        relationship.target_file = Some(files[fidx].clone());
                        relationship
                            .annotations
                            .insert("cross_file".to_owned(), Value::Bool(true));
                        continue;
                    }

                    // 3. Isolate unresolved dynamic receiver calls (`row.get()`, `self._rows.get()`, `make().run()`).
                    if !target.contains('.')
                        && !matches!(recv.as_str(), "" | "none" | "self" | "cls" | "super")
                    {
                        let prefix = recv_name
                            .as_deref()
                            .or(recv_path.as_deref())
                            .unwrap_or("<expr>");
                        relationship.target_symbol = format!("{prefix}.{target}");
                        continue;
                    }

                    // 4. Same-file nested function qualification and sibling-nested/param isolation.
                    if !target.contains('.')
                        && let Some(idx) = sym_index.as_ref()
                        && enhance_nested_or_local_python_call(
                            relationship,
                            &target,
                            idx,
                            &local_syms,
                            resolved_imports,
                        )
                    {
                        continue;
                    }

                    // 5. Bare local symbol defined in this file stays local unless shadowed by import alias.
                    if local_syms.contains(target.as_str())
                        && !resolved_imports.contains_key(target.as_str())
                    {
                        continue;
                    }

                    // 6. Direct imported callable (`helper()` / `TaskNode()`): ONLY via exact imported binding.
                    if let Some(binding) = resolved_imports.get(target.as_str())
                        && let Some(&file) = binding.origin_files.iter().find(|&&fidx| {
                            fidx != index
                                && (src_is_test
                                    || !crate::linkers::tests::is_test_path(&files[fidx]))
                                && registries.file_defs[fidx].contains(&binding.orig_name)
                        })
                    {
                        if binding.orig_name != target {
                            binding
                                .orig_name
                                .clone_into(&mut relationship.target_symbol);
                        }
                        relationship.target_file = Some(files[file].clone());
                        relationship
                            .annotations
                            .insert("cross_file".to_owned(), Value::Bool(true));
                    }
                    continue;
                }

                let file = if let Some(&file) = registries.classes.get(target.as_str()) {
                    Some(file)
                } else if relationship.relationship_type != RelationshipType::Creates {
                    registries.functions.get(target.as_str()).copied()
                } else {
                    None
                };
                if let Some(file) = file
                    && &files[file] != source_file
                {
                    relationship.target_file = Some(files[file].clone());
                    relationship
                        .annotations
                        .insert("cross_file".to_owned(), Value::Bool(true));
                }
            }
            _ => {}
        }
    }
}
