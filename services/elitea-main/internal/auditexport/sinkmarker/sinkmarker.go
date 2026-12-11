// Package sinkmarker holds the entry of the run_steps sink list that stands
// for every administrator export sink (ADR-0058 E4.3a). It imports nothing,
// so the step record store (internal/infra/db/repos) reads it without the
// audit export package and its dependencies.
package sinkmarker

// AdministratorSinks is the entry of auditexport.Config.RunStepsSinks that
// stands for every administrator sink record. It is not a valid sink name
// (the name grammar has no '*'), so it never matches a record by name.
const AdministratorSinks = "*administrator*"
