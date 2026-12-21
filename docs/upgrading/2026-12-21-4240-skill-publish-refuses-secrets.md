# A secret in a skill's instructions now blocks publishing

Issues: #4240 (agent side: #3534), #4232.

What changed: publishing a skill (`/publish_skill_validate` and the publish call) treats a value that looks like a secret or an API key in the skill's instructions as a critical issue, as publishing an agent already did. The validation result is `FAIL` (status 422 from validate; 400 `validation_token_invalid` with the `validation_result` from publish) and no validation token is issued. Before, it was a warning and the skill could be published. The finding names the field `instructions` and never repeats the value. No endpoint, contract field or error code was added.

Who is affected: authors and API clients that publish skills to the Catalog. A draft whose instructions carry a key cannot be published until the key is removed. Skills already in the Catalog are not changed. An administrator's in-place publish in the public project is not validated, as before.

Also in this release: an Agent Evaluation case that the input guardrail stopped now reads "the case was stopped by the input guardrail; the agent was not run" and is counted as a blocked guardrail event in the case and the run (`evidence.guardrail`, plus `evidence.guardrail_stopped`). A case that fails now reads the run's guardrail verdicts again for up to about two seconds before it is stored.

What to do: remove the secret from the skill's instructions (use a credential or the vault) and publish again. Rotate a key that was already published.
