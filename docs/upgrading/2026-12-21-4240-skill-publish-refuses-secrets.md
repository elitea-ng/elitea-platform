# A secret in a skill's instructions now blocks publishing

Issues: #4240 (agent side: #3534), #4232.

What changed: publishing a skill (`/publish_skill_validate` and the publish call) treats a value that looks like a secret or an API key in the skill's name, description or instructions as a critical issue, as publishing an agent already did. The validation result is `FAIL` (status 422 from validate; 400 `validation_token_invalid` with the `validation_result` from publish) and no validation token is issued. Before, it was a warning and the skill could be published. The finding names the field (`name`, `description` or `instructions`) and never repeats the value. No endpoint, contract field or error code was added.

Who is affected: authors and API clients that publish skills to the Catalog. A draft whose name, description or instructions carry a key cannot be published until the key is removed. Skills already in the Catalog are not changed. An administrator's in-place publish in the public project is not validated, as before.

A validation token issued before this release no longer publishes a skill that carries a secret: the publish call checks again.

Also in this release: an Agent Evaluation case whose run the gateway's refusal ended now reads "the case was stopped by the input guardrail; the agent was not run" (or names the stage and keeps the failure text when the agent had already run steps), and the block is counted as a guardrail event in the case and the run (`evidence.guardrail`, `evidence.guardrail_stopped`). This happens only when the gateway's verdict is already recorded when the case settles. The gateway writes verdicts about a second after the request, so a block that settles first still reads as a rejected model request with no block counted. A follow-up change carries the refusal in the runtime error code so that it no longer depends on that write.

What to do: remove the secret from the skill (use a credential or the vault) and publish again. Rotate a key that was already published.
