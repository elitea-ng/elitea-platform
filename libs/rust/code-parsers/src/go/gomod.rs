//! Bounded `go.mod` lexer/parser and per-module Go import resolution.

use crate::input::Sources;
use std::collections::HashMap;
use std::path::{Component, Path};
use std::sync::Arc;

pub(super) const MAX_GO_MOD_BYTES: usize = 256 * 1024;
const MAX_GO_MOD_TOKENS: usize = 65_536;
const MAX_GO_MOD_DIRECTIVES: usize = 4096;

#[derive(Clone, Debug, PartialEq, Eq)]
pub(super) struct GoReplace {
    pub(super) old_path: String,
    pub(super) old_version: Option<String>,
    pub(super) new_path: String,
    pub(super) new_version: Option<String>,
    pub(super) is_local_dir: bool,
}

#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub(super) struct ParsedGoMod {
    pub(super) valid: bool,
    pub(super) module_path: Option<String>,
    pub(super) requires: HashMap<String, String>,
    pub(super) replaces: Vec<GoReplace>,
    pub(super) replaces_by_old_path: HashMap<String, Vec<GoReplace>>,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub(super) struct GoImportResolution {
    pub(super) in_module: bool,
    pub(super) module_path: Option<String>,
    pub(super) module_root: Option<String>,
    pub(super) in_module_dir: Option<String>,
    pub(super) replaced: bool,
    pub(super) resolved_dir: Option<String>,
}

#[derive(Clone, Debug, PartialEq, Eq)]
enum GoModTok {
    Word(String),
    LParen,
    RParen,
    Arrow,
    Newline,
}

fn is_go_local_fs_path(s: &str) -> bool {
    s == "." || s == ".." || s.starts_with("./") || s.starts_with("../") || s.starts_with('/')
}

fn is_ascii_ws(b: u8) -> bool {
    matches!(b, b' ' | b'\t')
}

fn lex_quoted_string(raw: &[u8], pos: &mut usize) -> Option<String> {
    let mut i = *pos + 1;
    let mut out = Vec::new();
    while let Some(b) = raw.get(i).copied() {
        if b == b'"' {
            *pos = i + 1;
            return String::from_utf8(out).ok();
        }
        if b == b'\n' || b == b'\r' {
            return None;
        }
        if b == b'\\' {
            i += 1;
            let esc = raw.get(i).copied()?;
            let mapped = match esc {
                b'n' => b'\n',
                b'r' => b'\r',
                b't' => b'\t',
                other => other,
            };
            out.push(mapped);
            i += 1;
        } else {
            out.push(b);
            i += 1;
        }
    }
    None
}

fn lex_raw_string(raw: &[u8], pos: &mut usize) -> Option<String> {
    let mut i = *pos + 1;
    let mut out = Vec::new();
    while let Some(b) = raw.get(i).copied() {
        if b == b'`' {
            *pos = i + 1;
            return String::from_utf8(out).ok();
        }
        if b != b'\r' {
            out.push(b);
        }
        i += 1;
    }
    None
}

fn lex_go_mod(raw: &[u8]) -> Option<Vec<GoModTok>> {
    if raw.len() > MAX_GO_MOD_BYTES {
        return None;
    }
    let mut i = usize::from(
        raw.first().copied() == Some(0xEF)
            && raw.get(1).copied() == Some(0xBB)
            && raw.get(2).copied() == Some(0xBF),
    ) * 3;
    let mut tokens = Vec::new();
    while let Some(b) = raw.get(i).copied() {
        if tokens.len() >= MAX_GO_MOD_TOKENS {
            return None;
        }
        match b {
            b'\r' => i += 1,
            b'\n' => {
                tokens.push(GoModTok::Newline);
                i += 1;
            }
            _ if is_ascii_ws(b) => i += 1,
            b'/' if raw.get(i + 1).copied() == Some(b'/') => {
                i += 2;
                while let Some(cb) = raw.get(i).copied() {
                    if cb == b'\n' {
                        break;
                    }
                    i += 1;
                }
            }
            b'(' => {
                tokens.push(GoModTok::LParen);
                i += 1;
            }
            b')' => {
                tokens.push(GoModTok::RParen);
                i += 1;
            }
            b'=' if raw.get(i + 1).copied() == Some(b'>') => {
                tokens.push(GoModTok::Arrow);
                i += 2;
            }
            b'"' => {
                let s = lex_quoted_string(raw, &mut i)?;
                tokens.push(GoModTok::Word(s));
            }
            b'`' => {
                let s = lex_raw_string(raw, &mut i)?;
                tokens.push(GoModTok::Word(s));
            }
            _ => {
                let mut buf = Vec::new();
                while let Some(wb) = raw.get(i).copied() {
                    if is_ascii_ws(wb)
                        || matches!(wb, b'\r' | b'\n' | b'(' | b')' | b'"' | b'`')
                        || (wb == b'/' && raw.get(i + 1).copied() == Some(b'/'))
                        || (wb == b'=' && raw.get(i + 1).copied() == Some(b'>'))
                    {
                        break;
                    }
                    buf.push(wb);
                    i += 1;
                }
                let word = String::from_utf8(buf).ok()?;
                tokens.push(GoModTok::Word(word));
            }
        }
    }
    Some(tokens)
}

