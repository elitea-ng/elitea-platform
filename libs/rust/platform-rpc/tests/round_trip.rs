//! Round trips against the `testing` servers over a real loopback listener.

use std::time::Duration;

use bytes::Bytes;
use elitea_object_ids::{ProjectId, SkillId, SkillVersionId};
use elitea_platform_rpc::artifacts::{
    ArtifactClient, ArtifactError, Caller, ListObjects, PutObject, RuntimeClaim,
};
use elitea_platform_rpc::internal_tools::{
    CallFrame, InternalToolClient, InvokeToolkit, Outcome, Scope, SearchSkillsRequest,
    ToolCallError,
};
use elitea_platform_rpc::pb;
use elitea_platform_rpc::testing::{FakeArtifactStore, FakeInternalTools, serve};
use elitea_platform_rpc::{AdminGrant, Bearer, InternalRunToken};

fn project(n: u128) -> ProjectId {
    ProjectId::from_test_number(n)
}

fn caller(token: &str, project_id: u128) -> Caller {
    Caller::new(Bearer::new(token).expect("bearer"), project(project_id))
}

fn body(len: usize) -> Vec<u8> {
    (0..len)
        .map(|index| u8::try_from(index % 251).unwrap_or(0))
        .collect()
}

#[tokio::test]
async fn a_multi_chunk_object_round_trips_byte_identical() {
    let store = FakeArtifactStore::new()
        .grant("tok", project(7))
        .with_bucket(project(7), "files");
    let client = ArtifactClient::new(serve(Some(store.clone()), None));
    let caller = caller("tok", 7).with_claim(RuntimeClaim {
        execution_id: "exec-1".to_owned(),
        generation: 3,
        claim_id: "claim-1".to_owned(),
        fence: "f".to_owned(),
    });
    // Over two 1 MiB put chunks, and read back in many 64 KiB chunks.
    let original = body(2 * 1024 * 1024 + 17);
    let written = client
        .put_object(
            &caller,
            PutObject {
                bucket: "files".to_owned(),
                key: "dir/big.bin".to_owned(),
                media_type: "application/x-test".to_owned(),
                overwrite: false,
            },
            Bytes::from(original.clone()),
        )
        .await
        .expect("put");
    assert_eq!(
        written.size_bytes,
        i64::try_from(original.len()).expect("len")
    );
    assert_eq!(
        store
            .object(project(7), "files", "dir/big.bin")
            .expect("stored")
            .bytes,
        original
    );

    let store = store.chunk_bytes(64 * 1024);
    let reader = client
        .get_object(&caller, "files", "dir/big.bin")
        .await
        .expect("get");
    assert_eq!(reader.info.media_type, "application/x-test");
    assert_ne!(reader.info.etag, "");
    assert_eq!(reader.read_to_end(u64::MAX).await.expect("read"), original);

    let reader = client
        .get_object(&caller, "files", "dir/big.bin")
        .await
        .expect("get");
    assert!(matches!(
        reader.read_to_end(1024).await,
        Err(ArtifactError::TooLarge(_))
    ));
    assert!(
        store
            .claims()
            .iter()
            .all(|claim| claim.claim_id == "claim-1" && claim.generation == 3)
    );
}

