// package.json overrides plist to 5.0.1 (Dependabot alert 515). simple-plist, which Expo's
// config plugins load through `xcode`, declares plist ^3, is CommonJS, and plist 5 is ESM
// only. This proves that it still loads, reads and writes property lists.
import assert from 'node:assert/strict';
import { createRequire } from 'node:module';
import { test } from 'node:test';

const require = createRequire(import.meta.url);

test('simple-plist reads and writes XML property lists on the overridden plist', () => {
  const plist = require('simple-plist');
  const value = { Name: 'a & <b>', Count: 3, On: true, List: ['x', { Key: 'v' }], Empty: '' };
  const xml = plist.stringify(value);
  assert.match(xml, /<key>Count<\/key>\s*<integer>3<\/integer>/);
  assert.deepEqual(plist.parse(xml), value);
});

test('xcode, the consumer in the Expo config plugins, loads', () => {
  assert.equal(typeof require('xcode').project, 'function');
});
