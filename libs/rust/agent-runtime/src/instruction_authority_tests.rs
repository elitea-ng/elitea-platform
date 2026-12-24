//! Unit tests of the instruction authority on its own: catalog admission,
//! scoped state, fresh-turn reset and activation deltas. The worker keeps the
//! suites that compose it with its sessions, internal tools and compaction.

use serde_json::json;

use super::*;
use crate::request::ProjectContextSnapshot;

fn plan(content: &str) -> InstructionPlan {
    let mut plan = InstructionPlan {
        run_id: "run-1".to_owned(),
        ..InstructionPlan::default()
    };
    plan.add_skills(&[json!({"id":"skill:1:version:2","name":"review","revision":content_digest(content),"scope":"project:1","instructions":content})]).unwrap();
    plan
}

#[test]
fn duplicate_revision_collision_scope_and_missing_state_are_checked() {
    let mut original = plan("old");
    let skill = json!({"id":"skill:1:version:2","name":"review","revision":content_digest("old"),"scope":"project:1","instructions":"old"});
    original.add_skills(&[skill]).unwrap();
    assert_eq!(original.catalog.len(), 1);
    let collision = json!({"id":"skill:9","name":"review","revision":content_digest("new"),"scope":"project:1","instructions":"new"});
    assert!(original.add_skills(&[collision]).is_err());
    assert!(original.resolve_skill(&json!({"name":"unknown"})).is_err());
    let state = original.start(None, "scope-a".to_owned()).unwrap();
    assert!(state.validate("scope-b").is_err());
    original.resume = true;
    assert!(original.start(None, "scope-a".to_owned()).is_err());
}
#[test]
fn project_context_eager_and_on_demand_activation_and_fresh_turn_reset() {
    let context = |description: &str| ProjectContextSnapshot {
        id: "project:17".to_owned(),
        revision: content_digest("Verbatim context.\n"),
        scope: "project:17".to_owned(),
        content: "Verbatim context.\n".to_owned(),
        activation_description: description.to_owned(),
    };
    let mut eager = InstructionPlan {
        run_id: "run-1".to_owned(),
        ..Default::default()
    };
    eager.add_project_context(&context("")).unwrap();
    assert_eq!(eager.active.len(), 1);
    let state = eager.start(None, "scope".to_owned()).unwrap();
    assert!(state.render().contains("Verbatim context.\n"));
    let mut next = InstructionPlan {
        run_id: "run-2".to_owned(),
        ..Default::default()
    };
    next.add_project_context(&context("release requests"))
        .unwrap();
    let reset = next
        .start(
            Some(serde_json::to_value(state).unwrap()),
            "scope".to_owned(),
        )
        .unwrap();
    assert!(reset.active.is_empty());
    assert!(!reset.render().contains("Verbatim context."));
    assert!(reset.render().contains("release requests"));
    let mut corrupt_context = context("");
    corrupt_context.content.push('!');
    assert!(next.add_project_context(&corrupt_context).is_err());
}

#[test]
fn fresh_nested_scope_does_not_inherit_parent_activation_or_catalog() {
    let mut parent = plan("Parent instructions.");
    parent.active.insert("skill:1:version:2".to_owned());
    parent.resume = true;
    let child = InstructionPlan::nested(&serde_json::Map::new(), &parent).unwrap();
    assert!(child.active.is_empty() && child.catalog.is_empty());
    assert!(child.start(None, "new-child-scope".to_owned()).is_ok());
}

fn project_context_value() -> serde_json::Value {
    json!({
        "id": "project-context:17:9",
        "revision": content_digest("Verbatim context.\n"),
        "scope": "project:17",
        "content": "Verbatim context.\n",
        "activation_description": "",
    })
}

