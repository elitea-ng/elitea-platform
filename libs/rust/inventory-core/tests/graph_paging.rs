//! Paged listings and the bounded graph reads (#3970): `offset`, `sort`,
//! `total` and `revision` on `search_graph` and the three list tools, the
//! source filter filling a page, `get_subgraph`'s cap, ranking, filters and
//! ACL view, and `get_entities_by_ids`' node bound.

use elitea_content_source::acl::{Principal, PrincipalKind};
use elitea_content_source::{Acl, Caller};
use elitea_inventory_core::graph::Graph;
use elitea_inventory_core::retrieval::view::GraphView;
use elitea_inventory_core::retrieval::{Call, dispatch};
use serde_json::{Map, Value, json};
use std::collections::BTreeSet;

fn node(name: &str, kind: &str, source: &str, file: &str) -> Map<String, Value> {
    json!({
        "name": name,
        "type": kind,
        "citations": [{"source_toolkit": source, "file_path": file}],
    })
    .as_object()
    .cloned()
    .unwrap_or_default()
}

fn edge(graph: &mut Graph, source: &str, target: &str, relation: &str) {
    let attributes = json!({"relation_type": relation});
    graph.insert_edge(
        source,
        target,
        attributes.as_object().cloned().unwrap_or_default(),
    );
}

/// Twelve classes: `c00`..`c11`, named in reverse of their ids (`c00` is
/// "Zeta-00"), every third one from `wiki`, the rest from `repo`, plus a
/// function. `c05` is the hub: it calls every other class.
fn listing_view() -> GraphView {
    let mut graph = Graph::new();
    for index in 0..12 {
        let id = format!("c{index:02}");
        let source = if index % 3 == 0 { "wiki" } else { "repo" };
        let name = format!("{}-{index:02}", ["Zeta", "Eta", "Beta", "Alpha"][index % 4]);
        graph.insert_node(id, node(&name, "class", source, "src/a.py"));
    }
    graph.insert_node(
        "f".to_owned(),
        node("helper", "function", "repo", "src/b.py"),
    );
    for index in (0..12).filter(|i| *i != 5) {
        edge(&mut graph, "c05", &format!("c{index:02}"), "calls");
    }
    GraphView::new(graph, 11)
}

fn run(view: &GraphView, family: &str, tool: &str, params: &Value) -> String {
    let params = params.as_object().cloned().unwrap_or_default();
    let call = Call {
        tool,
        family,
        params: &params,
        view,
    };
    let answered = dispatch(&call)
        .unwrap_or_else(|| panic!("{tool} is not served"))
        .unwrap_or_else(|e| panic!("{tool} failed: {e:?}"));
    answered["result"].as_str().unwrap_or_default().to_owned()
}

fn json_of(view: &GraphView, tool: &str, params: &Value) -> Value {
    serde_json::from_str(&run(view, "inventory", tool, params)).unwrap_or_else(|e| panic!("{e}"))
}

fn ids(rows: &Value, key: Option<&str>) -> Vec<String> {
    rows.as_array()
        .into_iter()
        .flatten()
        .map(|row| {
            let row = key.map_or(row, |key| &row[key]);
            row["id"].as_str().unwrap_or_default().to_owned()
        })
        .collect()
}

/// Every page of a listing, `limit` at a time, until one comes back short.
fn every_page(view: &GraphView, tool: &str, params: &Value, limit: i64) -> (Vec<String>, Value) {
    let mut seen = Vec::new();
    let mut first = Value::Null;
    for page in 0.. {
        let mut paged = params.clone();
        paged["offset"] = json!(page * limit);
        paged["limit"] = json!(limit);
        paged["top_k"] = json!(limit);
        let document = json_of(view, tool, &paged);
        let rows = if tool == "search_graph" {
            // The page's hits; the connected rows after them are context.
            let hits = document["initial_matches"].as_u64().unwrap_or(0);
            let mut rows = ids(&document["results"], Some("entity"));
            rows.truncate(usize::try_from(hits).unwrap_or(0));
            rows
        } else {
            ids(&document["entities"], None)
        };
        if page == 0 {
            first = document;
        }
        let short = rows.len() < usize::try_from(limit).unwrap_or(0);
        seen.extend(rows);
        if short {
            break;
        }
    }
    (seen, first)
}

