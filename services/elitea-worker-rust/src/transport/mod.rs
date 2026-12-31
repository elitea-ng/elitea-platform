pub(crate) mod anthropic_facade;
#[cfg(test)]
mod anthropic_facade_tests;
pub(crate) mod artifact_objects;
pub mod command_bus;
pub mod control_grpc;
pub(crate) mod credential_redeemer;
#[cfg(test)]
mod credential_redeemer_tests;
#[cfg(test)]
mod deferral_seam_tests;
pub(crate) mod embeddings_facade;
pub(crate) mod extractor_client;
pub(crate) mod gateway_call;
pub(crate) mod images_facade;
#[cfg(test)]
mod images_host_tests;
pub mod input_content;
#[cfg(test)]
mod input_content_tests;
pub(crate) mod keepalive;
pub(crate) mod metering;
pub(crate) mod model_facade;
pub(crate) mod model_text;
pub(crate) mod multipart;
pub mod nats_jetstream;
pub(crate) mod office_host;
#[cfg(test)]
pub(crate) mod office_host_tests;
pub(crate) mod openai_compatible_facade;
#[cfg(test)]
mod openai_compatible_facade_tests;
pub mod output_grpc;
mod output_session;
pub(crate) mod platform_client;
pub(crate) mod platform_writer;
pub(crate) mod runtime_context;
#[cfg(test)]
mod runtime_context_tests;
#[cfg(test)]
mod runtime_context_workspace_tests;
#[cfg(test)]
mod step_limit_answer_tests;
mod summary_model;
#[cfg(test)]
mod summary_selection_tests;
mod text_call;
mod tool_argument_types;
#[cfg(test)]
mod tool_deferral_facade_tests;
mod tool_envelope;
mod tool_images;
pub(crate) mod tool_surface;
#[cfg(test)]
pub(crate) mod tool_surface_testkit;

pub use control_grpc::{
    ControlGrpcClient, ControlGrpcConfig, ControlGrpcError, ControlRpc, TonicControlRpc,
};
pub use input_content::{
    InputContentClient, InputContentError, InputContentTransportError, MaterializedInput,
};
pub use output_grpc::{
    DurablyAckedProgress, DurablyAckedTerminal, OutputGrpcConfig, OutputGrpcError,
    OutputGrpcSession, PreparedOutputSpool,
};
pub use output_session::OutputSessionError as OutputProtocolError;