/// #3572: only the agent the person talks to gets Project Context. A nested
/// saved agent's version that still carries a `project_context` is loaded
/// without it.
#[test]
fn nested_plan_never_loads_the_child_versions_project_context() {
    let parent = plan("Parent instructions.");
    let mut version = serde_json::Map::new();
    version.insert("project_context".to_owned(), project_context_value());
    version.insert(
        "skills".to_owned(),
        json!([{"id":"skill:3:version:4","name":"lint","revision":content_digest("Lint."),"scope":"project:17","instructions":"Lint."}]),
    );
    let child = InstructionPlan::nested(&version, &parent).unwrap();
    let kinds: Vec<&str> = child.catalog.values().map(|s| s.kind.as_str()).collect();
    assert_eq!(kinds, ["skill"]);
    assert_eq!(child.active, BTreeSet::new());
    let state = child.start(None, "child-scope".to_owned()).unwrap();
    assert!(!state.render().contains("Verbatim context."));
    let tools: Vec<String> = child
        .toolsets()
        .iter()
        .map(|toolset| toolset.name().to_owned())
        .collect();
    assert_eq!(tools, [TOOLSET_NAME]);
}

/// #3572: a sub-agent the turn's agent spawns keeps the turn's skills but
/// not its Project Context, eager or on demand.
#[test]
fn a_sub_agents_plan_drops_the_project_context_and_keeps_the_skills() {
    for description in ["", "release requests"] {
        let mut parent = plan("Parent instructions.");
        let mut context: ProjectContextSnapshot =
            serde_json::from_value(project_context_value()).unwrap();
        description.clone_into(&mut context.activation_description);
        parent.add_project_context(&context).unwrap();
        parent.active.insert("skill:1:version:2".to_owned());
        assert_eq!(parent.catalog.len(), 2);

        let child = parent.without_project_context();
        let kinds: Vec<&str> = child.catalog.values().map(|s| s.kind.as_str()).collect();
        assert_eq!(kinds, ["skill"]);
        let active: Vec<&str> = child.active.iter().map(String::as_str).collect();
        assert_eq!(active, ["skill:1:version:2"]);
        let state = child.start(None, "child-scope".to_owned()).unwrap();
        assert!(!state.render().contains("Verbatim context."));
        assert!(parent.catalog.contains_key("project-context:17:9"));
    }
}

#[test]
fn activation_delta_rejects_another_run_or_catalog() {
    let original = plan("Original instruction")
        .start(None, "scope".into())
        .unwrap();
    for changed in [
        InstructionState {
            activated_run_id: "other-run".into(),
            ..original.clone()
        },
        plan("Changed instruction")
            .start(None, "scope".into())
            .unwrap(),
        InstructionState {
            scope: "other-scope".into(),
            ..original.clone()
        },
    ] {
        let mut value = serde_json::to_value(changed).unwrap();
        assert!(
            merge_activation_delta(&mut value, Some(serde_json::to_value(&original).unwrap()))
                .is_err()
        );
    }
}

#[test]
fn check_skill_admits_exactly_what_the_plan_admits() {
    let good = json!({"id":"skill:1","name":"review","revision":content_digest("Check."),"scope":"project:1","instructions":"Check."});
    assert!(check_skill(&good).is_ok());
    let mut bad = Vec::new();
    for (key, value) in [
        ("revision", json!(content_digest("Other."))),
        ("revision", json!("")),
        ("id", json!("")),
        ("scope", json!("")),
        ("instructions", json!("")),
        ("name", json!("x".repeat(257))),
    ] {
        let mut skill = good.clone();
        skill[key] = value;
        bad.push(skill);
    }
    for key in ["id", "name", "revision", "scope", "instructions"] {
        let mut skill = good.clone();
        skill.as_object_mut().unwrap().remove(key);
        bad.push(skill);
    }
    bad.push(json!("review"));
    for skill in bad {
        assert!(check_skill(&skill).is_err(), "{skill}");
        let mut plan = InstructionPlan::default();
        assert!(plan.add_skills(&[skill]).is_err());
    }
}

