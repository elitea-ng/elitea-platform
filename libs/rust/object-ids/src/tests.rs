use std::collections::{BTreeSet, HashSet};
use std::str::FromStr;

use serde::Deserialize;
use serde_json::json;

use crate::{
    AgentTeamId, ApplicationId, ApplicationVersionId, BucketId, ConfigurationId, ConversationId,
    DelegationGrantId, FolderId, IdError, ListingId, MemoryId, MessageId, NotificationId,
    ParticipantId, ProjectId, ReleaseId, RoleId, SkillId, SkillVersionId, ToolkitId, UserId,
    lenient,
};

const A: &str = "254d24d7-d582-43db-8eba-218657890e39";
const NIL: &str = "00000000-0000-0000-0000-000000000000";

#[test]
fn a_canonical_guid_reads_and_writes_the_same_text() {
    let id: ProjectId = A.parse().unwrap();
    assert_eq!(id.to_string(), A);
    assert_eq!(format!("{id}"), A);
    assert_eq!(format!("{id:?}"), A);
    assert_eq!(format!("{:?}", Some(id)), format!("Some({A})"));
    assert!(id.is_valid());
    assert!(!id.is_zero());
}

#[test]
fn every_type_reads_the_same_text() {
    assert_eq!(A.parse::<ConversationId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<ApplicationId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<ApplicationVersionId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<ToolkitId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<SkillId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<SkillVersionId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<AgentTeamId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<UserId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<RoleId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<MessageId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<ParticipantId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<ConfigurationId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<ReleaseId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<ListingId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<BucketId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<NotificationId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<FolderId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<MemoryId>().unwrap().to_string(), A);
    assert_eq!(A.parse::<DelegationGrantId>().unwrap().to_string(), A);
}

#[test]
fn from_str_takes_canonical_lower_case_only() {
    for text in [
        A.to_uppercase(),
        A.replace('-', ""),
        format!("{{{A}}}"),
        format!("urn:uuid:{A}"),
        format!(" {A}"),
        format!("{A} "),
        format!("{A}\n"),
        "42".to_owned(),
        "-5".to_owned(),
        String::new(),
        "a1b2c3d4".to_owned(),
    ] {
        assert_eq!(text.parse::<ProjectId>(), Err(IdError), "{text:?}");
    }
    // One upper-case letter is enough to refuse.
    assert!(
        "254D24d7-d582-43db-8eba-218657890e39"
            .parse::<ProjectId>()
            .is_err()
    );
}

#[test]
fn the_nil_guid_parses_but_is_not_valid() {
    let id = ProjectId::from_str(NIL).unwrap();
    assert!(id.is_zero());
    assert!(!id.is_valid());
    assert_eq!(id, ProjectId::default());
    assert_eq!(id.to_string(), NIL);
}

#[test]
fn the_error_prints_and_is_an_error() {
    let err: Box<dyn std::error::Error> = Box::new(IdError);
    assert_eq!(err.to_string(), "not a canonical GUID");
}

#[test]
fn json_is_a_string() {
    let id: ProjectId = A.parse().unwrap();
    assert_eq!(serde_json::to_value(id).unwrap(), json!(A));
    assert_eq!(serde_json::from_value::<ProjectId>(json!(A)).unwrap(), id);
    assert_eq!(
        serde_json::to_string(&Some(id)).unwrap(),
        format!("\"{A}\"")
    );
    assert_eq!(
        serde_json::to_string(&[id, id]).unwrap(),
        format!("[\"{A}\",\"{A}\"]")
    );
}

#[test]
fn json_refuses_numbers_and_anything_not_canonical() {
    for value in [
        json!(7),
        json!(0),
        json!(7.5),
        json!(null),
        json!(true),
        json!([A]),
        json!({}),
        json!(""),
        json!("42"),
        json!(A.to_uppercase()),
        json!(A.replace('-', "")),
        json!(NIL),
    ] {
        assert!(
            serde_json::from_value::<ProjectId>(value.clone()).is_err(),
            "{value}"
        );
    }
}

