import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';

/*
 * The warning of "run without asking" (ADR-0069, #4589, #4591) is one
 * sentence. The grant dialog of the web app prints it next to a box the owner
 * ticks, and the docs print it in the page about the choice. The two must be
 * the same words, so the docs never say less than the dialog does.
 */
const catalogue = JSON.parse(readFileSync(new URL('../../elitea-web/src/shared/i18n/en.json', import.meta.url), 'utf8'));
const page = readFileSync(new URL('../src/content/docs/how-tos/credentials-toolkits/run-without-asking.mdx', import.meta.url), 'utf8');
const reference = readFileSync(new URL('../src/content/docs/how-tos/credentials-toolkits/webhooks-and-triggers.mdx', import.meta.url), 'utf8');

const sentence = catalogue['entities.inboundWebhook.grant.risk'];

test('the dialog has the warning sentence', () => {
  assert.equal(typeof sentence, 'string');
  assert.match(sentence, /private data can be posted to a place the outsider can read/i);
});

test('the docs print the same sentence', () => {
  assert.ok(page.includes(sentence), 'the page "Run without asking" must hold the sentence of the dialog');
  assert.ok(reference.includes(sentence), 'the reference of webhooks must hold the sentence of the dialog');
});

test('the docs say the content of a send is not bounded and that a schedule has no such choice', () => {
  assert.match(page, /content of what a tool sends to an allowed target is not bounded/);
  assert.match(page, /A schedule does not have this choice/);
});