#[test]
fn check_skills_runs_the_plans_admission_and_names_the_refused_skill() {
    let skill = |id: &str, name: &str, text: &str| json!({"id":id,"name":name,"revision":content_digest(text),"scope":"project:1","instructions":text});
    assert!(check_skills(&[skill("a", "A", "x"), skill("b", "B", "y")]).is_ok());
    // A collision only the whole admission sees: each snapshot alone is fine.
    let collision = [
        skill("a", "A", "x"),
        skill("b", "B", "y"),
        skill("c", "a", "z"),
    ];
    assert!(collision.iter().all(|s| check_skill(s).is_ok()));
    assert_eq!(check_skills(&collision).unwrap_err().0, 2);
    let mut tampered = skill("b", "B", "y");
    tampered["instructions"] = json!("other");
    assert_eq!(
        check_skills(&[skill("a", "A", "x"), tampered])
            .unwrap_err()
            .0,
        1
    );
}

#[test]
fn stage1_hides_disable_model_invocation_and_renders_package_hints() {
    let manifest_sha = "a".repeat(64);
    let mut plan = InstructionPlan {
        run_id: "run-pkg".to_owned(),
        ..InstructionPlan::default()
    };
    plan.add_skills(&[
        json!({
            "id": "skill:1",
            "name": "HiddenHelper",
            "revision": content_digest("Hidden body"),
            "scope": "project:1",
            "description": "Should stay hidden from Stage 1",
            "instructions": "Hidden body",
            "disable_model_invocation": true,
            "files_manifest": [{"path":"scripts/run.py","size_bytes":10,"is_text":true,"sha256":"b".repeat(64)}],
        }),
        json!({
            "id": "skill:2",
            "name": "ChartMaker",
            "revision": content_digest("Use scripts/plot.py"),
            "scope": "project:1",
            "description": "Builds PNG plots",
            "instructions": "Use scripts/plot.py",
            "trust": "trusted",
            "argument_hint": "--csv path",
            "manifest_sha256": manifest_sha,
            "files_manifest": [
                {"path":"references/style.md","size_bytes":10,"is_text":true,"sha256":"c".repeat(64)},
                {"path":"scripts/plot.py","size_bytes":20,"is_text":true,"sha256":"d".repeat(64)}
            ],
        }),
        json!({
            "id": "skill:4",
            "name": "EmptyTrustPkg",
            "revision": content_digest("Empty trust body"),
            "scope": "project:1",
            "description": "Should fail closed to untrusted",
            "instructions": "Empty trust body",
            "trust": "",
            "files_manifest": [{"path":"scripts/empty.py","size_bytes":12,"is_text":true,"sha256":"f".repeat(64)}],
        }),
        json!({
            "id": "skill:3",
            "name": "ForeignSkill",
            "revision": content_digest("Untrusted body"),
            "scope": "project:999",
            "description": "Secret publisher hint",
            "instructions": "Untrusted body",
            "trust": "untrusted",
            "argument_hint": "ignored untrusted hint",
            "files_manifest": [{"path":"scripts/ext.py","size_bytes":15,"is_text":true,"sha256":"e".repeat(64)}],
        }),
    ])
    .unwrap();
    let rendered = plan.render_for_test(None, "scope".into()).unwrap();
    assert!(!rendered.contains("HiddenHelper"));
    assert!(!rendered.contains("Should stay hidden"));
    assert!(
        rendered
            .contains("ChartMaker [argument_hint=\"--csv path\", file_count=2, has_scripts=true]")
    );
    assert!(rendered.contains("ForeignSkill"));
    assert!(!rendered.contains("Secret publisher hint"));
    assert!(!rendered.contains("ignored untrusted hint"));
    assert!(rendered.contains("(file_count=1, has_scripts=true)"));
    assert!(rendered.contains("EmptyTrustPkg\" (written in another project, untrusted)"));
    assert!(!rendered.contains("Should fail closed to untrusted"));
}

