package securitysignal

// OCSFVersion is the one OCSF version of the security signal export
// (ADR-0058 decision 1, "OCSF"; issue #2627): the value of metadata.version
// in every event the OCSF mapper (package ocsf) writes. It is the newest
// version that every receiver with a stated version accepts. It moves only by
// a contract change with an upgrade note, never in a patch release, and with
// it the vendored schema (libs/jsonschema/audit/v1/ocsf/<version>/). No other
// file of services/elitea-main spells it (ocsf/golden_test.go).
const OCSFVersion = "1.1.0"
