use std::collections::{BTreeMap, BTreeSet};

use super::ProtocolError;

#[cfg(test)]
mod merge_contract_tests {
    use super::{Schema, scan_message};
    use crate::protocol::elitea::runtime::v1::{
        ExecutionOutputEventTypeV1, ExecutionOutputFrameV1, ToolkitCallToolCommandV1,
        ToolkitCallToolResultV1, ToolkitExecuteReadResultV1, WorkerCodePackagesV1,
        WorkerCommandTypeV1, execution_output_frame_v1,
    };
    use prost::Message;

    #[test]
    fn toolkit_enum_and_output_numbers_preserve_main_contract() {
        assert_eq!(WorkerCommandTypeV1::ToolkitCallTool as i32, 10);
        assert_eq!(WorkerCommandTypeV1::ToolkitExecuteRead as i32, 11);
        assert_eq!(ExecutionOutputEventTypeV1::ToolkitCallToolResult as i32, 7);
        assert_eq!(
            ExecutionOutputEventTypeV1::ToolkitExecuteReadResult as i32,
            8
        );
        for (payload, expected) in [
            (
                execution_output_frame_v1::Payload::ToolkitCallTool(
                    ToolkitCallToolResultV1::default(),
                ),
                vec![0xca, 0x01, 0x00],
            ),
            (
                execution_output_frame_v1::Payload::ToolkitExecuteRead(
                    ToolkitExecuteReadResultV1::default(),
                ),
                vec![0x8a, 0x02, 0x00],
            ),
        ] {
            let frame = ExecutionOutputFrameV1 {
                payload: Some(payload),
                ..Default::default()
            };
            assert_eq!(frame.encode_to_vec(), expected);
        }
    }

    #[test]
    fn toolkit_command_fields_remain_distinct() {
        // These are distinct capabilities in one language-neutral schema.
        let call_tool = scan_message(&[0xa2, 0x02, 0x00], Schema::WorkerCommand).unwrap();
        let read = scan_message(&[0x82, 0x04, 0x00], Schema::WorkerCommand).unwrap();
        assert!(call_tool.contains(36));
        assert!(!call_tool.contains(64));
        assert!(read.contains(64));
        assert!(!read.contains(36));
    }