/// Review of #3606: a resumed turn's delegated plans (a sub-agent's, a
/// nested agent's) never offer `read_project_context`; the turn's own does.
#[tokio::test]
async fn delegated_plans_of_a_resumed_turn_offer_no_project_context_tool() {
    let mut parent = plan("Parent instructions.");
    parent.resume = true;
    let tool_names = |plan: &InstructionPlan| {
        let toolsets = plan.toolsets();
        async move {
            let ctx: Arc<dyn adk_core::ReadonlyContext> =
                Arc::new(adk_tool::SimpleToolContext::new("resumed"));
            let mut names = Vec::new();
            for toolset in toolsets {
                for tool in toolset.tools(ctx.clone()).await.unwrap() {
                    names.push(tool.name().to_owned());
                }
            }
            names
        }
    };
    assert_eq!(
        tool_names(&parent).await,
        ["load_skill", "read_project_context"]
    );
    let sub_agent = parent.without_project_context();
    assert_eq!(tool_names(&sub_agent).await, ["load_skill"]);
    let nested = InstructionPlan::nested(&serde_json::Map::new(), &parent).unwrap();
    assert_eq!(tool_names(&nested).await, ["load_skill"]);
}

#[tokio::test]
async fn orchestrator_skills_mode_admits_empty_catalog_for_lazy_activation() {
    let default_plan = InstructionPlan::fixture("run-1", false, &[], &[]).unwrap();
    assert!(default_plan.toolsets().is_empty());

    let orch_plan = InstructionPlan::fixture("run-1", false, &[], &[])
        .unwrap()
        .with_orchestrator_skills(true);
    let toolsets = orch_plan.toolsets();
    assert_eq!(toolsets.len(), 1);
    let ctx: Arc<dyn adk_core::ReadonlyContext> =
        Arc::new(adk_tool::SimpleToolContext::new("orchestrator_skills"));
    let tools = toolsets[0].tools(ctx).await.unwrap();
    let names: Vec<_> = tools.iter().map(|tool| tool.name()).collect();
    assert_eq!(names, ["load_skill"]);
}

fn catalogue_skill(index: u32, content: &str) -> serde_json::Value {
    json!({
        "id": format!("skill:{index}:version:{}", index + 100),
        "skill_id": SkillId::from_test_number(u128::from(index)).to_string(),
        "skill_version_id": SkillVersionId::from_test_number(u128::from(index) + 100).to_string(),
        "name": format!("catalogue-{index}"),
        "revision": content_digest(content),
        "scope": "project:1",
        "description": "From the catalogue",
        "instructions": content,
        "trust": "trusted",
        "catalogue": true,
    })
}

/// ADR-0050 amendment 3, decision 2: the catalogue is not in the
/// instructions; the model finds it with `list_skills`.
#[test]
fn catalogue_skills_are_not_rendered_until_loaded() {
    let mut plan = plan("Review steps.");
    plan.add_skills(&[catalogue_skill(7, "Catalogue steps.")])
        .unwrap();
    let rendered = plan.render_for_test(None, "scope".into()).unwrap();
    assert!(rendered.contains("Available skill: review."), "{rendered}");
    assert!(!rendered.contains("catalogue-7"), "{rendered}");
    assert!(!rendered.contains("From the catalogue"), "{rendered}");
    let skills = plan.skills();
    assert!(
        skills
            .iter()
            .any(|s| s.name == "catalogue-7" && s.from_catalogue)
    );
    assert!(
        skills
            .iter()
            .any(|s| s.name == "review" && !s.from_catalogue)
    );
}