#[test]
fn every_listing_pages_each_match_exactly_once_and_reports_total_and_revision() {
    let view = listing_view();
    for (tool, params, want) in [
        ("list_entities_by_type", json!({"entity_type": "class"}), 12),
        ("list_entities_by_layer", json!({"layer": "code"}), 13),
        (
            "list_entities_by_source",
            json!({"source_toolkit": "repo"}),
            9,
        ),
        (
            "search_graph",
            json!({"query": "a", "show_all_edges": false}),
            12,
        ),
    ] {
        let mut params = params;
        params["output_format"] = json!("json");
        params["sort"] = json!("name");
        let (seen, first) = every_page(&view, tool, &params, 5);
        let distinct: BTreeSet<&String> = seen.iter().collect();
        assert_eq!(seen.len(), want, "{tool}: {seen:?}");
        assert_eq!(distinct.len(), want, "{tool}: a match came back twice");
        assert_eq!(first["total"], json!(want), "{tool}");
        assert_eq!(first["revision"], json!(11), "{tool}");
        assert_eq!(
            (first["offset"].clone(), first["limit"].clone()),
            (json!(0), json!(5)),
            "{tool}"
        );
        // Sorted by name, then id: "Alpha-03" first ("Alpha-07" of repo's).
        let first_id = if tool == "list_entities_by_source" {
            "c07"
        } else {
            "c03"
        };
        assert_eq!(
            seen.first().map(String::as_str),
            Some(first_id),
            "{tool}: {seen:?}"
        );
    }
}

#[test]
fn each_sort_orders_with_a_stable_id_tie_break() {
    let view = listing_view();
    let order = |sort: &str| {
        let document = json_of(
            &view,
            "list_entities_by_layer",
            &json!({"layer": "code", "sort": sort, "limit": 0, "output_format": "json"}),
        );
        ids(&document["entities"], None)
    };
    let by_name = order("name");
    assert_eq!(&by_name[..3], ["c03", "c07", "c11"], "Alpha-03/07/11");
    // The hub has 11 edges, every other class one, the function none: the
    // tie between the classes is broken by id.
    let by_degree = order("degree");
    assert_eq!(by_degree[0], "c05");
    assert_eq!(&by_degree[1..4], ["c00", "c01", "c02"]);
    assert_eq!(by_degree.last().map(String::as_str), Some("f"));
    // Types: class before function.
    assert_eq!(order("type").last().map(String::as_str), Some("f"));
    // A listing has no score: `score` orders by name.
    assert_eq!(order("score"), by_name);
    let refused = dispatch(&Call {
        tool: "list_entities_by_layer",
        family: "inventory",
        params: json!({"layer": "code", "sort": "size"})
            .as_object()
            .unwrap_or(&Map::new()),
        view: &view,
    });
    assert!(
        matches!(refused, Some(Err(_))),
        "an unknown sort is refused"
    );
}

#[test]
fn without_a_sort_the_listing_keeps_graph_order() {
    let view = listing_view();
    let document = json_of(
        &view,
        "list_entities_by_type",
        &json!({"entity_type": "class", "limit": 3, "offset": 2, "output_format": "json"}),
    );
    assert_eq!(ids(&document["entities"], None), ["c02", "c03", "c04"]);
    assert_eq!(document["total"], json!(12));
}

/// v1 read `2 * limit` rows and filtered them by source: with the `wiki`
/// classes every third, a page of 4 read 8 rows and kept 3.
#[test]
fn a_source_filtered_page_is_full_whenever_enough_matches_exist() {
    let view = listing_view();
    for tool in ["list_entities_by_type", "list_entities_by_layer"] {
        let document = json_of(
            &view,
            tool,
            &json!({"entity_type": "class", "layer": "code", "source_toolkit": "wiki",
                    "limit": 4, "output_format": "json"}),
        );
        assert_eq!(
            ids(&document["entities"], None),
            ["c00", "c03", "c06", "c09"],
            "{tool}"
        );
        assert_eq!(document["total"], json!(4), "{tool}");
    }
    let document = json_of(
        &view,
        "search_graph",
        &json!({"query": "a", "source_toolkit": "wiki", "top_k": 4, "show_all_edges": false,
                "output_format": "json"}),
    );
    assert_eq!(document["initial_matches"], json!(4));
    assert_eq!(document["total"], json!(4));
}

#[test]
fn search_graph_sorts_by_score_name_or_degree() {
    let view = listing_view();
    let hits = |sort: &str| {
        let document = json_of(
            &view,
            "search_graph",
            &json!({"query": "zeta", "sort": sort, "top_k": 10, "show_all_edges": false,
                    "output_format": "json"}),
        );
        let found: Vec<String> = ids(&document["results"], Some("entity"))
            .into_iter()
            .take(usize::try_from(document["initial_matches"].as_u64().unwrap_or(0)).unwrap_or(0))
            .collect();
        found
    };
    assert_eq!(hits("score"), ["c00", "c04", "c08"]);
    assert_eq!(hits("degree"), ["c00", "c04", "c08"]);
    assert_eq!(hits("name"), ["c00", "c04", "c08"]);
}

// ---------------------------------------------------------- get_subgraph

