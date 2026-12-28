/**
 * The erasure and standing exceptions page (ADR-0058 decision 7, E0.7d2,
 * issue 2632) is the single list of the stores that can still name a person
 * after the account is deleted. Privacy officers read it, and the data
 * protection page links to it rather than copying it, so it must not drift:
 *
 * - it has a table row for every store of decision 7 (STORES below, checked
 *   against the ADR's list);
 * - it states that a legal hold wins over erasure and that copies a sink
 *   already received are the controller's to erase;
 * - its default numbers equal the seeds and code constants they describe.
 *
 * The Go join test (services/elitea-main/internal/securitysignal/
 * erasure_joins_postgres_integration_test.go) checks the other direction: a
 * join that still resolves after the delete is one this page lists.
 */
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

import { STORES } from './erasure-stores.mjs';

const read = (relative) => readFileSync(fileURLToPath(new URL(relative, import.meta.url)), 'utf8');

const PAGE = read('../src/content/docs/console/enterprise-controls/erasure-and-standing-exceptions.mdx');
const SHARED = '../../../services/elitea-main/migrations/shared/';

/** The stores of ADR-0058 decision 7, by the key each row names (erasure-stores.mjs). */
export { STORES };

const rows = PAGE.split('\n').filter((line) => line.startsWith('| ') && !line.startsWith('| Store') && !line.startsWith('| ---'));
const rowOf = (store) => rows.find((line) => line.split(' | ')[0].includes(store));
const daysIn = (row) => [...row.matchAll(/(\d+) days/g)].map((m) => Number(m[1]));

describe('erasure and standing exceptions page', () => {
  for (const store of STORES) {
    it(`has a row for ${store}`, () => {
      const row = rowOf(store);
      assert.ok(row, `no table row names ${store}`);
      assert.equal(row.split(' | ').length, 4, `${store}: the row does not have the four columns`);
    });
  }

  it('says a legal hold wins over erasure', () => {
    assert.match(PAGE, /A legal hold wins over erasure\./);
  });

  it('says copies at sinks are the controller\'s to erase', () => {
    assert.match(PAGE, /Copies that an export sink [^.]* already received are the controller's to erase\./);
  });

  it('lists notifications as closed, not as a standing exception', () => {
    const row = rowOf('`centry.notifications`');
    assert.match(row, /Closed by E11\.5b \(#2712\)/);
    assert.doesNotMatch(row, /Standing exception/);
  });

  it('lists the client telemetry window as closed, cleared on account delete and not kept by a hold', () => {
    const row = rowOf('Client telemetry window');
    assert.match(row, /Closed by E9\.1c \(#2698\)/);
    assert.match(row, /A legal hold does not keep them/);
    assert.match(row, /5 000 entries/);
    assert.match(row, /7 days/);
    assert.doesNotMatch(row, /Standing exception|Not built yet/);
  });

  it('gives the gateway tables the seeded gateway_request_log maximum', () => {
    const seed = read(`${SHARED}0195_retention_policy.sql`).match(/\('gateway_request_log',\s*'platform',\s*\d+,\s*(\d+),/);
    assert.ok(seed, 'the gateway_request_log seed row was not found in 0195');
    for (const store of ['`gateway.llm_request_logs`', '`gateway.guardrail_verdicts`']) {
      assert.deepEqual(daysIn(rowOf(store)), [Number(seed[1])], store);
    }
  });

  it('gives signals the seeded security_signal maximum', () => {
    const seed = read(`${SHARED}0304_security_signal_epoch_retention.sql`).match(/SET max_age_days = (\d+)/);
    assert.ok(seed, 'the security_signal default was not found in 0304');
    assert.match(PAGE, new RegExp(`\`security_signal\` retention class: ${seed[1]} days by default`));
  });

  it('gives egress summaries the egress DefaultRetention', () => {
    const merger = read('../../../services/elitea-main/internal/application/egressaudit/merger.go');
    const constant = merger.match(/const DefaultRetention = (\d+) \* 24 \* time\.Hour/);
    assert.ok(constant, 'egressaudit.DefaultRetention was not found');
    assert.deepEqual(daysIn(rowOf('`elitea_runtime.egress_run_summaries`')), [Number(constant[1])]);
  });

  it('gives notifications and their tombstones the scheduler defaults', () => {
    const config = read('../../../services/elitea-scheduler/internal/config/config.go');
    const notifications = config.match(/[iI]ntEnv\("NOTIFICATION_RETENTION_DAYS", (\d+)\)/);
    const tombstones = config.match(/intEnv\("SYNC_TOMBSTONE_RETENTION_DAYS", (\d+)\)/);
    assert.ok(notifications && tombstones, 'the scheduler defaults were not found');
    assert.deepEqual(daysIn(rowOf('`centry.notifications`')), [Number(notifications[1])]);
    assert.deepEqual(daysIn(rowOf('`centry.notification_tombstones`')), [Number(tombstones[1])]);
  });

  it('closes the admin audit trail exception with the e-mail erasure', () => {
    // ADR-0058 E11.1c (issue 2710, shared 0345): the account delete erases
    // the person's e-mail from every admin audit row.
    const row = rowOf('`centry.audit_events`');
    assert.match(row, /Closed by E11\.1b \(#2709\) and E11\.1c \(#2710\)/);
    assert.doesNotMatch(row, /Standing exception/);
    assert.ok(read(`${SHARED}0345_audit_events_erasure_and_indexes.sql`).includes('centry.audit_events_erase_person'),
      'shared 0345 no longer defines the erasure the row describes');
  });
});