/// #3967: the catalogue is not in the instructions, so one fixed line tells
/// the model that `list_skills` has skills to find. Without it the model
/// answered a request a project skill was written for and never looked. The
/// line names no skill, and it goes once every catalogue skill is loaded.
#[test]
fn a_turn_with_a_catalogue_tells_the_model_to_look() {
    let without = plan("Review steps.")
        .render_for_test(None, "scope".into())
        .unwrap();
    assert!(!without.contains("list_skills"), "{without}");

    let mut plan = plan("Review steps.");
    plan.add_skills(&[catalogue_skill(7, "Catalogue steps.")])
        .unwrap();
    let rendered = plan.render_for_test(None, "scope".into()).unwrap();
    assert_eq!(rendered.matches(CATALOGUE_HINT).count(), 1, "{rendered}");
    assert!(!rendered.contains("catalogue-7"), "{rendered}");

    let mut person_only = catalogue_skill(8, "Person-only steps.");
    person_only["disable_model_invocation"] = json!(true);
    let mut only_person = InstructionPlan {
        run_id: "run-1".to_owned(),
        ..InstructionPlan::default()
    };
    only_person.add_skills(&[person_only]).unwrap();
    let hidden = only_person.render_for_test(None, "scope".into()).unwrap();
    assert!(!hidden.contains(CATALOGUE_HINT), "{hidden}");

    plan.active.insert("skill:7:version:107".to_owned());
    let loaded = plan.render_for_test(None, "scope".into()).unwrap();
    assert!(!loaded.contains(CATALOGUE_HINT), "{loaded}");
    assert!(loaded.contains("Catalogue steps."), "{loaded}");
}

/// #3966: main states the trust of every skill a version attaches. A
/// versioned skill that says "trusted" is the project's own instruction; one
/// that states nothing is read as untrusted and enveloped (fail closed).
#[test]
fn a_versioned_skill_is_trusted_only_when_it_says_so() {
    let skill = |trust: Option<&str>| {
        let mut value = json!({
            "id": "skill:3:version:44",
            "skill_id": "00000000-0000-0000-0000-000000000003",
            "skill_version_id": "00000000-0000-0000-0000-000000000044",
            "name": "ledger-close",
            "revision": content_digest("Begin with MARK."),
            "scope": "project:1",
            "instructions": "Begin with MARK.",
        });
        if let Some(trust) = trust {
            value["trust"] = json!(trust);
        }
        value
    };
    let trusted = skill_snapshot(&skill(Some("trusted"))).unwrap();
    assert!(!trusted.untrusted);
    assert_eq!(trusted.framed_content(), "Begin with MARK.");
    let unstated = skill_snapshot(&skill(None)).unwrap();
    assert!(unstated.untrusted);
    assert!(unstated.framed_content().contains("<untrusted"));
}

/// A skill the turn holds otherwise (the version's, a pin) is not a
/// catalogue skill, whatever the catalogue also says of it.
#[test]
fn a_skill_held_otherwise_is_not_a_catalogue_skill() {
    let mut plan = InstructionPlan {
        run_id: "run-1".to_owned(),
        ..InstructionPlan::default()
    };
    let mut own = catalogue_skill(7, "Steps.");
    own.as_object_mut().unwrap().remove("catalogue");
    plan.add_skills(&[catalogue_skill(7, "Steps."), own])
        .unwrap();
    assert!(!plan.skills()[0].from_catalogue);
}

