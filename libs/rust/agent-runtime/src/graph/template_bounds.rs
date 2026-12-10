//! The one bounded template environment for every user-authored template the
//! worker renders (#2967): pipeline State Modifier templates, Router
//! conditions and agent instructions.
//!
//! The engine is minijinja with no loader, so `include`, `import`, `from` and
//! `extends` find no template, and with no Python object model behind it, so
//! attribute access cannot reach a class, a module or a global. What a
//! template CAN do is make the engine work and allocate, and that is what this
//! module bounds:
//!
//! * **Fuel** (`TEMPLATE_FUEL`). minijinja 3.1 charges one unit per
//!   instruction and one unit per [`FUEL_BYTES_PER_UNIT`] bytes of data the
//!   template creates: strings and lists built by `~`, `+`, `*` and slicing,
//!   literals, captured blocks and the values filters, tests, functions and
//!   methods return. A value whose size is known before it exists (`'x' * n`,
//!   `a ~ b`, `join`, `replace`) is refused before it is allocated when the
//!   remaining fuel cannot pay for it. Fuel only goes down, so one render
//!   creates at most [`MAX_TEMPLATE_DATA_BYTES`] of data in total, whatever
//!   it then does with it (measures it with `|length`, discards it, or
//!   prints it).
//! * **Output.** The rendered text goes through a writer that refuses
//!   to grow past the site's own bound.
//!
//! Both failures are [`TemplateRenderError::ResourceLimit`], whose message
//! ([`TEMPLATE_LIMIT_EXCEEDED`]) is the same at all three sites, so an author
//! sees one rule.
//!
//! `template_bounds_tests.rs` pins the bounds with a counting allocator and
//! pins a list of template-injection constructs as an error or inert text at
//! every site, so an engine upgrade or a new feature flag that widens the
//! surface fails a test.

use std::collections::BTreeMap;
use std::io;

use minijinja::value::Value as JinjaValue;
use minijinja::{Environment, Error as JinjaError, ErrorKind, UndefinedBehavior};
use thiserror::Error;

/// The work and data budget of one render. Fuel counts instructions and,
/// since minijinja 3.1, bytes created (see the module documentation).
pub const TEMPLATE_FUEL: u64 = 250_000;

/// How many bytes of created data one unit of fuel pays for (minijinja 3.1's
/// `UNITS_PER_FUEL`; not part of its stability guarantee, so the bound tests
/// measure the effect rather than trust the constant).
pub const FUEL_BYTES_PER_UNIT: u64 = 64;

/// The most data one render can create, in bytes: about 16 MiB. A template
/// that builds a larger value fails with [`TemplateRenderError::ResourceLimit`]
/// before the value exists.
pub const MAX_TEMPLATE_DATA_BYTES: u64 = TEMPLATE_FUEL * FUEL_BYTES_PER_UNIT;

/// The one message every site reports when a template reaches a bound.
pub const TEMPLATE_LIMIT_EXCEEDED: &str = "the template exceeds its size or work limit";

/// Why a bounded render produced no text.
#[derive(Clone, Copy, Debug, Eq, PartialEq, Error)]
pub enum TemplateRenderError {
    /// The template does not parse.
    #[error("the template could not be parsed")]
    Syntax,
    /// The template reached its fuel, data or output bound.
    #[error("{TEMPLATE_LIMIT_EXCEEDED}")]
    ResourceLimit,
    /// Any other evaluation failure (an unknown filter, a type error, an
    /// invalid filter argument).
    #[error("the template could not be rendered")]
    Evaluation,
}

impl TemplateRenderError {
    /// A short, stable reason code for operator logs.
    #[must_use]
    pub const fn reason_code(self) -> &'static str {
        match self {
            Self::Syntax => "template_syntax",
            Self::ResourceLimit => "template_limit",
            Self::Evaluation => "template_evaluation",
        }
    }
}

/// The base environment every site starts from: fuel set, undefined names
/// lenient, no loader, and no `debug()` (it prints the render state and the
/// environment's configuration, which no authored template needs). Sites add
/// their own filters and formatter.
#[must_use]
pub fn bounded_environment<'source>() -> Environment<'source> {
    let mut environment = Environment::new();
    environment.set_undefined_behavior(UndefinedBehavior::Lenient);
    environment.set_fuel(Some(TEMPLATE_FUEL));
    environment.remove_global("debug");
    environment
}

/// Render `source` in `environment` into at most `max_output` bytes.
/// `context` builds the render context from the compiled template, so a site
/// can read the template's undeclared names first.
///
/// # Errors
/// [`TemplateRenderError`]: `Syntax` when the source does not parse,
/// `ResourceLimit` when fuel, a size check or the output bound stops it, and
/// `Evaluation` for every other failure.
pub fn render_bounded<C>(
    environment: &Environment<'_>,
    source: &str,
    max_output: usize,
    context: impl FnOnce(&minijinja::Template<'_, '_>) -> C,
) -> Result<String, TemplateRenderError>
where
    C: Into<JinjaValue>,
{
    let template = environment
        .template_from_str(source)
        .map_err(|_| TemplateRenderError::Syntax)?;
    let context: JinjaValue = context(&template).into();
    let mut writer = BoundedWriter::new(max_output);
    template
        .render_captured_to(context, &mut writer)
        .map_err(|error| classify(&error))?;
    String::from_utf8(writer.into_inner()).map_err(|_| TemplateRenderError::Evaluation)
}