fn parse_replace_spec(line: &[GoModTok]) -> Option<GoReplace> {
    let arrow_pos = line.iter().position(|t| matches!(t, GoModTok::Arrow))?;
    let mut left_words = Vec::new();
    for tok in line.iter().take(arrow_pos) {
        let GoModTok::Word(w) = tok else {
            return None;
        };
        left_words.push(w.clone());
    }
    let mut right_words = Vec::new();
    for tok in line.iter().skip(arrow_pos + 1) {
        let GoModTok::Word(w) = tok else {
            return None;
        };
        right_words.push(w.clone());
    }
    if left_words.is_empty()
        || left_words.len() > 2
        || right_words.is_empty()
        || right_words.len() > 2
    {
        return None;
    }
    let old_path = left_words.first()?.clone();
    let old_version = left_words.get(1).cloned();
    let new_path = right_words.first()?.clone();
    let new_version = right_words.get(1).cloned();
    let is_local_dir = new_version.is_none() && is_go_local_fs_path(&new_path);
    Some(GoReplace {
        old_path,
        old_version,
        new_path,
        new_version,
        is_local_dir,
    })
}

fn take_line_tokens(tokens: &[GoModTok], pos: &mut usize) -> Vec<GoModTok> {
    let mut line = Vec::new();
    while let Some(tok) = tokens.get(*pos) {
        match tok {
            GoModTok::Newline | GoModTok::RParen => break,
            _ => {
                line.push(tok.clone());
                *pos += 1;
            }
        }
    }
    line
}

fn skip_newlines(tokens: &[GoModTok], pos: &mut usize) {
    while matches!(tokens.get(*pos), Some(GoModTok::Newline)) {
        *pos += 1;
    }
}

fn apply_directive_spec(verb: &str, spec: &[GoModTok], out: &mut ParsedGoMod) {
    match verb {
        "module" => {
            if let [GoModTok::Word(path)] = spec {
                out.module_path = Some(path.clone());
            }
        }
        "require" => {
            if let [GoModTok::Word(path), GoModTok::Word(version), ..] = spec {
                out.requires.insert(path.clone(), version.clone());
            }
        }
        "replace" => {
            if let Some(rep) = parse_replace_spec(spec) {
                out.replaces_by_old_path
                    .entry(rep.old_path.clone())
                    .or_default()
                    .push(rep.clone());
                out.replaces.push(rep);
            }
        }
        _ => {}
    }
}

pub(super) fn parse_go_mod(raw: &[u8]) -> ParsedGoMod {
    let Some(tokens) = lex_go_mod(raw) else {
        return ParsedGoMod::default();
    };
    let mut out = ParsedGoMod {
        valid: true,
        ..ParsedGoMod::default()
    };
    let mut pos = 0usize;
    let mut directives = 0usize;
    while pos < tokens.len() {
        skip_newlines(&tokens, &mut pos);
        let Some(tok) = tokens.get(pos) else {
            break;
        };
        directives += 1;
        if directives > MAX_GO_MOD_DIRECTIVES {
            return ParsedGoMod::default();
        }
        let GoModTok::Word(verb) = tok.clone() else {
            return ParsedGoMod::default();
        };
        pos += 1;
        if matches!(tokens.get(pos), Some(GoModTok::LParen)) {
            pos += 1;
            loop {
                skip_newlines(&tokens, &mut pos);
                match tokens.get(pos) {
                    None => return ParsedGoMod::default(),
                    Some(GoModTok::RParen) => {
                        pos += 1;
                        break;
                    }
                    Some(_) => {
                        let line = take_line_tokens(&tokens, &mut pos);
                        apply_directive_spec(&verb, &line, &mut out);
                    }
                }
            }
        } else {
            let line = take_line_tokens(&tokens, &mut pos);
            apply_directive_spec(&verb, &line, &mut out);
        }
    }
    out
}

fn path_segments(p: &str) -> Option<(bool, Vec<String>)> {
    let mut is_abs = false;
    let mut segs = Vec::new();
    for comp in Path::new(p).components() {
        match comp {
            Component::RootDir => is_abs = true,
            Component::CurDir => {}
            Component::Normal(os) => {
                let s = os.to_str()?;
                if !s.is_empty() {
                    segs.push(s.to_owned());
                }
            }
            Component::ParentDir | Component::Prefix(_) => return None,
        }
    }
    Some((is_abs, segs))
}

