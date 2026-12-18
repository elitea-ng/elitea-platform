//! The page phase against the frozen generation contract
//! (`conformance/provider/fixtures/deepwiki/generation`): the names, the
//! bytes and the fields the Go host and the web app read.
//!
//! `wiki_manifest.json` is RESTATED by hand (its commit prefix has seven
//! characters where the identifier rule takes eight), so the manifest is
//! checked field by field against the rule, the key order against the
//! fixture minus the keys ADR-0026 removes, plus the version-3 keys.
//!
//! DELIBERATE DIFFERENCE (#3985): the fixture is the legacy version-2
//! layout, where every run wrote the same `{wiki_id}/wiki_pages/…` keys.
//! The engine writes a run's pages under
//! `{wiki_id}/versions/{wiki_version_id}/wiki_pages/…` and the manifest is
//! version 3; the fixture's page names are compared after that move.

use elitea_deepwiki_engine::storage::build::WikiRecord;
use elitea_deepwiki_engine::wiki::compose::{
    ComposeInput, FailedPage, Instant, MANIFEST_SCHEMA_VERSION, MANIFEST_V3_KEYS, VersionClock,
    build_repo_identifier, compose, normalize_wiki_id, rebase_artifact_name, versioned_page_key,
};
use elitea_deepwiki_engine::wiki::export::{ArtifactExporter, safe_filename};
use elitea_deepwiki_engine::wiki::spec::{
    PageSpec, PageStatus, SectionSpec, WikiPage, WikiStructureSpec,
};
use serde_json::{Map, Value};
use std::path::PathBuf;
use std::time::{Duration, UNIX_EPOCH};

fn fixture(name: &str) -> Value {
    let path = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("../../conformance/provider/fixtures/deepwiki/generation")
        .join(name);
    serde_json::from_str(&std::fs::read_to_string(&path).unwrap()).unwrap()
}

/// The ADR-0026 removals from the manifest.
const OMITTED: [&str; 10] = [
    "faiss_cache_key",
    "graph_cache_key",
    "docstore_cache_key",
    "docstore_files",
    "bm25_cache_key",
    "bm25_files",
    "unified_db_key",
    "unified_db_files",
    "graph_files",
    "faiss_files",
];

fn spec(name: &str) -> PageSpec {
    PageSpec {
        page_name: name.into(),
        page_order: 1,
        description: String::new(),
        content_focus: String::new(),
        rationale: String::new(),
        target_symbols: Vec::new(),
        target_docs: Vec::new(),
        target_folders: Vec::new(),
        key_files: Vec::new(),
        retrieval_query: String::new(),
        metadata: Map::new(),
    }
}

/// The fixture wiki: the titles of `page_names.json`, the bodies of
/// `wiki_structure.json`.
fn fixture_wiki() -> (WikiStructureSpec, Vec<WikiPage>) {
    let names = fixture("page_names.json");
    let body = fixture("wiki_structure.json")["body"].clone();
    let mut sections: Vec<SectionSpec> = Vec::new();
    let mut pages = Vec::new();
    for page in names["pages"].as_array().unwrap() {
        let section = page["section"].as_str().unwrap();
        let title = page["title"].as_str().unwrap();
        if sections.last().is_none_or(|s| s.section_name != section) {
            sections.push(SectionSpec {
                section_name: section.into(),
                section_order: 1,
                description: String::new(),
                rationale: String::new(),
                pages: Vec::new(),
            });
        }
        let section_index = sections.len() - 1;
        let page_index = sections[section_index].pages.len();
        sections[section_index].pages.push(spec(title));
        let content = body["sections"][section_index]["pages"][page_index]["page_content"]
            .as_str()
            .unwrap();
        pages.push(WikiPage {
            page_id: format!("{section_index}#{page_index}"),
            title: title.into(),
            content: content.into(),
            status: PageStatus::Completed,
        });
    }
    let structure = WikiStructureSpec {
        wiki_title: body["wiki_title"].as_str().unwrap().into(),
        overview: "Overview".into(),
        sections,
        total_pages: 5,
    };
    (structure, pages)
}

#[test]
fn the_structure_artifact_is_the_fixtures_bytes() {
    let (structure, pages) = fixture_wiki();
    let fixture = fixture("wiki_structure.json");
    let wiki_id = "acme--notes-service--main";
    let exporter = ArtifactExporter {
        wiki_id: Some(wiki_id.into()),
    };
    let artifacts = exporter.export(&structure, &pages, "TIMESTAMP").unwrap();
    let json = &artifacts[0];
    assert_eq!(json.name, fixture["artifact"]["name"].as_str().unwrap());
    assert_eq!(json.mime, fixture["artifact"]["type"].as_str().unwrap());
    assert_eq!(json.data, fixture["artifact"]["data"].as_str().unwrap());
}

