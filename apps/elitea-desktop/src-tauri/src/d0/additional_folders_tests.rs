//! Additional folders (read only): a turn's session gets the folder's list
//! at the turn's start, reads a file there, and loses it when the person
//! removes the folder.

use super::hand_floor_tests::{Thread, event_of, handed, platform};
use super::*;

#[tokio::test]
async fn a_turn_reads_an_added_folder_until_it_is_removed() {
    let added = tempfile::tempdir().unwrap();
    let added_path = elitea_local_tools::sys::canonicalize(added.path()).unwrap();
    std::fs::write(added_path.join("spec.md"), "the shared spec\n").unwrap();
    let file = added_path.join("spec.md").display().to_string();
    let read = json!({ "path": file });
    let thread = Thread::new(handed(&[]), move |n| match n % 2 {
        0 => tool_call(&format!("call-read-{n}"), "read_file", &read),
        _ => say("Done."),
    });
    let server = serve(platform(thread)).await;
    let h = harness(server, allowed(), UiDecision::AllowOnce).await;
    let store = crate::trust::TrustStore::new(
        h.workspaces.clone(),
        Some(h.app.path().join("config").join("rules.json")),
        vec![h.app.path().to_owned()],
    );
    h.host.set_trust_store(store.clone());
    let policy = h.host.local_work_policy();
    let pick = store
        .folder_picked(&h.workspace_id, &policy, &added_path)
        .expect("picked");
    store
        .folder_add(
            &h.workspace_id,
            &policy,
            &pick.token,
            pick.confirmation_version,
        )
        .expect("added");

    let first = h.host.start(request(&h.workspace_id)).await.unwrap();
    until_done_of(&h, &first.turn_id).await;
    let result = event_of(&h, "tool_result", Some(&first.turn_id)).await;
    assert_eq!(result.payload["ok"], true, "{}", result.payload);

    store
        .folder_remove(&h.workspace_id, &policy, &added_path.display().to_string())
        .expect("removed");
    // What the app's listener does on `trust://event`.
    h.host.trust_changed(Some(&h.workspace_id)).await;
    let second = h.host.start(request(&h.workspace_id)).await.unwrap();
    until_done_of(&h, &second.turn_id).await;
    let result = event_of(&h, "tool_result", Some(&second.turn_id)).await;
    assert_eq!(result.payload["ok"], false, "{}", result.payload);
    assert!(
        result.payload.to_string().contains("outside the workspace"),
        "{}",
        result.payload
    );
}