    #[test]
    fn the_security_context_reference_is_a_length_delimited_command_field() {
        // Field 65, wire type 2: tag 0x8a 0x04.
        let scanned = scan_message(&[0x8a, 0x04, 0x00], Schema::WorkerCommand).unwrap();
        assert!(scanned.contains(65));
        // A varint 65 is the wrong wire type.
        assert!(matches!(
            scan_message(&[0x88, 0x04, 0x00], Schema::WorkerCommand),
            Err(super::ProtocolError::InvalidInput(_))
        ));
        // Field 66 is the egress policy (#1490), 67 the delegation policy
        // (#1501), 68 the approval policy (#1498), 69 the run caps (#1498),
        // 70 the output contracts (#1500); 71 is still unknown.
        assert!(
            scan_message(&[0x92, 0x04, 0x00], Schema::WorkerCommand)
                .unwrap()
                .contains(66)
        );
        assert!(
            scan_message(&[0x9a, 0x04, 0x00], Schema::WorkerCommand)
                .unwrap()
                .contains(67)
        );
        assert!(
            scan_message(&[0xa2, 0x04, 0x00], Schema::WorkerCommand)
                .unwrap()
                .contains(68)
        );
        assert!(
            scan_message(&[0xaa, 0x04, 0x00], Schema::WorkerCommand)
                .unwrap()
                .contains(69)
        );
        assert!(
            scan_message(&[0xb2, 0x04, 0x00], Schema::WorkerCommand)
                .unwrap()
                .contains(70)
        );
        assert!(
            scan_message(&[0xba, 0x04, 0x00], Schema::WorkerCommand)
                .unwrap()
                .contains(71)
        );
        assert!(
            scan_message(&[0xc2, 0x04, 0x00], Schema::WorkerCommand)
                .unwrap()
                .contains(72)
        );
        // Field 73 is the Code package allowlist (#2969).
        assert!(
            scan_message(&[0xca, 0x04, 0x00], Schema::WorkerCommand)
                .unwrap()
                .contains(73)
        );
        // Field 74 is the run origin (ADR-0069 #4558); 75 is still unknown.
        assert!(
            scan_message(&[0xd2, 0x04, 0x00], Schema::WorkerCommand)
                .unwrap()
                .contains(74)
        );
        assert!(matches!(
            scan_message(&[0xda, 0x04, 0x00], Schema::WorkerCommand),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
        // The reference holds 1-3; an unknown nested field 4 is refused.
        assert!(
            scan_message(
                &[0x0a, 0x00, 0x12, 0x00, 0x1a, 0x00],
                Schema::SecurityContextReference
            )
            .is_ok()
        );
        assert!(matches!(
            scan_message(&[0x22, 0x00], Schema::SecurityContextReference),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
    }

    #[test]
    fn the_actor_chain_and_credential_references_are_the_repeated_context_fields() {
        let chain = scan_message(&[0x7a, 0x00, 0x7a, 0x00], Schema::SecurityContext).unwrap();
        assert_eq!(chain.repeated_field(15).len(), 2);
        // The frozen credential references (#1119), field 34.
        let references = scan_message(
            &[0x92, 0x02, 0x00, 0x92, 0x02, 0x00],
            Schema::SecurityContext,
        )
        .unwrap();
        assert_eq!(references.repeated_field(34).len(), 2);
        assert!(matches!(
            scan_message(&[0x0a, 0x00, 0x0a, 0x00], Schema::SecurityContext),
            Err(super::ProtocolError::InvalidInput(_))
        ));
        // The tenant project 35, the application 36 and its version 37 are
        // GUID text; 18-31 are reserved, so unknown to this revision.
        assert!(
            scan_message(
                &[0x9a, 0x02, 0x00, 0xa2, 0x02, 0x00, 0xaa, 0x02, 0x00],
                Schema::SecurityContext
            )
            .is_ok()
        );
        // The old numbers (tenant project 5, application 32 and version 33,
        // varints) are reserved: a context that still sends one is refused.
        for old in [
            &[0x28, 0x05][..],
            &[0x80, 0x02, 0x03][..],
            &[0x88, 0x02, 0x04][..],
        ] {
            assert!(matches!(
                scan_message(old, Schema::SecurityContext),
                Err(super::ProtocolError::IncompatibleVersion(_))
            ));
        }
        assert!(matches!(
            scan_message(&[0x92, 0x01, 0x00], Schema::SecurityContext),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
        // A frozen reference holds the toolkit's GUID text 16 and 2-5; an
        // unknown field 6 is refused, and so is the old numeric toolkit 1.
        assert!(
            scan_message(
                &[
                    0x82, 0x01, 0x00, 0x12, 0x00, 0x1a, 0x00, 0x20, 0x02, 0x2a, 0x00
                ],
                Schema::GovernedCredentialReference
            )
            .is_ok()
        );
        assert!(matches!(
            scan_message(&[0x08, 0x15], Schema::GovernedCredentialReference),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
        assert!(matches!(
            scan_message(&[0x32, 0x00], Schema::GovernedCredentialReference),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
    }

    #[test]
    fn the_delegation_policy_holds_depth_mode_and_repeated_classes() {
        // max_depth 1, mode 2 (varints), root_data_classes 3 (repeated).
        let policy = scan_message(
            &[0x08, 0x02, 0x10, 0x01, 0x1a, 0x01, b'a', 0x1a, 0x01, b'b'],
            Schema::WorkerDelegationPolicy,
        )
        .unwrap();
        assert_eq!(policy.repeated_field(3).len(), 2);
        assert!(matches!(
            scan_message(&[0x2a, 0x00], Schema::WorkerDelegationPolicy),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
    }

    #[test]
    fn the_delegation_policy_holds_the_approved_grants_the_root_and_the_switch() {
        // grants 21 (repeated, length), root_application_id 31 (GUID text)
        // and grants_enforced 23 (varint); 24 is reserved.
        let policy = scan_message(
            &[
                0xaa, 0x01, 0x02, 0x08, 0x01, 0xfa, 0x01, 0x00, 0xb8, 0x01, 0x01,
            ],
            Schema::WorkerDelegationPolicy,
        )
        .unwrap();
        assert_eq!(policy.repeated_field(21).len(), 1);
        // The old numeric root application 22 is reserved.
        assert!(matches!(
            scan_message(&[0xb0, 0x01, 0x07], Schema::WorkerDelegationPolicy),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
        assert!(matches!(
            scan_message(&[0xc0, 0x01, 0x00], Schema::WorkerDelegationPolicy),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
        // A grant: kind 3, digest 5, set 6, caller 11, callee 12 and id 13 (GUID
        // text); 7 is reserved, and so are the old numeric caller 1, callee 2
        // and id 4.
        assert!(
            scan_message(
                &[
                    0x5a, 0x00, 0x62, 0x00, 0x1a, 0x01, b'k', 0x6a, 0x00, 0x2a, 0x00, 0x32, 0x00
                ],
                Schema::WorkerDelegationGrant
            )
            .is_ok()
        );
        for old in [&[0x08, 0x01][..], &[0x10, 0x02][..], &[0x20, 0x04][..]] {
            assert!(matches!(
                scan_message(old, Schema::WorkerDelegationGrant),
                Err(super::ProtocolError::IncompatibleVersion(_))
            ));
        }
        assert!(matches!(
            scan_message(&[0x3a, 0x00], Schema::WorkerDelegationGrant),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
    }

    #[test]
    fn the_principal_bound_nests_in_the_delegation_policy() {
        // principal_bound 11 (length): bounded 1, toolkits 2 (repeated),
        // credentials_bounded 3, credential ids 4 and data classes 5.
        let policy = scan_message(&[0x5a, 0x00], Schema::WorkerDelegationPolicy).unwrap();
        assert!(policy.contains(11));
        let bound = scan_message(
            &[
                0x08, 0x01, 0x12, 0x00, 0x12, 0x00, 0x18, 0x01, 0x22, 0x01, b'r', 0x2a, 0x01, b'c',
            ],
            Schema::WorkerPrincipalBound,
        )
        .unwrap();
        assert_eq!(bound.repeated_field(2).len(), 2);
        assert!(matches!(
            scan_message(&[0x32, 0x00], Schema::WorkerPrincipalBound),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
        // A toolkit: all_tools 2, tool names 3, id 8 (GUID text); field 4 is
        // unknown, and so is the old numeric id 1.
        assert!(
            scan_message(
                &[0x42, 0x00, 0x10, 0x00, 0x1a, 0x01, b't'],
                Schema::WorkerPrincipalToolkit
            )
            .is_ok()
        );
        assert!(matches!(
            scan_message(&[0x08, 0x07], Schema::WorkerPrincipalToolkit),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
        assert!(matches!(
            scan_message(&[0x22, 0x00], Schema::WorkerPrincipalToolkit),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
    }

    #[test]
    fn the_approval_policy_holds_a_tier_and_repeated_categories() {
        // risk_tier 1 (string), approval_categories 2 (repeated string).
        let policy = scan_message(
            &[0x0a, 0x01, b'h', 0x12, 0x01, b'a', 0x12, 0x01, b'b'],
            Schema::WorkerApprovalPolicy,
        )
        .unwrap();
        assert_eq!(policy.repeated_field(2).len(), 2);
        assert!(matches!(
            scan_message(&[0x0a, 0x00, 0x0a, 0x00], Schema::WorkerApprovalPolicy),
            Err(super::ProtocolError::InvalidInput(_))
        ));
        assert!(matches!(
            scan_message(&[0x1a, 0x00], Schema::WorkerApprovalPolicy),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
    }

    #[test]
    fn the_output_contracts_hold_one_varint_revision() {
        assert!(
            scan_message(&[0x08, 0x01], Schema::WorkerOutputContracts)
                .unwrap()
                .contains(1)
        );
        assert!(matches!(
            scan_message(&[0x10, 0x01], Schema::WorkerOutputContracts),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
    }

    #[test]
    fn the_content_controls_hold_texts_types_a_revision_and_a_switch() {
        // Field 71 of the command is known (tag 0xba 0x04, length 0).
        assert!(
            scan_message(&[0xba, 0x04, 0x00], Schema::WorkerCommand)
                .unwrap()
                .contains(71)
        );
        // text 1, types 2 (twice), preamble 3, revision 4, switch 5.
        let controls = scan_message(
            &[
                0x0a, 0x01, b'a', 0x12, 0x01, b's', 0x12, 0x01, b'j', 0x1a, 0x01, b'p', 0x20, 0x03,
                0x28, 0x01,
            ],
            Schema::WorkerContentControls,
        )
        .unwrap();
        assert!((1..=5).all(|field| controls.contains(field)));
        assert_eq!(controls.repeated_field(2).len(), 2);
        // A varint field 1 is the wrong wire type.
        assert!(matches!(
            scan_message(&[0x08, 0x01], Schema::WorkerContentControls),
            Err(super::ProtocolError::InvalidInput(_))
        ));
        // Field 6 is reserved: unknown to this worker.
        assert!(matches!(
            scan_message(&[0x30, 0x01], Schema::WorkerContentControls),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
    }

    #[test]
    fn the_run_caps_hold_three_varints() {
        // max_tool_calls 1, max_model_turns 2, max_records_read 3 (varints).
        let caps =
            scan_message(&[0x08, 0x05, 0x10, 0x06, 0x18, 0x07], Schema::WorkerRunCaps).unwrap();
        assert!(caps.contains(1) && caps.contains(2) && caps.contains(3));
        // A length-delimited field 1 is the wrong wire type.
        assert!(matches!(
            scan_message(&[0x0a, 0x00], Schema::WorkerRunCaps),
            Err(super::ProtocolError::InvalidInput(_))
        ));
        // Field 4 is reserved: unknown to this worker.
        assert!(matches!(
            scan_message(&[0x20, 0x01], Schema::WorkerRunCaps),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
    }

    #[test]
    fn the_egress_policy_holds_a_mode_and_repeated_entries() {
        // mode 1 (varint), allow 2 and private_allow 11 (repeated string):
        // tags 0x08, 0x12 and 0x5a.
        let policy = scan_message(
            &[
                0x08, 0x02, 0x12, 0x01, b'a', 0x12, 0x01, b'b', 0x5a, 0x01, b'c',
            ],
            Schema::WorkerEgressPolicy,
        )
        .unwrap();
        assert_eq!(policy.repeated_field(2).len(), 2);
        assert_eq!(policy.repeated_field(11).len(), 1);
        // Field 3 is reserved: unknown to this worker.
        assert!(matches!(
            scan_message(&[0x1a, 0x00], Schema::WorkerEgressPolicy),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
        assert!(matches!(
            scan_message(&[0x0a, 0x00], Schema::WorkerEgressPolicy),
            Err(super::ProtocolError::InvalidInput(_))
        ));
    }

    #[test]
    fn the_run_origin_holds_one_text() {
        assert!(
            scan_message(
                &[0x0a, 0x07, b'w', b'e', b'b', b'h', b'o', b'o', b'k'],
                Schema::WorkerRunOrigin
            )
            .is_ok()
        );
        // 2 to 10 are reserved, so unknown here; a varint 1 is the wrong wire type.
        assert!(matches!(
            scan_message(&[0x12, 0x00], Schema::WorkerRunOrigin),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
        assert!(matches!(
            scan_message(&[0x08, 0x01], Schema::WorkerRunOrigin),
            Err(super::ProtocolError::InvalidInput(_))
        ));
    }

    #[test]
    fn the_code_packages_hold_a_mode_and_repeated_entries() {
        let policy = scan_message(
            &[0x08, 0x02, 0x12, 0x01, b'a', 0x12, 0x01, b'b'],
            Schema::WorkerCodePackages,
        )
        .unwrap();
        assert_eq!(policy.repeated_field(2).len(), 2);
        // Fields 11 to 13 are the mirror registries (#3490, #3491) and 14 and
        // 15 the Python mirrors (#3666); the reserved 3 to 10 and the next
        // field 16 are unknown here.
        for tag in [0x5a, 0x62, 0x6a, 0x72, 0x7a] {
            assert!(scan_message(&[tag, 0x00], Schema::WorkerCodePackages).is_ok());
        }
        for raw in [
            [0x1a, 0x00].as_slice(),
            [0x52, 0x00].as_slice(),
            [0x82, 0x01, 0x00].as_slice(),
        ] {
            assert!(matches!(
                scan_message(raw, Schema::WorkerCodePackages),
                Err(super::ProtocolError::IncompatibleVersion(_))
            ));
        }
        assert!(matches!(
            scan_message(&[0x0a, 0x00], Schema::WorkerCodePackages),
            Err(super::ProtocolError::InvalidInput(_))
        ));
    }

    #[test]
    fn the_python_mirrors_survive_the_scan_of_a_real_encoding() {
        // The fields a message sets must pass the scan that runs before the
        // decode; a field the table lacks refuses the whole command.
        let policy = WorkerCodePackagesV1 {
            pyodide_registry: "https://pyodide.mirror.example/".to_owned(),
            pypi_registry: "https://pypi.mirror.example/simple/".to_owned(),
            ..Default::default()
        };
        let raw = policy.encode_to_vec();
        let scanned = scan_message(&raw, Schema::WorkerCodePackages).unwrap();
        assert!(scanned.contains(14) && scanned.contains(15));
    }

    #[test]
    fn the_attribution_execution_id_survives_the_scan_of_a_real_encoding() {
        let command = ToolkitCallToolCommandV1 {
            toolkit_type: "mcp".to_owned(),
            attribution_execution_id: "desktop-turn".to_owned(),
            ..Default::default()
        };
        let raw = command.encode_to_vec();
        let scanned = scan_message(&raw, Schema::ToolkitCallToolCommand).unwrap();
        assert!(scanned.contains(16));
        // Fields 7 to 15 stay reserved.
        assert!(matches!(
            scan_message(&[0x3a, 0x00], Schema::ToolkitCallToolCommand),
            Err(super::ProtocolError::IncompatibleVersion(_))
        ));
    }

    #[test]
    fn mixed_toolkit_commands_are_rejected_before_decode() {
        for raw in [
            [0xa2, 0x02, 0x00, 0x82, 0x04, 0x00],
            [0x82, 0x04, 0x00, 0xa2, 0x02, 0x00],
        ] {
            assert!(matches!(
                scan_message(&raw, Schema::WorkerCommand),
                Err(super::ProtocolError::InvalidInput(_))
            ));
        }
    }
}

#[cfg(test)]
#[path = "wire_proto_tests.rs"]
mod proto_table_tests;

#[derive(Clone, Copy)]
pub(crate) enum Schema {
    SignedCommandEnvelope,
    #[cfg(feature = "sandbox-supervisor")]
    SandboxGrant,
    #[cfg(feature = "sandbox-supervisor")]
    CompiledSnapshotGrant,
    #[cfg(feature = "sandbox-supervisor")]
    OriginalCodeVisitAccess,
    #[cfg(feature = "sandbox-supervisor")]
    OriginalCodeVisitReference,
    Digest,
    WorkerCommand,
    InputBundleReference,
    AgentExecutionCommand,
    ToolkitExecuteReadCommand,
    ToolkitCallToolCommand,
    ToolkitAvailableToolsCommand,
    ConfigurationValidationCommand,
    IndexIngestCommand,
    IndexIngestInputBinding,
    ToolkitExecuteReadInput,
    NodeEvent,
    /// `WorkerCommandV1.security_context_ref` (field 65, ADR-0039 #1115).
    SecurityContextReference,
    /// `ExecutionSecurityContextV1`, the governed context Main serves.
    SecurityContext,
    CallerContext,
    ActorLink,
    /// `GovernedCredentialReferenceV1`, one frozen credential reference (#1119).
    GovernedCredentialReference,
    /// `WorkerCommandV1.egress_policy` (field 66, ADR-0044 #1490).
    WorkerEgressPolicy,
    /// `WorkerCommandV1.delegation_policy` (field 67, ADR-0044 #1501).
    WorkerDelegationPolicy,
    /// `WorkerDelegationPolicyV1.grants` (field 21, ADR-0044 A1 #2166): one
    /// approved delegation grant.
    WorkerDelegationGrant,
    /// `WorkerDelegationPolicyV1.principal_bound` (field 11, ADR-0044 A1 #2157).
    WorkerPrincipalBound,
    /// `WorkerPrincipalBoundV1.toolkits`, one toolkit the principal may use.
    WorkerPrincipalToolkit,
    /// `WorkerCommandV1.approval_policy` (field 68, ADR-0041 #1498).
    WorkerApprovalPolicy,
    /// `WorkerCommandV1.run_caps` (field 69, ADR-0041 #1498).
    WorkerRunCaps,
    /// `WorkerCommandV1.output_contracts` (field 70, ADR-0043 #1500).
    WorkerOutputContracts,
    /// `WorkerCommandV1.content_controls` (field 71, ADR-0043 #1500).
    WorkerContentControls,
    /// `WorkerCommandV1.root_budget` (field 72, Track E).
    RootBudgetEnvelope,
    /// `WorkerCommandV1.code_packages` (field 73, #2969).
    WorkerCodePackages,
    /// `WorkerCommandV1.run_origin` (field 74, ADR-0069 #4558).
    WorkerRunOrigin,
}

#[derive(Clone, Copy)]
struct FieldRule {
    wire_type: u8,
    oneof: Option<u8>,
    /// A repeated field may occur more than once; every occurrence is kept.
    repeated: bool,
}

pub(crate) struct ScannedFields<'a> {
    values: BTreeMap<u32, (u8, &'a [u8])>,
    repeated: BTreeMap<u32, Vec<&'a [u8]>>,
}

impl<'a> ScannedFields<'a> {
    pub(crate) fn length_field(
        &self,
        field_number: u32,
        description: &'static str,
    ) -> Result<&'a [u8], ProtocolError> {
        let Some((wire_type, payload)) = self.values.get(&field_number) else {
            return Err(ProtocolError::InvalidInput(description));
        };
        if *wire_type != 2 {
            return Err(ProtocolError::InvalidInput(
                "a required protobuf field has the wrong wire type",
            ));
        }
        Ok(payload)
    }

    pub(crate) fn contains(&self, field_number: u32) -> bool {
        self.values.contains_key(&field_number) || self.repeated.contains_key(&field_number)
    }

    /// Every occurrence of a repeated length-delimited field, in wire order.
    pub(crate) fn repeated_field(&self, field_number: u32) -> &[&'a [u8]] {
        self.repeated.get(&field_number).map_or(&[], Vec::as_slice)
    }
}

pub(crate) fn scan_message(raw: &[u8], schema: Schema) -> Result<ScannedFields<'_>, ProtocolError> {
    let mut position = 0;
    let mut values = BTreeMap::new();
    let mut repeated: BTreeMap<u32, Vec<&[u8]>> = BTreeMap::new();
    let mut seen_oneofs = BTreeSet::new();
    while position < raw.len() {
        let tag = read_varint(raw, &mut position)?;
        let field_number = u32::try_from(tag >> 3).map_err(|_| malformed_wire())?;
        let wire_type = u8::try_from(tag & 7).map_err(|_| malformed_wire())?;
        if field_number == 0 || matches!(wire_type, 3 | 4 | 6 | 7) {
            return Err(malformed_wire());
        }
        let payload = read_payload(raw, &mut position, wire_type)?;
        let Some(rule) = field_rule(schema, field_number) else {
            return Err(ProtocolError::IncompatibleVersion(
                "the protobuf message contains an unknown v1 field",
            ));
        };
        if wire_type != rule.wire_type {
            return Err(ProtocolError::InvalidInput(
                "a protobuf field has the wrong wire type",
            ));
        }
        if rule.repeated {
            repeated.entry(field_number).or_default().push(payload);
            continue;
        }
        if values.contains_key(&field_number) {
            return Err(ProtocolError::InvalidInput(
                "a singular protobuf field is duplicated",
            ));
        }
        if let Some(oneof) = rule.oneof
            && !seen_oneofs.insert(oneof)
        {
            return Err(ProtocolError::InvalidInput(
                "a protobuf oneof field is duplicated",
            ));
        }
        values.insert(field_number, (wire_type, payload));
    }
    Ok(ScannedFields { values, repeated })
}

fn read_payload<'a>(
    raw: &'a [u8],
    position: &mut usize,
    wire_type: u8,
) -> Result<&'a [u8], ProtocolError> {
    match wire_type {
        0 => {
            let start = *position;
            read_varint(raw, position)?;
            raw.get(start..*position).ok_or_else(truncated_wire)
        }
        1 => take(raw, position, 8),
        2 => {
            let length = read_varint(raw, position)?;
            let length = usize::try_from(length).map_err(|_| truncated_wire())?;
            take(raw, position, length)
        }
        5 => take(raw, position, 4),
        _ => Err(malformed_wire()),
    }
}

fn take<'a>(raw: &'a [u8], position: &mut usize, length: usize) -> Result<&'a [u8], ProtocolError> {
    let end = position.checked_add(length).ok_or_else(truncated_wire)?;
    let payload = raw.get(*position..end).ok_or_else(truncated_wire)?;
    *position = end;
    Ok(payload)
}

fn read_varint(raw: &[u8], position: &mut usize) -> Result<u64, ProtocolError> {
    let mut value = 0_u64;
    for index in 0..10 {
        let octet = *raw.get(*position).ok_or_else(truncated_varint)?;
        *position += 1;
        if index == 9 && octet > 1 {
            return Err(ProtocolError::InvalidInput(
                "the protobuf varint exceeds its encoded limit",
            ));
        }
        value |= u64::from(octet & 0x7f) << (index * 7);
        if octet & 0x80 == 0 {
            return Ok(value);
        }
    }
    Err(ProtocolError::InvalidInput(
        "the protobuf varint exceeds its encoded limit",
    ))
}

#[allow(
    clippy::too_many_lines,
    reason = "one table of every v1 message the command scanner admits"
)]
const fn field_rule(schema: Schema, field: u32) -> Option<FieldRule> {
    match schema {
        #[cfg(feature = "sandbox-supervisor")]
        Schema::SandboxGrant => match field {
            1 | 9..=11 | 32 => Some(varint()),
            // 35 is the project's GUID text; 3, its old number, is reserved.
            2 | 4..=8 | 33..=35 => Some(length()),
            _ => None,
        },
        #[cfg(feature = "sandbox-supervisor")]
        Schema::CompiledSnapshotGrant => match field {
            1 | 9..=11 | 34 | 41 => Some(varint()),
            // 64 is the project's GUID text; 3, its old number, is reserved.
            2 | 4..=8 | 35..=40 | 42 | 64 => Some(length()),
            _ => None,
        },
        #[cfg(feature = "sandbox-supervisor")]
        Schema::OriginalCodeVisitAccess => match field {
            1 | 2 | 5 => Some(length()),
            3 | 4 => Some(varint()),
            _ => None,
        },
        #[cfg(feature = "sandbox-supervisor")]
        Schema::OriginalCodeVisitReference => match field {
            1 | 3 => Some(length()),
            2 => Some(varint()),
            _ => None,
        },
        Schema::SignedCommandEnvelope => match field {
            1 | 3 | 4 | 5 | 6 => Some(length()),
            2 => Some(varint()),
            _ => None,
        },
        Schema::Digest => match field {
            1 => Some(varint()),
            2 => Some(length()),
            _ => None,
        },
        Schema::WorkerCommand => match field {
            // 65 is the governed security context reference (#1115), 66 the
            // public egress policy (#1490), 67 the delegation policy (#1501),
            // 68 the approval policy (#1498), 69 the run caps (#1498), 70
            // the output contracts, 71 the content controls (#1500), and 72
            // the root budget envelope (Track E), and 73 the Code-node
            // package allowlist (#2969), and 74 the run origin (#4558).
            1..=3 | 5 | 8..=14 | 16..=20 | 23..=25 | 65..=74 => Some(length()),
            4 | 6..=7 | 21..=22 => Some(varint()),
            // Preserve the complete language-neutral capability oneof.
            32..=36 | 64 => Some(FieldRule {
                wire_type: 2,
                oneof: Some(1),
                repeated: false,
            }),
            _ => None,
        },
        Schema::InputBundleReference => match field {
            1..=3 | 5 => Some(length()),
            4 => Some(varint()),
            _ => None,
        },
        Schema::AgentExecutionCommand => match field {
            1..=4 => Some(length()),
            _ => None,
        },
        Schema::ToolkitExecuteReadCommand => match field {
            1 => Some(length()),
            _ => None,
        },
        Schema::ToolkitCallToolCommand => match field {
            // 16 is the desktop turn a remote call is attributed to (#1238).
            1..=6 | 16 => Some(length()),
            _ => None,
        },
        Schema::ToolkitAvailableToolsCommand => match field {
            1..=2 | 16 => Some(length()),
            _ => None,
        },
        Schema::ConfigurationValidationCommand => match field {
            1..=8 => Some(length()),
            _ => None,
        },
        // IndexIngestCommandV1: entry ids 1-5, client correlation 6-8, the
        // embedding binding message 9, initiator 16, the expected model 17
        // and index id 19 are length-delimited; the expected dimension 18 is
        // a varint. 10-15 are reserved.
        Schema::IndexIngestCommand => match field {
            1..=9 | 16 | 17 | 19 => Some(length()),
            18 => Some(varint()),
            _ => None,
        },
        Schema::IndexIngestInputBinding => match field {
            1..=3 => Some(length()),
            _ => None,
        },
        Schema::ToolkitExecuteReadInput => match field {
            1..=7 => Some(length()),
            _ => None,
        },
        Schema::NodeEvent => match field {
            1..=13 => Some(length()),
            _ => None,
        },
        Schema::WorkerEgressPolicy => egress_policy_rule(field),
        Schema::WorkerDelegationPolicy => delegation_policy_rule(field),
        Schema::WorkerDelegationGrant => delegation_grant_rule(field),
        Schema::WorkerPrincipalBound | Schema::WorkerPrincipalToolkit => {
            principal_bound_rule(schema, field)
        }
        Schema::WorkerApprovalPolicy => approval_policy_rule(field),
        Schema::WorkerRunCaps => run_caps_rule(field),
        Schema::WorkerOutputContracts => output_contracts_rule(field),
        Schema::WorkerContentControls => content_controls_rule(field),
        Schema::RootBudgetEnvelope => root_budget_rule(field),
        Schema::WorkerCodePackages => code_packages_rule(field),
        Schema::WorkerRunOrigin => run_origin_rule(field),
        Schema::SecurityContextReference
        | Schema::SecurityContext
        | Schema::CallerContext
        | Schema::ActorLink
        | Schema::GovernedCredentialReference => security_context_rule(schema, field),
    }
}

/// `WorkerEgressPolicyV1` (#1490): the mode 1, the repeated entries 2 and
/// the repeated private permit 11 (#2950).
const fn egress_policy_rule(field: u32) -> Option<FieldRule> {
    match field {
        1 => Some(varint()),
        2 | 11 => Some(FieldRule {
            wire_type: 2,
            oneof: None,
            repeated: true,
        }),
        _ => None,
    }
}

/// `WorkerDelegationPolicyV1` (#1501): the maximum depth 1 and the mode 2
/// (varints), the repeated root data classes 3 and the principal bound 11
/// (#2157).
const fn delegation_policy_rule(field: u32) -> Option<FieldRule> {
    match field {
        1 | 2 | 23 => Some(varint()),
        3 | 21 => Some(FieldRule {
            wire_type: 2,
            oneof: None,
            repeated: true,
        }),
        // The principal bound 11 and the root application's GUID text 31 (the
        // old number 22 is reserved).
        11 | 31 => Some(length()),
        _ => None,
    }
}

/// `WorkerDelegationGrantV1` (ADR-0044 amendment 1, #2166): the edge
/// kind 3, the digest 5, the grant set 6, and the GUID texts of the caller 11,
/// the callee 12 and the grant 13. The old numbers 1, 2 and 4, and 7 to 10, are
/// reserved.
const fn delegation_grant_rule(field: u32) -> Option<FieldRule> {
    match field {
        3 | 5 | 6 | 11 | 12 | 13 => Some(length()),
        _ => None,
    }
}

/// `WorkerPrincipalBoundV1` (#2157): the varint flags 1 and 3, and the
/// repeated toolkits 2, credential reference ids 4 and data classes 5; and
/// its `WorkerPrincipalToolkitV1`: the toolkit id 1 and the all-tools flag 2
/// (varints), and the repeated tool names 3.
const fn principal_bound_rule(schema: Schema, field: u32) -> Option<FieldRule> {
    let repeated = FieldRule {
        wire_type: 2,
        oneof: None,
        repeated: true,
    };
    match (schema, field) {
        (Schema::WorkerPrincipalBound, 1 | 3) | (Schema::WorkerPrincipalToolkit, 2) => {
            Some(varint())
        }
        (Schema::WorkerPrincipalBound, 2 | 4 | 5) | (Schema::WorkerPrincipalToolkit, 3) => {
            Some(repeated)
        }
        // The toolkit's GUID text; its old number 1 is reserved.
        (Schema::WorkerPrincipalToolkit, 8) => Some(length()),
        _ => None,
    }
}

/// `WorkerApprovalPolicyV1` (#1498): the risk tier 1 and the repeated
/// approval categories 2.
const fn approval_policy_rule(field: u32) -> Option<FieldRule> {
    match field {
        1 => Some(length()),
        2 => Some(FieldRule {
            wire_type: 2,
            oneof: None,
            repeated: true,
        }),
        _ => None,
    }
}

/// `WorkerContentControlsV1` (#1500): the disclosure text 1, the repeated
/// opt-out toolkit types 2, the preamble 3, its revision 4 and the rule
/// switch 5.
const fn content_controls_rule(field: u32) -> Option<FieldRule> {
    match field {
        1 | 3 => Some(length()),
        2 => Some(FieldRule {
            wire_type: 2,
            oneof: None,
            repeated: true,
        }),
        4 | 5 => Some(varint()),
        _ => None,
    }
}

/// `WorkerRunCapsV1` (#1498): the three varint caps 1-3.
const fn run_caps_rule(field: u32) -> Option<FieldRule> {
    match field {
        1..=3 => Some(varint()),
        _ => None,
    }
}

/// `RootBudgetEnvelopeV1` (Track E): `root_execution_id` (1) is length-delimited,
/// 2..=6 are token/cost/deadline/spawn/depth integers.
const fn root_budget_rule(field: u32) -> Option<FieldRule> {
    match field {
        1 => Some(length()),
        2..=6 => Some(varint()),
        _ => None,
    }
}

/// `WorkerCodePackagesV1` (#2969): the mode 1, the repeated entries 2 and
/// the mirror registries 11 to 15 (#3490, #3491, #3666); 3 to 10 stay
/// reserved.
const fn code_packages_rule(field: u32) -> Option<FieldRule> {
    match field {
        1 => Some(varint()),
        2 => Some(FieldRule {
            wire_type: 2,
            oneof: None,
            repeated: true,
        }),
        11..=15 => Some(length()),
        _ => None,
    }
}

/// `WorkerRunOriginV1` (#4558): the origin text 1; 2 to 10 stay reserved.
const fn run_origin_rule(field: u32) -> Option<FieldRule> {
    match field {
        1 => Some(length()),
        _ => None,
    }
}

/// `WorkerOutputContractsV1` (#1500): the varint revision 1.
const fn output_contracts_rule(field: u32) -> Option<FieldRule> {
    match field {
        1 => Some(varint()),
        _ => None,
    }
}

/// The governed security context's messages (ADR-0039, #1115).
const fn security_context_rule(schema: Schema, field: u32) -> Option<FieldRule> {
    match (schema, field) {
        // content_entry_id 1, digest 2 (DigestV1), schema_revision 3.
        // ExecutionSecurityContextV1: the epochs and the issue time are
        // varints; the tenant project 35 and the application and its version
        // 36-37 are GUID text (their old numbers 5, 32 and 33 are reserved);
        // the actor chain 15 and the credential references 34 (#1119) are the
        // repeated fields. 18-31 are reserved. A governed credential
        // reference names its toolkit by GUID text, 16 (the old number 1 is
        // reserved).
        (Schema::SecurityContextReference, 1..=3)
        | (Schema::CallerContext | Schema::ActorLink, 1..=2)
        | (Schema::GovernedCredentialReference, 2 | 3 | 5 | 16)
        | (Schema::SecurityContext, 1..=4 | 6 | 7 | 9 | 11 | 13 | 14 | 17 | 35..=37) => {
            Some(length())
        }
        (Schema::SecurityContext, 8 | 10 | 12 | 16) | (Schema::GovernedCredentialReference, 4) => {
            Some(varint())
        }
        (Schema::SecurityContext, 15 | 34) => Some(FieldRule {
            wire_type: 2,
            oneof: None,
            repeated: true,
        }),
        _ => None,
    }
}

const fn length() -> FieldRule {
    FieldRule {
        wire_type: 2,
        oneof: None,
        repeated: false,
    }
}

const fn varint() -> FieldRule {
    FieldRule {
        wire_type: 0,
        oneof: None,
        repeated: false,
    }
}

const fn malformed_wire() -> ProtocolError {
    ProtocolError::InvalidInput("the protobuf wire message is malformed")
}

const fn truncated_wire() -> ProtocolError {
    ProtocolError::InvalidInput("the protobuf wire message is truncated")
}

const fn truncated_varint() -> ProtocolError {
    ProtocolError::InvalidInput("the protobuf varint is truncated")
}