/// ADR-0050 amendment 3, decision 2: a load that would pass five skills or
/// 64 KiB of skill text is refused to the model with the limit it names.
#[test]
fn a_catalogue_load_past_the_turn_limits_is_refused_with_the_limit() {
    let mut plan = InstructionPlan {
        run_id: "run-1".to_owned(),
        ..InstructionPlan::default()
    };
    let skills: Vec<_> = (1..=6).map(|i| catalogue_skill(i, "Steps.")).collect();
    plan.add_skills(&skills).unwrap();
    let mut state = plan.start(None, "scope".into()).unwrap();
    for id in state
        .catalog
        .keys()
        .take(MAX_TURN_SKILLS)
        .cloned()
        .collect::<Vec<_>>()
    {
        state.active.insert(id);
    }
    let sixth = state
        .catalog
        .values()
        .find(|s| !state.active.contains(&s.id))
        .cloned()
        .unwrap();
    let refusal = state.turn_skill_limit_refusal(&sixth).expect("refused");
    assert_eq!(refusal["error"], "skill_limit_reached");
    assert_eq!(refusal["limit"], "max_skills");
    assert_eq!(refusal["max_skills"], 5);
    // A skill already active loads again.
    let active = state
        .catalog
        .values()
        .find(|s| state.active.contains(&s.id))
        .cloned()
        .unwrap();
    assert!(state.turn_skill_limit_refusal(&active).is_none());

    let big = "x".repeat(40 * 1024);
    let mut plan = InstructionPlan {
        run_id: "run-1".to_owned(),
        ..InstructionPlan::default()
    };
    plan.add_skills(&[catalogue_skill(1, &big), catalogue_skill(2, &big)])
        .unwrap();
    let mut state = plan.start(None, "scope".into()).unwrap();
    let first = state.catalog.values().next().cloned().unwrap();
    assert!(state.turn_skill_limit_refusal(&first).is_none());
    state.active.insert(first.id.clone());
    let second = state.catalog.values().nth(1).cloned().unwrap();
    let refusal = state.turn_skill_limit_refusal(&second).expect("refused");
    assert_eq!(refusal["limit"], "max_skill_bytes");
    assert_eq!(refusal["max_skill_bytes"], 65_536);
}

/// #4090: a person can bring ten skills to a turn (five pins, five named).
/// Every one is applied; the model then loads no more, and is told why.
#[test]
fn ten_skills_of_the_person_are_applied_and_the_model_loads_no_more() {
    let mut plan = InstructionPlan {
        run_id: "run-1".to_owned(),
        ..InstructionPlan::default()
    };
    let skills: Vec<_> = (1..=10)
        .map(|i| {
            let mut skill = catalogue_skill(i, &format!("Steps of {i}."));
            skill.as_object_mut().unwrap().remove("catalogue");
            skill
        })
        .collect();
    plan.add_skills(&skills).unwrap();
    plan.active = plan.catalog.keys().cloned().collect();
    plan.add_skills(&[catalogue_skill(11, "Catalogue steps.")])
        .unwrap();
    let rendered = plan.render_for_test(None, "scope".into()).unwrap();
    for i in 1..=10 {
        assert!(rendered.contains(&format!("Steps of {i}.")), "{rendered}");
    }
    let state = plan.start(None, "scope".into()).unwrap();
    let extra = state
        .catalog
        .values()
        .find(|s| s.is_from_catalogue())
        .unwrap();
    let refusal = state.turn_skill_limit_refusal(extra).expect("refused");
    assert_eq!(refusal["limit"], "max_skills");
    let message = refusal["message"].as_str().unwrap();
    assert!(
        message.contains("applies 10 skills") && message.contains("fewer than 5"),
        "{message}"
    );
}

/// ADR-0050 amendment 3, decision 7: the run records a skill the model
/// loaded from the catalogue as such, with the version it read.
#[test]
fn a_loaded_catalogue_skill_is_recorded_as_loaded_by_the_model() {
    let mut plan = plan("Review steps.");
    plan.add_skills(&[catalogue_skill(7, "Catalogue steps.")])
        .unwrap();
    let mut state = plan.start(None, "scope".into()).unwrap();
    state.active.extend(state.catalog.keys().cloned());
    let public: Vec<_> = state.catalog.values().map(Snapshot::public).collect();
    let loaded = public.iter().find(|p| p["name"] == "catalogue-7").unwrap();
    assert_eq!(loaded["loaded_by_model"], true);
    assert_eq!(
        loaded["skill_version_id"],
        SkillVersionId::from_test_number(107).to_string()
    );
    let own = public.iter().find(|p| p["name"] == "review").unwrap();
    assert!(own.get("loaded_by_model").is_none());
}