/// A three-level tree under `root`: `aN` (10, calls), each with `bN_M` (5,
/// uses), each with one `cN_M` (contains). `a0` also has an extra edge to
/// `a1`, so it is the most connected first-hop node.
fn tree_view() -> GraphView {
    let mut graph = Graph::new();
    graph.insert_node("root".to_owned(), node("Root", "service", "repo", "r.py"));
    for a in 0..10 {
        let a_id = format!("a{a}");
        graph.insert_node(a_id.clone(), node(&a_id, "class", "repo", "a.py"));
        edge(&mut graph, "root", &a_id, "calls");
        for b in 0..5 {
            let b_id = format!("b{a}_{b}");
            graph.insert_node(b_id.clone(), node(&b_id, "function", "repo", "b.py"));
            edge(&mut graph, &a_id, &b_id, "uses");
            let c_id = format!("c{a}_{b}");
            let source = if a == 9 { "wiki" } else { "repo" };
            graph.insert_node(c_id.clone(), node(&c_id, "variable", source, "secret.md"));
            edge(&mut graph, &b_id, &c_id, "contains");
        }
    }
    edge(&mut graph, "a0", "a1", "calls");
    GraphView::new(graph, 3)
}

fn subgraph(view: &GraphView, params: &Value) -> Value {
    json_of(view, "get_subgraph", params)
}

fn node_ids(document: &Value) -> Vec<String> {
    ids(&document["nodes"], None)
}

#[test]
fn get_subgraph_never_answers_more_than_the_cap_and_keeps_the_nearest_and_most_connected() {
    let view = tree_view();
    let all = subgraph(&view, &json!({"seeds": ["root"], "depth": 3}));
    assert_eq!(all["reachable_total"], json!(111));
    assert_eq!(all["truncated"], json!(false));
    assert_eq!(all["revision"], json!(3));
    let cut = subgraph(
        &view,
        &json!({"seeds": ["root"], "depth": 3, "max_nodes": 4}),
    );
    let kept = node_ids(&cut);
    // The seed, then hop 1 by degree (a0: root + a1 + 5 = 7, a1: 7, others
    // 6), ties by id.
    assert_eq!(kept, ["root", "a0", "a1", "a2"]);
    assert_eq!(cut["truncated"], json!(true));
    assert_eq!(cut["reachable_total"], json!(111));
    // Only the edges between returned nodes.
    let returned: BTreeSet<&str> = kept.iter().map(String::as_str).collect();
    let edges = cut["edges"].as_array().cloned().unwrap_or_default();
    assert_ne!(edges, Vec::<Value>::new(), "the kept nodes are connected");
    for edge in &edges {
        assert!(
            returned.contains(edge["source"].as_str().unwrap_or_default())
                && returned.contains(edge["target"].as_str().unwrap_or_default()),
            "{edge}"
        );
    }
    assert_eq!(edges.len(), 4, "root→a0/a1/a2 and a0→a1");
}

#[test]
fn get_subgraph_clamps_max_nodes_to_the_hard_cap() {
    let mut graph = Graph::new();
    graph.insert_node("hub".to_owned(), node("Hub", "class", "repo", "h.py"));
    for index in 0..2_100 {
        let id = format!("n{index:04}");
        graph.insert_node(id.clone(), node(&id, "function", "repo", "n.py"));
        edge(&mut graph, "hub", &id, "calls");
    }
    let view = GraphView::new(graph, 1);
    let document = subgraph(&view, &json!({"seeds": ["hub"], "max_nodes": 1_000_000}));
    assert_eq!(document["nodes"].as_array().map(Vec::len), Some(2_000));
    assert_eq!(document["reachable_total"], json!(2_101));
    assert_eq!(document["truncated"], json!(true));
    let default = subgraph(&view, &json!({"seeds": ["hub"]}));
    assert_eq!(default["nodes"].as_array().map(Vec::len), Some(500));
}

/// Review of #3977: the seeds come first in the order named, so a cap below
/// their count keeps the first named; the answer says which seeds it cut
/// and the cap it applied (a cap of 0 is applied as 1, and says so).
#[test]
fn get_subgraph_keeps_the_seeds_in_order_and_reports_the_cut_and_the_cap() {
    let view = tree_view();
    // a5 has fewer edges than a0 (6 against 7): ranked by degree it would
    // lose to a0, named first it is kept.
    let cut = subgraph(&view, &json!({"seeds": ["a5", "a0", "a1"], "max_nodes": 2}));
    assert_eq!(node_ids(&cut), ["a5", "a0"]);
    assert_eq!(cut["seeds"], json!(["a5", "a0"]));
    assert_eq!(cut["dropped_seeds"], json!(["a1"]));
    assert_eq!(cut["max_nodes"], json!(2));
    let zero = subgraph(&view, &json!({"seeds": ["root"], "max_nodes": 0}));
    assert_eq!(zero["max_nodes"], json!(1));
    assert_eq!(node_ids(&zero), ["root"]);
    assert_eq!(zero["dropped_seeds"], json!([]));
    // The edge shape is every other read tool's.
    let edge = &subgraph(&view, &json!({"seeds": ["root"], "max_nodes": 2}))["edges"][0];
    assert_eq!(edge["type"], json!("calls"), "{edge}");
    assert!(edge.get("relation_type").is_none(), "{edge}");
}

