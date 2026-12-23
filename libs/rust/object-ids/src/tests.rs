use std::collections::{BTreeSet, HashSet};

use crate::{
    AgentTeamId, ApplicationId, ApplicationVersionId, ConversationId, ProjectId, SkillId,
    SkillVersionId, ToolkitId,
};

#[test]
fn the_zero_value_is_no_object_and_is_not_valid() {
    let id = ProjectId::default();
    assert!(id.is_zero());
    assert!(!id.is_valid());
    assert_eq!(id.as_i64(), 0);
    assert_eq!(id, ProjectId::from_i64(0));
}

#[test]
fn a_positive_number_is_valid_and_a_negative_one_is_not() {
    assert!(ApplicationId::from_i64(1).is_valid());
    assert!(!ApplicationId::from_i64(1).is_zero());
    assert!(!ApplicationId::from_i64(-5).is_valid());
    assert!(!ApplicationId::from_i64(-5).is_zero());
    assert!(ApplicationId::from_i64(i64::MAX).is_valid());
}

#[test]
fn the_number_goes_in_and_comes_out_unchanged() {
    for n in [i64::MIN, -1, 0, 1, 7, i64::MAX] {
        assert_eq!(ToolkitId::from_i64(n).as_i64(), n);
        assert_eq!(SkillId::from_i64(n).as_i64(), n);
        assert_eq!(SkillVersionId::from_i64(n).as_i64(), n);
        assert_eq!(AgentTeamId::from_i64(n).as_i64(), n);
        assert_eq!(ConversationId::from_i64(n).as_i64(), n);
        assert_eq!(ApplicationVersionId::from_i64(n).as_i64(), n);
    }
}

#[test]
fn text_is_read_as_an_i64_is() {
    for text in [
        "7",
        "+7",
        "007",
        "-5",
        "0",
        "9223372036854775807",
        "-9223372036854775808",
    ] {
        assert_eq!(
            text.parse::<ProjectId>().map(ProjectId::as_i64),
            text.parse::<i64>(),
            "{text}"
        );
    }
    assert_eq!("007".parse::<ProjectId>().unwrap().as_i64(), 7);
    assert_eq!("-5".parse::<ProjectId>().unwrap().as_i64(), -5);
    assert!(!"0".parse::<ProjectId>().unwrap().is_valid());
}

#[test]
fn text_an_i64_refuses_is_refused_with_the_same_error() {
    for text in [
        "",
        " 7",
        "7 ",
        "0x7",
        "1_000",
        "7.0",
        "1e3",
        "abc",
        "-",
        "+",
        "9223372036854775808",
        "-9223372036854775809",
        "a1b2c3d4-0000-4000-8000-000000000000",
    ] {
        let ours = text.parse::<ProjectId>().unwrap_err();
        let theirs = text.parse::<i64>().unwrap_err();
        assert_eq!(ours, theirs, "{text:?}");
    }
}

#[test]
fn the_32_bit_reading_refuses_what_an_i32_refuses() {
    assert_eq!(
        ProjectId::parse_i32("2147483647").unwrap().as_i64(),
        2_147_483_647
    );
    assert_eq!(
        ProjectId::parse_i32("-2147483648").unwrap().as_i64(),
        -2_147_483_648
    );
    for text in ["2147483648", "-2147483649", "", " 1", "0x1"] {
        assert_eq!(
            ProjectId::parse_i32(text).unwrap_err(),
            text.parse::<i32>().unwrap_err(),
            "{text:?}"
        );
    }
    assert!("2147483648".parse::<ProjectId>().is_ok());
}

#[test]
fn display_and_debug_print_the_number() {
    let id = ConversationId::from_i64(42);
    assert_eq!(id.to_string(), "42");
    assert_eq!(format!("{id}"), "42");
    assert_eq!(format!("{id:?}"), "42");
    assert_eq!(format!("{id:>5}"), "   42");
    assert_eq!(format!("{:?}", Some(id)), "Some(42)");
    assert_eq!(ConversationId::from_i64(-3).to_string(), "-3");
    assert_eq!(ConversationId::default().to_string(), "0");
}

