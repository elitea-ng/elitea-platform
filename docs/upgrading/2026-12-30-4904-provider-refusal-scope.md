# Provider refusals carry the scope "provider"

Applies to: operators of the LLM gateway and anyone who reads `error.scope`.

## What changes

A 402 that the model provider answered (its own quota or billing) now carries `error.scope: "provider"`. The type and the code stay as they were. The provider's text is not forwarded. The scopes `project` and `member` are unchanged. The Rust workers read an unknown scope as unscoped, as before, so a client that shows "View project usage" for an unscoped refusal still does so until its own change follows.

## What to do

Nothing is required. A script that reads `error.scope` should accept the new value.