/// Render one agent version's `instructions` with its variables: the
/// environment and context the SDK's `SandboxedEnvironment(undefined=
/// DebugUndefined)` render is ported to (`elitea-worker-rust`
/// `agents/variables.rs` documents the contract). A name nothing defines
/// prints as the literal `{{ name }}`; `current_date` is defined first, so a
/// variable of that name wins.
///
/// # Errors
/// As [`render_bounded`]; the caller keeps the original instructions.
pub fn render_agent_instructions(
    instructions: &str,
    values: &BTreeMap<String, String>,
    current_date: &str,
    max_output: usize,
) -> Result<String, TemplateRenderError> {
    let environment = bounded_environment();
    render_bounded(&environment, instructions, max_output, |template| {
        let mut context = BTreeMap::new();
        // Seeded FIRST so any name that is actually defined below replaces
        // its own placeholder. The engine's own globals (`range`, `dict`,
        // `namespace`) are defined, as they are in Jinja2, so they keep their
        // meaning and do not print as a placeholder.
        let globals = environment
            .globals()
            .map(|(name, _)| name.to_owned())
            .collect::<std::collections::BTreeSet<_>>();
        for name in template
            .undeclared_variables(false)
            .into_iter()
            .filter(|name| !globals.contains(name))
        {
            let placeholder = format!("{{{{ {name} }}}}");
            context.insert(name, placeholder);
        }
        context.insert("current_date".to_owned(), current_date.to_owned());
        for (name, value) in values {
            context.insert(name.clone(), value.clone());
        }
        context
    })
}

/// A bound reached anywhere in the render is the resource limit: fuel, a
/// size check the engine makes before it allocates, the engine's own
/// repetition caps, and this module's output writer.
pub(super) fn classify(error: &JinjaError) -> TemplateRenderError {
    match error.kind() {
        ErrorKind::OutOfFuel => TemplateRenderError::ResourceLimit,
        // Only this module's writer: the engine also reports a value that
        // failed to format as a write failure.
        ErrorKind::WriteFailure if from_bounded_writer(error) => TemplateRenderError::ResourceLimit,
        ErrorKind::InvalidOperation if is_size_refusal(error) => TemplateRenderError::ResourceLimit,
        _ => TemplateRenderError::Evaluation,
    }
}

/// The engine keeps the writer's `io::Error` as the source of its
/// `WriteFailure`; `BoundedWriter` marks its own with `OutputLimit`.
fn from_bounded_writer(error: &JinjaError) -> bool {
    std::error::Error::source(error)
        .and_then(|source| source.downcast_ref::<io::Error>())
        .and_then(io::Error::get_ref)
        .is_some_and(<dyn std::error::Error + Send + Sync>::is::<OutputLimit>)
}

/// The engine's own size refusals, by their text (the engine gives them no
/// kind of their own). `the_engine_size_refusals_keep_their_text` renders each
/// one, so an engine upgrade that rewords one fails that test.
fn is_size_refusal(error: &JinjaError) -> bool {
    error.detail().is_some_and(|detail| {
        detail.contains("repeated string is too large")
            || detail.contains("repeated sequence is too large")
            || detail.contains("range has too many elements")
            || detail.contains("outside its bound")
    })
}

/// The error `BoundedWriter` raises when a write would pass its limit.
#[derive(Debug)]
struct OutputLimit;

impl std::fmt::Display for OutputLimit {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(TEMPLATE_LIMIT_EXCEEDED)
    }
}

impl std::error::Error for OutputLimit {}

/// The output bound: a write that would grow the rendered text past
/// `limit` bytes fails, and the render stops.
pub struct BoundedWriter {
    bytes: Vec<u8>,
    limit: usize,
}

impl BoundedWriter {
    #[must_use]
    pub const fn new(limit: usize) -> Self {
        Self {
            bytes: Vec::new(),
            limit,
        }
    }

    #[must_use]
    pub fn into_inner(self) -> Vec<u8> {
        self.bytes
    }
}

impl io::Write for BoundedWriter {
    fn write(&mut self, buffer: &[u8]) -> io::Result<usize> {
        let next = self
            .bytes
            .len()
            .checked_add(buffer.len())
            .ok_or_else(|| io::Error::other(OutputLimit))?;
        if next > self.limit {
            return Err(io::Error::other(OutputLimit));
        }
        self.bytes.extend_from_slice(buffer);
        Ok(buffer.len())
    }

    fn flush(&mut self) -> io::Result<()> {
        Ok(())
    }
}