#[test]
fn page_names_follow_the_slug_and_rebase_rules() {
    let names = fixture("page_names.json");
    let wiki_id = names["wiki_id"].as_str().unwrap();
    assert_eq!(
        normalize_wiki_id("acme/notes-service:main:0000000"),
        wiki_id
    );
    let mut manifest_pages = Vec::new();
    for page in names["pages"].as_array().unwrap() {
        let raw = format!(
            "wiki_pages/{}/{}.md",
            safe_filename(page["section"].as_str().unwrap()).unwrap(),
            safe_filename(page["title"].as_str().unwrap()).unwrap()
        );
        assert_eq!(raw, page["raw_name"].as_str().unwrap());
        let rebased = rebase_artifact_name(&raw, wiki_id, "wiki_pages");
        assert_eq!(rebased, page["artifact_name"].as_str().unwrap());
        manifest_pages.push(rebased);
    }
    let expected: Vec<String> = serde_json::from_value(names["manifest_pages"].clone()).unwrap();
    assert_eq!(manifest_pages, expected);
}

const WIKI_ID: &str = "acme--notes-service--main";
const VERSION: &str = "20260101T000000Z-0000000a";

/// A fixture page name in the engine's versioned layout.
fn versioned(name: &str) -> String {
    versioned_page_key(name, WIKI_ID, VERSION)
}

fn composed_fixture_result() -> (Map<String, Value>, String) {
    composed_with(fixture_wiki(), Vec::new())
}

fn composed_with(
    (structure, pages): (WikiStructureSpec, Vec<WikiPage>),
    failed_pages: Vec<FailedPage>,
) -> (Map<String, Value>, String) {
    let exporter = ArtifactExporter {
        wiki_id: Some(WIKI_ID.into()),
    };
    let artifacts = exporter
        .export(&structure, &pages, "20260101_000000")
        .unwrap();
    let index = exporter.index(&structure, &pages).unwrap();
    let repository_context = fixture("composed_result.json")["result_objects"]
        .as_array()
        .unwrap()
        .iter()
        .find(|o| o["object_type"] == "repository_context")
        .unwrap()["data"]
        .as_str()
        .unwrap()
        .to_owned();
    let clock = VersionClock {
        now: Instant::utc(UNIX_EPOCH + Duration::from_hours(490_896)),
        uuid8: "0000000a".into(),
    };
    let composed = compose(
        ComposeInput {
            repository: "acme/notes-service".into(),
            canonical_repository: "acme/notes-service".into(),
            branch: "main".into(),
            commit_hash: Some("0000000deadbeef0000000deadbeef0000000000".into()),
            provider_type: "github".into(),
            indexing_method: "filesystem".into(),
            repository_context,
            artifacts,
            index,
            errors: Vec::new(),
            failed_pages,
            plan: None,
            questions: std::collections::HashMap::new(),
            message: "Wiki generated: 5 pages across 2 sections".into(),
            execution_time: 1.0,
        },
        &clock,
    );
    let manifest = composed.result["artifacts"]
        .as_array()
        .unwrap()
        .iter()
        .find(|a| a["object_type"] == "wiki_manifest")
        .unwrap()["data"]
        .as_str()
        .unwrap()
        .to_owned();
    (composed.result, manifest)
}

#[test]
fn the_manifest_keeps_the_contract_minus_the_index_files() {
    let fixture = fixture("wiki_manifest.json");
    let body = fixture["body"].as_object().unwrap();
    let (result, manifest_text) = composed_fixture_result();
    let manifest: Map<String, Value> = serde_json::from_str(&manifest_text).unwrap();
    let expected_keys: Vec<&str> = body
        .keys()
        .map(String::as_str)
        .filter(|k| !OMITTED.contains(k))
        .chain(MANIFEST_V3_KEYS)
        .collect();
    let keys: Vec<&str> = manifest.keys().map(String::as_str).collect();
    assert_eq!(keys, expected_keys);
    assert_eq!(body["schema_version"], 2);
    assert_eq!(manifest["schema_version"], MANIFEST_SCHEMA_VERSION);
    for key in [
        "wiki_id",
        "wiki_title",
        "description",
        "wiki_version_id",
        "created_at",
        "repository",
        "branch",
        "commit_hash",
        "provider_type",
    ] {
        assert_eq!(manifest[key], body[key], "{key}");
    }
    // The identifier rule (commit[:8]); the restated fixture shows seven.
    let identifier = build_repo_identifier(
        "acme/notes-service",
        "main",
        Some("0000000deadbeef0000000deadbeef0000000000"),
    );
    assert_eq!(identifier, "acme/notes-service:main:0000000d");
    assert_eq!(manifest["canonical_repo_identifier"], identifier.as_str());
    let analysis_key = format!("{identifier}@20260101T000000Z-0000000a");
    assert_eq!(manifest["analysis_key"], analysis_key.as_str());
    assert_eq!(manifest["analysis_cache_key"].as_str().unwrap().len(), 32);
    // indent=2, ensure_ascii=False.
    assert!(manifest_text.starts_with("{\n  \"schema_version\": 3,\n  \"wiki_id\": "));
    assert_eq!(
        result["artifacts"].as_array().unwrap().last().unwrap()["name"],
        fixture["artifact_name"].as_str().unwrap()
    );
    let pages: Vec<&str> = manifest["pages"]
        .as_array()
        .unwrap()
        .iter()
        .map(|p| p["key"].as_str().unwrap())
        .collect();
    let contract: Vec<String> = serde_json::from_value::<Vec<String>>(body["pages"].clone())
        .unwrap()
        .iter()
        .map(|p| versioned(p))
        .collect();
    // The engine's README index is a page too (Python's export lists it).
    assert_eq!(
        pages[0],
        "acme--notes-service--main/versions/20260101T000000Z-0000000a/wiki_pages/README.md"
    );
    assert_eq!(pages[1..], contract[..]);
}

