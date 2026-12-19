# Models: the protocol follows the provider, not the model name (#4114)

**What changed.** The runtime calls a language model over OpenAI chat
completions or over the native Anthropic Messages API. Before, it took the
Anthropic path for every model whose name contained `claude` or `anthropic`,
unless the model row carried `openai_compatible: true`, and that flag
defaulted to `false`. A Claude-named model served by an OpenAI-compatible
server (for example `global.anthropic.claude-haiku-5-5` on a vLLM credential)
was therefore sent as an Anthropic Messages request. The gateway had to
translate it for the server and back, and every streamed answer was refused
as `anthropic_gateway.invalid_stream`; a nested agent on that model failed and
returned nothing to its parent.

elitea-main now reads the credential each LLM row links
(`data.ai_credentials`), the same link the LLM gateway uses to pick the
provider. A model whose credential is `open_ai`, `vllm` or `ollama` is
OpenAI-compatible whatever its name and whatever its row flag says. The model
catalogue (`GET /api/v2/configurations/models/{project}?section=llm`) reports
it with `openai_compatible: true`, and every agent, nested agent, pipeline,
summary and indexing model frozen from the catalogue carries that value to the
worker, which then uses chat completions. A model on a credential that serves
Claude natively (`anthropic`, `amazon_bedrock`, `vertex_ai`, `azure_open_ai`,
`ai_dial`) keeps the earlier rule: the Anthropic API for a Claude name, chat
completions otherwise, or chat completions when its row sets
`openai_compatible: true`. A row whose link names no credential the catalogue
can find keeps the earlier rule as well.

The catalogue read now also reads the title and type of the project's
`ai_credentials` rows (and the public project's), never a secret. If that read
fails, the catalogue is still served: the models keep their row flag (the
earlier rule) for that read, and elitea-main logs a warning.

**The failure message.** A model answer that does not parse (a malformed
Anthropic stream, a malformed OpenAI SSE stream, a response of the wrong type)
now ends the run with its own sentence under the existing
`MODEL_RESPONSE_INVALID` code (fault code `runtime.model_response_unreadable`,
retryable as before): "The model's provider answered in a format the platform
could not read; select another model, or ask an administrator to check which
provider serves this model.", followed by a blank line and
`Model: <model name>`. elitea-main admits exactly that shape (the
name: one line, at most 200 characters). A nested agent that fails this way
returns the same explanation with the model's name to its parent
(`failure.model` and `failure.message` of the tool result), instead of the generic
"incomplete or invalid response". An incomplete stream keeps the generic
sentence, and so does a model's own malformed tool call (arguments that are
not a JSON object, a repeated call id): the worker now raises that as
`model_gateway.invalid_tool_call` or `anthropic_gateway.invalid_tool_call`
instead of a stream-format code, because the model's output failed, not the
provider's format.

**A different model id in the answer is accepted.** On the native Anthropic
path the worker used to refuse a stream whose `message_start.model` differed
from the name it requested, as `anthropic_gateway.invalid_stream`. Behind the
gateway that is normal: the catalogue name maps to the provider's own id, and
providers answer with a date-suffixed or regional id. The worker now reads
such a stream as usual, records the returned id as `response_model` on the
`agent.model.request` span, and logs a `model_response_alias` line at debug
level. Streams that are actually malformed are still refused.

**Who is affected.** Projects with a Claude-named model on an OpenAI, vLLM or
Ollama credential: such a model now works. API clients that read
`openai_compatible` from the model catalogue see `true` for those models.
Clients that display a run failure see the new sentence and the model name for
an unreadable answer. No contract change.

**What to do.**
- Deploy elitea-main and the worker together. A worker of this release with
  an earlier elitea-main falls back to the generic `MODEL_RESPONSE_INVALID`
  sentence for an unreadable answer; an earlier worker with this elitea-main
  is not affected.
- Nothing else. A model you moved to another model as a workaround can be
  moved back. A Claude model served through a proxy must use an OpenAI or vLLM
  credential, not an Anthropic one: the credential decides the protocol.
