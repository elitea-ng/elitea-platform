# One admission function for the administration gates (#3805, ADR-0064 F.1)

**What changed.** The checks that decide an administration request before its route runs are one function in the code: the token rule, the elevation restriction, the reason, the recent sign-in of a critical action, the route's permission and the classifier of a split action. The four router middleware call it. The admin MCP endpoint of ADR-0064 will call the same function, so it cannot skip a gate. `AnswerElevationRequest` now reads "does this person hold an active elevation" from one extracted function that every later admin MCP path reuses.

**No behaviour change.** Every administration route answers the same status and the same code as before, in the same order of middleware. No setting, route, response field, migration or permission changed.

**Who is affected.** Nobody. There is nothing to do on upgrade or on rollback.
