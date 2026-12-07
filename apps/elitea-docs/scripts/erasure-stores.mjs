/**
 * The stores of ADR-0058 decision 7 that can still name a person after the
 * account is deleted, by the key each row of the erasure and standing
 * exceptions page names. Shared by erasure-exceptions.test.mjs (the page has
 * a row for each) and data-protection.test.mjs (the data protection page
 * repeats the list and links the page).
 */
export const STORES = [
  '`gateway.llm_request_logs`',
  '`gateway.guardrail_verdicts`',
  '`elitea_runtime.egress_run_summaries`',
  '`elitea_runtime.run_steps`',
  '`elitea_identity.security_audit_events`',
  '`centry.audit_events`',
  '`elitea_runtime.approval_ledger`',
  '`elitea_runtime.audit_export_dead_letters`',
  '`centry.notifications`',
  'Client telemetry window',
  '`elitea_runtime.security_signal_reviews`',
];
