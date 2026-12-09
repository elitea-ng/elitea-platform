# Worker: an output contract violation raises a security signal (#2371, ADR-0058 E3.3)

**What changes.** When an agent's or a pipeline node's answer fails its
output contract a second time (or a node's joined answer is not valid), the
worker now raises one `content.output_contract_violation` (disposition
`rejected`, severity `low`) with the contract type (`contract:json_schema`,
`contract:regex` or `contract:format`) and the scope (`scope:agent` or
`scope:pipeline_node`). It never carries the answer, the schema or the
pattern. The first failure (the retry) raises none. The run still ends with
`OUTPUT_CONTRACT_VIOLATION` as before.

**Who is affected.** Operators who read the signal ledger or the audit
export. No migration, no setting.

**What to do.** Roll out elitea-main before the workers. Nothing else.