#[tokio::test]
async fn refusals_carry_the_routes_http_status() {
    let store = FakeArtifactStore::new()
        .grant("tok", project(7))
        .with_object(project(7), "files", "a.txt", b"a")
        .refuse("secret.txt", 415, "UnsupportedMediaType", "nope");
    let client = ArtifactClient::new(serve(Some(store), None));

    let missing = client
        .stat(&caller("tok", 7), "files", "nope.txt")
        .await
        .unwrap_err();
    assert_eq!(missing.http_status(), Some(404));
    let other_project = client
        .stat(&caller("tok", 8), "files", "a.txt")
        .await
        .unwrap_err();
    assert_eq!(other_project.http_status(), Some(403));
    let bad_bearer = client
        .stat(&caller("other", 7), "files", "a.txt")
        .await
        .unwrap_err();
    assert_eq!(bad_bearer.http_status(), Some(401));
    let refused = client
        .stat(&caller("tok", 7), "files", "secret.txt")
        .await
        .unwrap_err();
    match refused {
        ArtifactError::Refused(refusal) => {
            assert_eq!(refusal.http_status, 415);
            assert_eq!(refusal.code, "UnsupportedMediaType");
            assert_eq!(refusal.message, "nope");
        }
        other => panic!("expected a refusal, got {other:?}"),
    }
    let taken = client
        .put_object(
            &caller("tok", 7),
            PutObject {
                bucket: "files".to_owned(),
                key: "a.txt".to_owned(),
                ..PutObject::default()
            },
            Bytes::from_static(b"b"),
        )
        .await
        .unwrap_err();
    assert_eq!(taken.http_status(), Some(409));
}

#[tokio::test]
async fn a_listing_streams_its_pages_and_resumes_at_a_cursor() {
    let mut store = FakeArtifactStore::new()
        .grant("tok", project(7))
        .page_size(2);
    for key in ["a", "b", "c", "d", "e"] {
        store = store.with_object(project(7), "files", key, key.as_bytes());
    }
    let client = ArtifactClient::new(serve(Some(store), None));
    let mut pages = client
        .list_objects(
            &caller("tok", 7),
            ListObjects {
                bucket: "files".to_owned(),
                max_pages: 2,
                ..ListObjects::default()
            },
        )
        .await
        .expect("list");
    let first = pages.next().await.expect("page").expect("first");
    let second = pages.next().await.expect("page").expect("second");
    assert!(pages.next().await.expect("end").is_none());
    assert_eq!(first.objects.len(), 2);
    assert_eq!(second.next_cursor, "d");
    let mut rest = client
        .list_objects(
            &caller("tok", 7),
            ListObjects {
                bucket: "files".to_owned(),
                cursor: second.next_cursor,
                ..ListObjects::default()
            },
        )
        .await
        .expect("list");
    let last = rest.next().await.expect("page").expect("last");
    assert_eq!(
        last.objects
            .iter()
            .map(|o| o.key.as_str())
            .collect::<Vec<_>>(),
        ["e"]
    );
    assert_eq!(last.next_cursor, "");

    let missing = client
        .list_objects(
            &caller("tok", 7),
            ListObjects {
                bucket: "nope".to_owned(),
                ..ListObjects::default()
            },
        )
        .await;
    assert_eq!(
        missing.err().and_then(|error| error.http_status()),
        Some(404)
    );
}

#[tokio::test]
async fn buckets_and_deletes_round_trip() {
    let store = FakeArtifactStore::new()
        .grant("tok", project(7))
        .with_object(project(7), "files", "a", b"a")
        .with_object(project(7), "files", "b", b"b");
    let client = ArtifactClient::new(serve(Some(store.clone()), None));
    let me = caller("tok", 7);
    let created = client
        .create_bucket(&me, "new", Some(30))
        .await
        .expect("create");
    assert_eq!(created.retention_days, Some(30));
    assert_eq!(
        client
            .create_bucket(&me, "new", None)
            .await
            .unwrap_err()
            .http_status(),
        Some(409)
    );
    let names = client
        .list_buckets(&me)
        .await
        .expect("buckets")
        .into_iter()
        .map(|bucket| bucket.name)
        .collect::<Vec<_>>();
    assert_eq!(names, ["files", "new"]);
    client.delete(&me, "files", "a").await.expect("delete");
    let batch = client
        .delete_batch(&me, "files", vec!["a".to_owned(), "b".to_owned()])
        .await
        .expect("batch");
    assert_eq!(batch.deleted, ["b"]);
    assert_eq!(batch.failed[0].key, "a");
    assert!(store.object(project(7), "files", "b").is_none());
}