#[test]
fn json_is_a_number() {
    assert_eq!(serde_json::to_string(&ProjectId::from_i64(7)).unwrap(), "7");
    assert_eq!(
        serde_json::to_string(&ProjectId::from_i64(-7)).unwrap(),
        "-7"
    );
    assert_eq!(serde_json::from_str::<ProjectId>("7").unwrap().as_i64(), 7);
    assert_eq!(
        serde_json::from_str::<ProjectId>("0").unwrap(),
        ProjectId::default()
    );
    assert_eq!(
        serde_json::to_string(&Some(SkillId::from_i64(3))).unwrap(),
        "3"
    );
    assert_eq!(
        serde_json::to_string(&[ToolkitId::from_i64(1), ToolkitId::from_i64(2)]).unwrap(),
        "[1,2]"
    );
}

#[test]
fn json_refuses_what_an_i64_refuses() {
    for text in [
        "\"7\"",
        "7.5",
        "1e3",
        "null",
        "true",
        "[7]",
        "{}",
        "9223372036854775808",
    ] {
        assert_eq!(
            serde_json::from_str::<ProjectId>(text).is_err(),
            serde_json::from_str::<i64>(text).is_err(),
            "{text}"
        );
        assert!(serde_json::from_str::<ProjectId>(text).is_err(), "{text}");
    }
}

#[test]
fn json_in_a_struct_reads_and_writes_the_same_bytes_as_an_i64() {
    #[derive(serde::Serialize, serde::Deserialize, PartialEq, Debug)]
    struct Typed {
        project_id: ProjectId,
        version_id: Option<ApplicationVersionId>,
    }
    #[derive(serde::Serialize, serde::Deserialize, PartialEq, Debug)]
    struct Plain {
        project_id: i64,
        version_id: Option<i64>,
    }
    let typed = Typed {
        project_id: ProjectId::from_i64(9),
        version_id: Some(ApplicationVersionId::from_i64(4)),
    };
    let plain = Plain {
        project_id: 9,
        version_id: Some(4),
    };
    assert_eq!(
        serde_json::to_string(&typed).unwrap(),
        serde_json::to_string(&plain).unwrap()
    );
    let text = r#"{"project_id":9,"version_id":null}"#;
    assert_eq!(
        serde_json::from_str::<Typed>(text).unwrap(),
        Typed {
            project_id: ProjectId::from_i64(9),
            version_id: None
        }
    );
}

#[test]
fn ids_order_hash_and_copy_as_numbers() {
    let mut ids = vec![
        SkillId::from_i64(10),
        SkillId::from_i64(-1),
        SkillId::from_i64(2),
        SkillId::default(),
    ];
    ids.sort();
    assert_eq!(
        ids.iter().copied().map(SkillId::as_i64).collect::<Vec<_>>(),
        [-1, 0, 2, 10]
    );
    assert!(SkillId::from_i64(1) < SkillId::from_i64(2));
    assert_eq!(
        SkillId::from_i64(2).cmp(&SkillId::from_i64(2)),
        std::cmp::Ordering::Equal
    );

    let set: HashSet<SkillId> = [1, 2, 2, 3].into_iter().map(SkillId::from_i64).collect();
    assert_eq!(set.len(), 3);
    let ordered: BTreeSet<SkillId> = [3, 1, 2].into_iter().map(SkillId::from_i64).collect();
    assert_eq!(ordered.first(), Some(&SkillId::from_i64(1)));

    let one = AgentTeamId::from_i64(1);
    let copy = one;
    assert_eq!(one, copy);
}

#[test]
fn from_i64_and_as_i64_work_in_a_const() {
    const ROOT: ApplicationId = ApplicationId::from_i64(175);
    const NUMBER: i64 = ROOT.as_i64();
    assert_eq!(NUMBER, 175);
}