fn render_segments(is_abs: bool, segs: &[String]) -> String {
    let joined = segs.join("/");
    if is_abs { format!("/{joined}") } else { joined }
}

pub(super) fn dir_parent(dir: &str) -> Option<String> {
    if dir.is_empty() || dir == "/" {
        return None;
    }
    let (is_abs, mut segs) = path_segments(dir)?;
    if segs.is_empty() {
        return None;
    }
    segs.pop();
    Some(render_segments(is_abs, &segs))
}

pub(super) fn join_dir(base: &str, rel: &str) -> String {
    if rel.is_empty() {
        return base.to_owned();
    }
    if base.is_empty() {
        return rel.to_owned();
    }
    if base == "/" {
        return format!("/{rel}");
    }
    format!("{base}/{rel}")
}

fn normalize_fs_dir(base_dir: &str, target: &str) -> Option<String> {
    if Path::new(target).is_absolute() {
        return None;
    }
    let (base_abs, mut segs) = path_segments(base_dir)?;
    for comp in Path::new(target).components() {
        match comp {
            Component::CurDir => {}
            Component::ParentDir => {
                segs.pop()?;
            }
            Component::Normal(os) => {
                let s = os.to_str()?;
                if !s.is_empty() {
                    segs.push(s.to_owned());
                }
            }
            Component::RootDir | Component::Prefix(_) => return None,
        }
    }
    Some(render_segments(base_abs, &segs))
}

pub(super) fn strip_module_prefix(imp_path: &str, mod_path: &str) -> Option<String> {
    let (imp_abs, imp_segs) = path_segments(imp_path)?;
    let (mod_abs, mod_segs) = path_segments(mod_path)?;
    if imp_abs || mod_abs || mod_segs.is_empty() || imp_segs.len() < mod_segs.len() {
        return None;
    }
    for (a, b) in imp_segs.iter().zip(mod_segs.iter()) {
        if a != b {
            return None;
        }
    }
    Some(
        imp_segs
            .iter()
            .skip(mod_segs.len())
            .cloned()
            .collect::<Vec<_>>()
            .join("/"),
    )
}

pub(super) struct GoWorkspace {
    mods_by_dir: HashMap<String, Arc<ParsedGoMod>>,
    file_mod_dir: Vec<Option<String>>,
}

impl GoWorkspace {
    pub(super) fn discover(files: &[String], sources: Sources<'_>) -> Self {
        let mut probed: HashMap<String, Option<Arc<ParsedGoMod>>> = HashMap::new();
        let mut file_mod_dir = vec![None; files.len()];
        let mut mods_by_dir = HashMap::new();
        for (idx, file) in files.iter().enumerate() {
            let mut cur = Some(
                Path::new(file)
                    .parent()
                    .and_then(Path::to_str)
                    .unwrap_or("")
                    .to_owned(),
            );
            while let Some(dir) = cur {
                let entry = probed.entry(dir.clone()).or_insert_with(|| {
                    let mod_path = join_dir(&dir, "go.mod");
                    sources
                        .read_bounded(&mod_path, MAX_GO_MOD_BYTES)
                        .ok()
                        .map(|bytes| Arc::new(parse_go_mod(bytes.as_ref())))
                });
                if let Some(parsed) = entry {
                    mods_by_dir
                        .entry(dir.clone())
                        .or_insert_with(|| Arc::clone(parsed));
                    file_mod_dir[idx] = Some(dir);
                    break;
                }
                cur = dir_parent(&dir);
            }
        }
        Self {
            mods_by_dir,
            file_mod_dir,
        }
    }

    fn nearest_mod_dir(&self, dir: &str) -> Option<&str> {
        let mut cur = Some(dir.to_owned());
        while let Some(d) = cur {
            if let Some((k, _)) = self.mods_by_dir.get_key_value(&d) {
                return Some(k.as_str());
            }
            cur = dir_parent(&d);
        }
        None
    }