#[tokio::test]
async fn a_tool_call_streams_progress_then_its_result() {
    let tools = FakeInternalTools::new("actor")
        .with_tools(r#"{"tools":[{"name":"run"}]}"#)
        .with_call_result(
            &["admitted", "running"],
            r#"{"content":[],"isError":false}"#,
        );
    let client = InternalToolClient::new(serve(None, Some(tools.clone())));
    let bearer = Bearer::new("actor").expect("bearer");
    let scope = Scope {
        project_id: project(7),
        scope: "applications".to_owned(),
    };
    assert_eq!(
        client.list_tools(&bearer, &scope).await.expect("list"),
        Outcome::Result(Bytes::from_static(br#"{"tools":[{"name":"run"}]}"#))
    );
    let mut call = client
        .call_tool(&bearer, &scope, "run", Bytes::from_static(b"{\"q\":1}"))
        .await
        .expect("call");
    assert_eq!(
        call.next().await.expect("frame"),
        Some(CallFrame::Progress("admitted".to_owned()))
    );
    assert_eq!(
        call.next().await.expect("frame"),
        Some(CallFrame::Progress("running".to_owned()))
    );
    assert!(matches!(
        call.next().await.expect("frame"),
        Some(CallFrame::Done(Outcome::Result(_)))
    ));
    assert_eq!(call.next().await.expect("end"), None);
    let recorded = tools.calls();
    assert_eq!(recorded[0].project_id, project(7));
    assert_eq!(recorded[0].scope, "applications");
    assert_eq!(recorded[0].arguments, Bytes::from_static(b"{\"q\":1}"));
}

#[tokio::test]
async fn an_admin_assistant_turn_carries_its_grant_beside_the_run_credentials() {
    let tools = FakeInternalTools::new("actor")
        .with_admin_tools(r#"{"tools":[{"name":"whoami"}]}"#)
        .with_admin_result(r#"{"isError":false}"#);
    let client = InternalToolClient::new(serve(None, Some(tools.clone())));
    let bearer = Bearer::new("actor").expect("bearer");
    let obo = InternalRunToken::new("eio1.eyJ2IjoxfQ.sig").expect("obo");
    let grant = AdminGrant::new("eag1.AbCdEf").expect("grant");
    assert_eq!(
        client
            .list_admin_tools(&bearer, &obo, &grant)
            .await
            .expect("list"),
        Outcome::Result(Bytes::from_static(br#"{"tools":[{"name":"whoami"}]}"#))
    );
    let result = client
        .call_admin_tool(
            &bearer,
            &obo,
            &grant,
            "read_users",
            Bytes::from_static(b"{\"view\":\"accounts\"}"),
        )
        .await
        .expect("call");
    assert_eq!(result, Bytes::from_static(br#"{"isError":false}"#));
    let calls = tools.admin_calls();
    assert_eq!(calls.len(), 2);
    for call in &calls {
        assert_eq!(call.bearer, "actor");
        assert_eq!(call.grant.as_deref(), Some("eag1.AbCdEf"));
        assert_eq!(call.obo.as_deref(), Some("eio1.eyJ2IjoxfQ.sig"));
    }
    assert_eq!(calls[1].name, "read_users");
    assert_eq!(
        calls[1].arguments,
        Bytes::from_static(b"{\"view\":\"accounts\"}")
    );
}

#[tokio::test]
async fn an_admin_assistant_refusal_is_a_refusal_not_a_hop_failure() {
    let tools = FakeInternalTools::new("actor")
        .refusing(403, r#"{"code":"admin_assistant.grant_invalid"}"#);
    let client = InternalToolClient::new(serve(None, Some(tools)));
    let bearer = Bearer::new("actor").expect("bearer");
    let obo = InternalRunToken::new("eio1.eyJ2IjoxfQ.sig").expect("obo");
    let grant = AdminGrant::new("eag1.AbCdEf").expect("grant");
    let listed = client.list_admin_tools(&bearer, &obo, &grant).await;
    assert!(matches!(
        listed,
        Err(ToolCallError::Refused(refusal)) if refusal.http_status == 403
    ));
    let called = client
        .call_admin_tool(&bearer, &obo, &grant, "whoami", Bytes::new())
        .await;
    assert!(matches!(
        called,
        Err(ToolCallError::Refused(refusal)) if refusal.http_status == 403
    ));
}

#[tokio::test]
async fn a_refusal_decodes_its_status_and_body() {
    let tools = FakeInternalTools::new("actor").refusing(403, r#"{"error":"MCP disabled"}"#);
    let client = InternalToolClient::new(serve(None, Some(tools)));
    let bearer = Bearer::new("actor").expect("bearer");
    let scope = Scope {
        project_id: project(7),
        scope: String::new(),
    };
    match client.list_tools(&bearer, &scope).await {
        Err(ToolCallError::Refused(refusal)) => {
            assert_eq!(refusal.http_status, 403);
            assert_eq!(
                refusal.body,
                Bytes::from_static(br#"{"error":"MCP disabled"}"#)
            );
        }
        other => panic!("expected a refusal, got {other:?}"),
    }
    let invoked = client
        .invoke_toolkit(&bearer, InvokeToolkit::default())
        .await;
    assert!(matches!(invoked, Err(ToolCallError::Refused(refusal)) if refusal.http_status == 403));
}

#[tokio::test]
async fn a_toolkit_invocation_skips_progress() {
    let tools = FakeInternalTools::new("cb")
        .with_invoke_result(&["admitted"], r#"{"ok":true,"result":"x"}"#);
    let client = InternalToolClient::new(serve(None, Some(tools.clone())));
    let result = client
        .invoke_toolkit(
            &Bearer::new("cb").expect("bearer"),
            InvokeToolkit {
                project_id: project(7),
                toolkit_id: "00000000-0000-0000-0000-000000000012".to_owned(),
                tool_name: "search".to_owned(),
                tool_params: Bytes::from_static(b"{}"),
                request_id: "r-1".to_owned(),
            },
        )
        .await
        .expect("invoke");
    assert_eq!(result, Bytes::from_static(br#"{"ok":true,"result":"x"}"#));
    assert_eq!(
        tools.calls()[0].scope,
        "00000000-0000-0000-0000-000000000012"
    );
}

#[tokio::test]
async fn dropping_a_call_cancels_it_on_the_server() {
    let tools = FakeInternalTools::new("actor")
        .with_call_result(&["admitted"], "{}")
        .hanging();
    let client = InternalToolClient::new(serve(None, Some(tools.clone())));
    let bearer = Bearer::new("actor").expect("bearer");
    let scope = Scope {
        project_id: project(7),
        scope: String::new(),
    };
    let mut call = client
        .call_tool(&bearer, &scope, "slow", Bytes::new())
        .await
        .expect("call");
    assert_eq!(
        call.next().await.expect("frame"),
        Some(CallFrame::Progress("admitted".to_owned()))
    );
    assert_eq!(tools.released(), 0);
    drop(call);
    for _ in 0..100 {
        if tools.released() == 1 {
            return;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    panic!("the server kept the dropped call");
}

#[tokio::test]
async fn a_provider_toolkit_lists_and_invokes_as_the_caller() {
    use elitea_platform_rpc::pb;
    use elitea_platform_rpc::provider_tools::InvokeProviderTool;
    let tools = FakeInternalTools::new("actor")
        .with_provider_tools(pb::ProviderToolListResponseV1 {
            toolkit_type: "wikis_query".to_owned(),
            tools: vec![pb::ProviderToolV1 {
                name: "ask".to_owned(),
                description: "Ask the wiki".to_owned(),
                input_schema_json: Bytes::from_static(br#"{"type":"object"}"#),
                read_only: true,
            }],
        })
        .with_provider_result(pb::ProviderToolResultV1 {
            ok: true,
            result: "an answer".to_owned(),
            toolkit_id: "00000000-0000-0000-0000-000000000041".to_owned(),
            toolkit_type: "wikis_query".to_owned(),
            invocation_id: "inv-1".to_owned(),
            ..pb::ProviderToolResultV1::default()
        });
    let client = InternalToolClient::new(serve(None, Some(tools.clone())));
    let bearer = Bearer::new("actor").expect("bearer");
    let listing = client
        .list_provider_tools(
            &bearer,
            None,
            project(7),
            "00000000-0000-0000-0000-000000000041",
        )
        .await
        .expect("listing");
    assert_eq!(listing.toolkit_type, "wikis_query");
    assert_eq!(listing.tools[0].name, "ask");
    let result = client
        .invoke_provider_tool(
            &bearer,
            None,
            InvokeProviderTool {
                project_id: project(7),
                toolkit_id: "00000000-0000-0000-0000-000000000041".to_owned(),
                tool_name: "ask".to_owned(),
                tool_params: Bytes::from_static(br#"{"question":"q"}"#),
                request_id: "r-1".to_owned(),
            },
        )
        .await
        .expect("invoke");
    assert!(result.ok);
    assert_eq!(result.result, "an answer");
    let calls = tools.calls();
    assert_eq!(calls[1].project_id, project(7));
    assert_eq!(calls[1].scope, "00000000-0000-0000-0000-000000000041");
    assert_eq!(calls[1].bearer, "actor");

    let refusing = FakeInternalTools::new("actor").refusing(403, r#"{"error":"no access"}"#);
    let client = InternalToolClient::new(serve(None, Some(refusing)));
    let refused = client
        .invoke_provider_tool(&bearer, None, InvokeProviderTool::default())
        .await;
    assert!(matches!(refused, Err(ToolCallError::Refused(refusal)) if refusal.http_status == 403));
}

#[tokio::test]
async fn a_launch_without_a_version_sends_an_empty_version_id() {
    use elitea_object_ids::{ApplicationId, ApplicationVersionId};
    use elitea_platform_rpc::internal_tools::AdmitDelegatedLaunchRequest;
    use elitea_platform_rpc::pb;
    let app = ApplicationId::from_test_number(5);
    let tools = FakeInternalTools::new("actor").with_admit_launch(
        "agent",
        app,
        pb::AdmitDelegatedLaunchResponseV1 {
            admitted: true,
            ..pb::AdmitDelegatedLaunchResponseV1::default()
        },
    );
    let client = InternalToolClient::new(serve(None, Some(tools.clone())));
    let bearer = Bearer::new("actor").expect("bearer");
    let launch = |version_id| AdmitDelegatedLaunchRequest {
        project_id: project(7),
        kind: "agent".to_owned(),
        id: app,
        version_id,
        ..AdmitDelegatedLaunchRequest::default()
    };
    client
        .admit_delegated_launch(&bearer, launch(None))
        .await
        .expect("latest");
    let version = ApplicationVersionId::from_test_number(9);
    client
        .admit_delegated_launch(&bearer, launch(Some(version)))
        .await
        .expect("pinned");
    let sent = tools.admit_requests();
    assert_eq!(sent[0].version_id, "");
    assert_eq!(sent[1].version_id, version.to_string());
    // A launch without the discovery floor sends nothing about it.
    assert_eq!(sent[0].discovery_floor_supported, None);
}

#[tokio::test]
async fn admit_delegated_launch_round_trips_claim_lineage_and_receipt() {
    use elitea_object_ids::{ApplicationId, ApplicationVersionId};
    use elitea_platform_rpc::internal_tools::AdmitDelegatedLaunchRequest;
    use elitea_platform_rpc::pb;
    let app = ApplicationId::from_test_number(12);
    let version = ApplicationVersionId::from_test_number(34);
    let launch_id = "a".repeat(64);
    let launch_digest = "b".repeat(64);
    let def_digest = "c".repeat(64);
    let args_digest = "d".repeat(64);
    let tools = FakeInternalTools::new("actor").with_admit_launch(
        "pipeline",
        app,
        pb::AdmitDelegatedLaunchResponseV1 {
            admitted: true,
            application_id: app.to_string(),
            version_id: version.to_string(),
            kind: "pipeline".to_owned(),
            name: "Report".to_owned(),
            launch_id: launch_id.clone(),
            launch_digest_sha256: launch_digest.clone(),
            definition_sha256: def_digest.clone(),
            admitted_depth: 1,
            durable_thread_supported: true,
            ..pb::AdmitDelegatedLaunchResponseV1::default()
        },
    );
    let client = InternalToolClient::new(serve(None, Some(tools.clone())));
    let bearer = Bearer::new("actor").expect("bearer");
    let resp = client
        .admit_delegated_launch(
            &bearer,
            AdmitDelegatedLaunchRequest {
                project_id: project(7),
                parent_execution_id: "0123456789abcdef0123456789abcdef".to_owned(),
                parent_generation: 2,
                kind: "pipeline".to_owned(),
                id: app,
                version_id: Some(version),
                active_ancestor_ids: Vec::new(),
                current_depth: 0,
                claim_id: "claim-1".to_owned(),
                fence_token: Bytes::from(vec![0x5a; 32]),
                parent_launch_id: String::new(),
                call_id: "call-1".to_owned(),
                batch_event_id: "evt-1".to_owned(),
                ordinal: 1,
                arguments_sha256: args_digest.clone(),
                discovery_floor: true,
            },
        )
        .await
        .expect("admit");
    assert_eq!(resp.launch_id, launch_id);
    assert_eq!(resp.launch_digest_sha256, launch_digest);
    assert_eq!(resp.definition_sha256, def_digest);
    assert_eq!(resp.admitted_depth, 1);
    assert!(resp.durable_thread_supported);
    let sent = tools.admit_requests();
    assert_eq!(sent[0].claim_id, "claim-1");
    assert_eq!(sent[0].fence_token.as_ref(), &[0x5a; 32]);
    assert_eq!(sent[0].parent_launch_id, "");
    assert_eq!(sent[0].call_id, "call-1");
    assert_eq!(sent[0].batch_event_id, "evt-1");
    assert_eq!(sent[0].ordinal, 1);
    assert_eq!(sent[0].arguments_sha256, args_digest);
    assert_eq!(sent[0].discovery_floor_supported, Some(true));
}

#[tokio::test]
async fn a_skill_search_answers_its_entries_and_counts() {
    let entry = pb::SkillSearchEntryV1 {
        skill_id: SkillId::from_test_number(3).to_string(),
        skill_version_id: SkillVersionId::from_test_number(4).to_string(),
        name: "deploy-helper".to_owned(),
        description: "Ships a release".to_owned(),
        argument_hint: "[env]".to_owned(),
    };
    let tools = FakeInternalTools::new("actor").with_skill_search(pb::SearchSkillsResponseV1 {
        skills: vec![entry],
        total_matching: 70,
        capped: true,
    });
    let client = InternalToolClient::new(serve(None, Some(tools.clone())));
    let answer = client
        .search_skills(
            &Bearer::new("actor").expect("bearer"),
            SearchSkillsRequest {
                project_id: project(7),
                query: "ship a release".to_owned(),
            },
        )
        .await
        .expect("search");
    assert_eq!(answer.total_matching, 70);
    assert!(answer.capped);
    assert_eq!(answer.skills.len(), 1);
    assert_eq!(answer.skills[0].skill_id, SkillId::from_test_number(3));
    assert_eq!(answer.skills[0].name, "deploy-helper");
    let requests = tools.skill_search_requests();
    assert_eq!(requests.len(), 1);
    assert_eq!(requests[0].query, "ship a release");
}

/// An elitea-main older than the method answers `Unimplemented`: a hop
/// failure the caller can tell from a refusal.
#[tokio::test]
async fn a_skill_search_of_an_older_main_is_a_hop_failure() {
    let tools = FakeInternalTools::new("actor");
    let client = InternalToolClient::new(serve(None, Some(tools)));
    let outcome = client
        .search_skills(
            &Bearer::new("actor").expect("bearer"),
            SearchSkillsRequest {
                project_id: project(7),
                query: String::new(),
            },
        )
        .await;
    assert!(matches!(
        outcome,
        Err(ToolCallError::Hop(status)) if status.code() == tonic::Code::Unimplemented
    ));
}