/// Version 3 describes every page from the export: title, section, order,
/// status and key files, and the sections in order (#3985).
#[test]
fn the_v3_manifest_describes_pages_and_sections() {
    let (_, manifest_text) = composed_fixture_result();
    let manifest: Value = serde_json::from_str(&manifest_text).unwrap();
    let names = fixture("page_names.json");
    let pages = manifest["pages"].as_array().unwrap();
    assert_eq!(pages[0]["kind"], "index");
    assert_eq!(pages[0]["title"], "Overview");
    assert_eq!(pages[0]["order"], 0);
    for (order, (entry, want)) in pages[1..]
        .iter()
        .zip(names["pages"].as_array().unwrap())
        .enumerate()
    {
        assert_eq!(entry["kind"], "page");
        assert_eq!(entry["title"], want["title"]);
        assert_eq!(entry["section_title"], want["section"]);
        assert_eq!(
            entry["section"].as_str().unwrap(),
            safe_filename(want["section"].as_str().unwrap()).unwrap()
        );
        assert_eq!(entry["order"], order + 1);
        assert_eq!(entry["status"], "ok");
        assert!(entry.get("error").is_none());
        assert_eq!(entry["key_files"], serde_json::json!([]));
    }
    let sections: Vec<(&str, &str)> = manifest["sections"]
        .as_array()
        .unwrap()
        .iter()
        .map(|s| (s["section"].as_str().unwrap(), s["title"].as_str().unwrap()))
        .collect();
    assert_eq!(
        sections,
        [("overview", "Overview"), ("components", "Components")]
    );
    assert_eq!(manifest["failed_pages"], serde_json::json!([]));
}

/// A failed page is listed as failed, with its error, in `pages[]` and in
/// `failed_pages[]`; the result keeps the version-2 `failed_pages` shape.
#[test]
fn a_failed_page_carries_its_error() {
    let (structure, mut pages) = fixture_wiki();
    pages[1].status = PageStatus::Failed;
    pages[1].content = String::new();
    let failed = FailedPage {
        page_id: pages[1].page_id.clone(),
        title: pages[1].title.clone(),
        status: "failed".into(),
        error: "the model refused".into(),
    };
    let (result, manifest_text) = composed_with((structure, pages), vec![failed]);
    let manifest: Value = serde_json::from_str(&manifest_text).unwrap();
    let entry = &manifest["pages"][2];
    assert_eq!(entry["status"], "failed");
    assert_eq!(entry["error"], "the model refused");
    assert_eq!(
        manifest["failed_pages"],
        serde_json::json!([{
            "page_id": "0#1",
            "title": "Architecture & Data Flow",
            "key": entry["key"],
            "status": "failed",
            "error": "the model refused",
        }])
    );
    assert_eq!(
        result["failed_pages"],
        serde_json::json!([{"page_id": "0#1", "title": "Architecture & Data Flow", "status": "failed"}])
    );
}

#[test]
fn the_page_artifacts_are_the_composed_objects() {
    let (result, _) = composed_fixture_result();
    let composed = fixture("composed_result.json");
    let artifacts = result["artifacts"].as_array().unwrap();
    for object in composed["result_objects"].as_array().unwrap() {
        let object_type = object["object_type"].as_str().unwrap();
        if object_type != "wiki_page" && object_type != "wiki_structure" {
            continue;
        }
        let name = object["name"]
            .as_str()
            .unwrap()
            .replace("TIMESTAMP", "20260101_000000");
        let name = if object_type == "wiki_page" {
            versioned(&name)
        } else {
            name
        };
        let found = artifacts.iter().find(|a| a["name"] == name.as_str());
        let found = found.unwrap_or_else(|| panic!("no artifact {name}"));
        assert_eq!(found["data"], object["data"], "{name}");
    }
}

#[test]
fn the_registry_row_reads_the_composed_fields() {
    let (result, _) = composed_fixture_result();
    let entry = fixture("registry_entry.json")["entry"].clone();
    let record = WikiRecord::from_result(&Value::Object(result));
    assert_eq!(record.repo.as_deref(), entry["repo"].as_str());
    assert_eq!(record.branch.as_deref(), entry["branch"].as_str());
    assert_eq!(record.provider.as_deref(), entry["provider"].as_str());
    assert_eq!(record.host.as_deref(), entry["host"].as_str());
    assert_eq!(
        record.display_name.as_deref(),
        entry["display_name"].as_str()
    );
    assert_eq!(record.description.as_deref(), entry["description"].as_str());
    assert_eq!(record.folder_path.as_deref(), entry["folder_path"].as_str());
    assert_eq!(record.commit_hash.as_deref(), entry["commit_hash"].as_str());
}