    pub(super) fn resolve_import(&self, file_idx: usize, imp_path: &str) -> GoImportResolution {
        let Some(mod_dir) = self.file_mod_dir.get(file_idx).and_then(Option::as_ref) else {
            return GoImportResolution {
                in_module: false,
                module_path: None,
                module_root: None,
                in_module_dir: None,
                replaced: false,
                resolved_dir: None,
            };
        };
        let Some(gomod) = self.mods_by_dir.get(mod_dir) else {
            return GoImportResolution {
                in_module: false,
                module_path: None,
                module_root: None,
                in_module_dir: None,
                replaced: false,
                resolved_dir: None,
            };
        };
        if !gomod.valid {
            return GoImportResolution {
                in_module: false,
                module_path: None,
                module_root: Some(mod_dir.clone()),
                in_module_dir: None,
                replaced: false,
                resolved_dir: None,
            };
        }
        let Some(mod_path) = gomod.module_path.as_ref() else {
            return GoImportResolution {
                in_module: false,
                module_path: None,
                module_root: Some(mod_dir.clone()),
                in_module_dir: None,
                replaced: false,
                resolved_dir: None,
            };
        };

        if let Some(res) = self.resolve_replace(mod_dir, mod_path, gomod, imp_path) {
            return res;
        }

        if let Some(rel_folder) = strip_module_prefix(imp_path, mod_path) {
            let repo_dir = join_dir(mod_dir, &rel_folder);
            if self.nearest_mod_dir(&repo_dir) == Some(mod_dir.as_str()) {
                return GoImportResolution {
                    in_module: true,
                    module_path: Some(mod_path.clone()),
                    module_root: Some(mod_dir.clone()),
                    in_module_dir: Some(rel_folder),
                    replaced: false,
                    resolved_dir: Some(repo_dir),
                };
            }
        }

        GoImportResolution {
            in_module: false,
            module_path: Some(mod_path.clone()),
            module_root: Some(mod_dir.clone()),
            in_module_dir: None,
            replaced: false,
            resolved_dir: None,
        }
    }

    fn replaced_unresolved(mod_dir: &str, mod_path: &str) -> GoImportResolution {
        GoImportResolution {
            in_module: false,
            module_path: Some(mod_path.to_owned()),
            module_root: Some(mod_dir.to_owned()),
            in_module_dir: None,
            replaced: true,
            resolved_dir: None,
        }
    }

    fn resolve_replace(
        &self,
        mod_dir: &str,
        mod_path: &str,
        gomod: &ParsedGoMod,
        imp_path: &str,
    ) -> Option<GoImportResolution> {
        if gomod.replaces_by_old_path.is_empty() {
            return None;
        }
        let mut chosen: Option<(&GoReplace, &str)> = None;
        let mut prefix_end = Some(imp_path.len());
        while let Some(end) = prefix_end {
            let prefix = &imp_path[..end];
            let sub_rel = if end == imp_path.len() {
                ""
            } else {
                &imp_path[end + 1..]
            };
            if !prefix.is_empty()
                && let Some(cands) = gomod.replaces_by_old_path.get(prefix)
            {
                if let Some(req_ver) = gomod.requires.get(prefix) {
                    let ver_matches: Vec<&GoReplace> = cands
                        .iter()
                        .filter(|r| r.old_version.as_deref() == Some(req_ver.as_str()))
                        .collect();
                    if ver_matches.len() == 1 {
                        chosen = Some((ver_matches[0], sub_rel));
                        break;
                    }
                    if ver_matches.len() > 1 {
                        return Some(Self::replaced_unresolved(mod_dir, mod_path));
                    }
                }
                let unversioned: Vec<&GoReplace> =
                    cands.iter().filter(|r| r.old_version.is_none()).collect();
                if unversioned.len() == 1 {
                    chosen = Some((unversioned[0], sub_rel));
                    break;
                }
                return Some(Self::replaced_unresolved(mod_dir, mod_path));
            }
            prefix_end = prefix.rfind('/');
        }
        let (rep, sub_rel) = chosen?;
        if !rep.is_local_dir {
            return Some(Self::replaced_unresolved(mod_dir, mod_path));
        }
        let Some(target_root) = normalize_fs_dir(mod_dir, &rep.new_path) else {
            return Some(Self::replaced_unresolved(mod_dir, mod_path));
        };
        let repo_dir = join_dir(&target_root, sub_rel);
        let target_depth = path_segments(&target_root).map_or(0, |(_, s)| s.len());
        let crosses_nested_mod = self
            .nearest_mod_dir(&repo_dir)
            .and_then(|owner| path_segments(owner).map(|(_, s)| s.len()))
            .is_some_and(|owner_depth| owner_depth > target_depth);
        if crosses_nested_mod {
            return Some(Self::replaced_unresolved(mod_dir, mod_path));
        }

        let own_rel = strip_module_prefix(imp_path, mod_path);
        let in_module = own_rel.is_some() && target_root == mod_dir;
        Some(GoImportResolution {
            in_module,
            module_path: Some(mod_path.to_owned()),
            module_root: Some(mod_dir.to_owned()),
            in_module_dir: if in_module { own_rel } else { None },
            replaced: true,
            resolved_dir: Some(repo_dir),
        })
    }
}
