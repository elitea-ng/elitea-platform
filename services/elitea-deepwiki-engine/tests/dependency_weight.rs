//! ADR-0058 E1.7b (#2648): the engine writes the untrusted envelope with the
//! small `elitea-untrusted-envelope` crate and never links the agent runtime
//! (`cargo tree -p elitea-deepwiki-engine` lists no `elitea-agent-runtime`).
//! The engine's lock file is the resolved graph of every target: a package
//! that is not in it is not in the tree.

#[test]
fn the_engine_does_not_link_the_agent_runtime() {
    let lock = include_str!("../Cargo.lock");
    let packages: Vec<&str> = lock
        .lines()
        .filter_map(|line| line.strip_prefix("name = \""))
        .filter_map(|rest| rest.strip_suffix('"'))
        .collect();
    assert!(
        packages.contains(&"elitea-untrusted-envelope"),
        "the envelope writer is not in the engine's graph"
    );
    assert!(
        !packages.contains(&"elitea-agent-runtime"),
        "the engine links the whole agent runtime; take the writer from elitea-untrusted-envelope"
    );
}