#[test]
fn json_in_a_struct_reads_and_writes_text() {
    #[derive(serde::Serialize, Deserialize, PartialEq, Debug)]
    struct Typed {
        project_id: ProjectId,
        version_id: Option<ApplicationVersionId>,
    }
    let typed = Typed {
        project_id: ProjectId::from_test_number(9),
        version_id: Some(ApplicationVersionId::from_test_number(4)),
    };
    let text = serde_json::to_string(&typed).unwrap();
    assert_eq!(
        text,
        r#"{"project_id":"00000000-0000-0000-0000-000000000009","version_id":"00000000-0000-0000-0000-000000000004"}"#
    );
    assert_eq!(serde_json::from_str::<Typed>(&text).unwrap(), typed);
    let none = r#"{"project_id":"00000000-0000-0000-0000-000000000009","version_id":null}"#;
    assert_eq!(
        serde_json::from_str::<Typed>(none).unwrap().version_id,
        None
    );
    assert!(serde_json::from_str::<Typed>(r#"{"project_id":9,"version_id":null}"#).is_err());
}

#[test]
fn lenient_reading_lowers_the_case_and_drops_the_rest() {
    let id = ProjectId::parse_lenient(&A.to_uppercase()).unwrap();
    assert_eq!(id.to_string(), A);
    assert_eq!(ProjectId::parse_lenient(A), Some(id));
    let no_dashes = A.replace('-', "");
    for text in ["", "42", "-1", NIL, " ", "not a guid", no_dashes.as_str()] {
        assert_eq!(ProjectId::parse_lenient(text), None, "{text:?}");
    }
}

#[test]
fn from_value_and_from_field_take_only_text_that_holds_a_guid() {
    let id: SkillId = A.parse().unwrap();
    assert_eq!(SkillId::from_value(&json!(A)), Some(id));
    assert_eq!(SkillId::from_value(&json!(A.to_uppercase())), Some(id));
    for value in [json!(42), json!("42"), json!(null), json!(NIL), json!([A])] {
        assert_eq!(SkillId::from_value(&value), None, "{value}");
    }
    let body = json!({"skill_id": A, "old": 7, "nil": NIL});
    assert_eq!(SkillId::from_field(&body, "skill_id"), Some(id));
    assert_eq!(SkillId::from_field(&body, "old"), None);
    assert_eq!(SkillId::from_field(&body, "nil"), None);
    assert_eq!(SkillId::from_field(&body, "missing"), None);
    assert_eq!(SkillId::from_field(&json!(7), "skill_id"), None);
}

#[test]
fn the_lenient_serde_helper_drops_old_values_and_never_fails() {
    #[derive(Deserialize)]
    struct Saved {
        #[serde(default, deserialize_with = "lenient")]
        project_id: Option<ProjectId>,
    }
    let id: ProjectId = A.parse().unwrap();
    for (body, want) in [
        (json!({"project_id": 7}), None),
        (json!({"project_id": "7"}), None),
        (json!({"project_id": null}), None),
        (json!({"project_id": NIL}), None),
        (json!({}), None),
        (json!({"project_id": A}), Some(id)),
        (json!({"project_id": A.to_uppercase()}), Some(id)),
    ] {
        let saved: Saved = serde_json::from_value(body.clone()).unwrap();
        assert_eq!(saved.project_id, want, "{body}");
    }
}

#[test]
fn ids_order_hash_and_copy() {
    let mut ids = [
        SkillId::from_test_number(10),
        SkillId::from_test_number(2),
        SkillId::default(),
        SkillId::from_test_number(1),
    ];
    ids.sort();
    assert_eq!(
        ids.map(|id| id.to_string()),
        [
            "00000000-0000-0000-0000-000000000000",
            "00000000-0000-0000-0000-000000000001",
            "00000000-0000-0000-0000-000000000002",
            "00000000-0000-0000-0000-000000000010",
        ]
    );
    // The order is that of the bytes of the GUID.
    assert!(SkillId::from_test_number(2) < SkillId::from_test_number(10));
    let set: HashSet<SkillId> = [1, 2, 2, 3]
        .into_iter()
        .map(SkillId::from_test_number)
        .collect();
    assert_eq!(set.len(), 3);
    let ordered: BTreeSet<SkillId> = [3, 1, 2]
        .into_iter()
        .map(SkillId::from_test_number)
        .collect();
    assert_eq!(ordered.first(), Some(&SkillId::from_test_number(1)));
    let one = AgentTeamId::from_test_number(1);
    let copy = one;
    assert_eq!(one, copy);
}

#[test]
fn a_test_number_reads_like_its_digits_and_works_in_a_const() {
    const ROOT: ApplicationId = ApplicationId::from_test_number(175);
    assert_eq!(ROOT.to_string(), "00000000-0000-0000-0000-000000000175");
    assert_eq!(
        ProjectId::from_test_number(1).to_string(),
        "00000000-0000-0000-0000-000000000001"
    );
    assert!(ProjectId::from_test_number(0).is_zero());
    assert_eq!(ROOT.to_string().parse::<ApplicationId>(), Ok(ROOT));
}

#[test]
fn the_uuid_goes_in_and_comes_out_unchanged() {
    let id: ConversationId = A.parse().unwrap();
    assert_eq!(ConversationId::from_uuid(id.as_uuid()), id);
    assert_eq!(id.as_uuid().to_string(), A);
}

#[test]
fn the_ids_of_the_second_set_are_distinct_types_with_the_same_rules() {
    let user = UserId::from_test_number(42);
    assert_eq!(user.to_string(), "00000000-0000-0000-0000-000000000042");
    assert!(user.is_valid());
    assert!(UserId::from_test_number(0).is_zero());
    assert!(!NIL.parse::<MessageId>().unwrap().is_valid());
    assert_eq!("7".parse::<BucketId>(), Err(IdError));
    assert!(RoleId::from_test_number(2) < RoleId::from_test_number(10));
    let listing = ListingId::from_test_number(5);
    assert_eq!(listing.to_string().parse::<ListingId>(), Ok(listing));
    assert_eq!(
        json!(NotificationId::from_test_number(3)),
        json!("00000000-0000-0000-0000-000000000003")
    );
    assert!(ParticipantId::from_test_number(1).is_valid());
    assert!(ConfigurationId::from_test_number(1).is_valid());
    assert!(ReleaseId::from_test_number(1).is_valid());
    assert!(FolderId::from_test_number(1).is_valid());
    assert!(MemoryId::from_test_number(1).is_valid());
}
