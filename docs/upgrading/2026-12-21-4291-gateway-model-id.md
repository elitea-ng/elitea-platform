# API: gateway model id in the model catalogue, and more operations in the client contract (client contract 1.142, #4291, #4299)

**What changes.**

- `GET /api/v2/configurations/models/{project_id}` with `section=llm` returns the
  optional field `gateway_model_id`: the `id` that `GET /llm/v1/models` lists for
  the model. It is absent when the gateway serves another model, or none, for that
  id, for example when a model of the project has the id of a platform model.
- 27 existing operations join the `client` subset of the contract: interrupts,
  external waits, the MCP authorization challenge, the runs of a conversation,
  artifacts and transfer grants, and skills. They keep their routes and their
  permissions.
- Discovery serves `client_contract` 1.142.

**Who is affected.** Clients that join the catalogue with the gateway's model
list. The change is additive. The released desktop and mobile apps accept each
1.x contract and need no update.

**What to do.** Nothing. There is no migration, no permission and no setting. A
client that joins the two lists on `name` can join them on `gateway_model_id`.