#[test]
fn get_subgraph_filters_types_relations_and_sources_and_seeds_from_a_query() {
    let view = tree_view();
    let functions = subgraph(
        &view,
        &json!({"seeds": ["a3"], "depth": 3, "entity_types": "function"}),
    );
    assert_eq!(
        node_ids(&functions),
        ["a3", "b3_0", "b3_1", "b3_2", "b3_3", "b3_4"]
    );
    let calls_only = subgraph(
        &view,
        &json!({"seeds": ["a0"], "depth": 2, "relation_types": ["CALLS"]}),
    );
    let mut reached = node_ids(&calls_only);
    reached.sort();
    assert_eq!(reached.len(), 11, "a0, root, a1..a9: {reached:?}");
    assert!(reached.iter().all(|id| !id.starts_with('b')));
    let repo_only = subgraph(
        &view,
        &json!({"seeds": ["a9"], "depth": 2, "source_toolkit": "repo"}),
    );
    assert!(node_ids(&repo_only).iter().all(|id| !id.starts_with('c')));
    let searched = subgraph(&view, &json!({"query": "Root", "depth": 1}));
    assert_eq!(searched["seeds"], json!(["root"]));
    assert_eq!(searched["reachable_total"], json!(11));
    let unseeded = subgraph(&view, &json!({}));
    assert!(unseeded["error"].is_string(), "{unseeded}");
    let missing = subgraph(&view, &json!({"seeds": ["root", "nope"]}));
    assert_eq!(missing["missing"], json!(["nope"]));
}

/// ADR-0028 D3: the runner hands the tool the caller's view, so a hidden
/// document's entities are neither seeds nor reached.
#[test]
fn get_subgraph_reads_the_callers_view() {
    let mut view = tree_view();
    view.restricted.insert(
        ("wiki".to_owned(), "secret.md".to_owned()),
        Acl::Restricted {
            principals: vec![Principal {
                kind: PrincipalKind::User,
                id: "7".to_owned(),
            }],
        },
    );
    let outsider = Caller {
        user_id: Some("9".to_owned()),
        ..Caller::default()
    };
    let seen = view
        .for_caller(&outsider)
        .unwrap_or_else(|| panic!("hidden"));
    let document = subgraph(&seen, &json!({"seeds": ["a9", "c9_0"], "depth": 3}));
    let reached = node_ids(&document);
    assert!(
        reached.iter().all(|id| !id.starts_with("c9_")),
        "{reached:?}"
    );
    assert_eq!(document["missing"], json!(["c9_0"]));
    let owner = subgraph(&view, &json!({"seeds": ["a9"], "depth": 2}));
    assert!(node_ids(&owner).iter().any(|id| id == "c9_0"));
}

#[test]
fn get_entities_by_ids_is_bounded_and_reports_the_revision() {
    let view = tree_view();
    let named: Vec<String> = (0..10).map(|a| format!("a{a}")).collect();
    let document = json_of(
        &view,
        "get_entities_by_ids",
        &json!({"entity_ids": named, "max_nodes": 3, "include_bridging": true}),
    );
    assert_eq!(
        ids(&document["results"], Some("entity")),
        ["a0", "a1", "a2"]
    );
    assert_eq!(document["truncated"], json!(true));
    assert_eq!(document["revision"], json!(3));
    for edge in document["edges"].as_array().into_iter().flatten() {
        for end in ["source", "target"] {
            assert!(
                ["a0", "a1", "a2"].contains(&edge[end].as_str().unwrap_or_default()),
                "{edge}"
            );
        }
    }
    let whole = json_of(
        &view,
        "get_entities_by_ids",
        &json!({"entity_ids": ["a0", "a1"]}),
    );
    assert_eq!(whole["truncated"], json!(false));
    // Review of #3977: the default text form says it was cut, and the JSON
    // form counts only the bridges that survived the cut.
    let text = run(
        &view,
        "inventory",
        "get_entities_by_ids",
        &json!({"entity_ids": ["a0", "a5"], "max_nodes": 2, "output_format": "text"}),
    );
    assert!(
        text.contains("Showing 2 of 3 entities (max_nodes)"),
        "{text}"
    );
    let bridged = json_of(
        &view,
        "get_entities_by_ids",
        &json!({"entity_ids": ["a0", "a5"], "max_nodes": 2}),
    );
    assert_eq!(bridged["truncated"], json!(true));
    assert_eq!(bridged["bridging_nodes_added"], json!(0));
}
