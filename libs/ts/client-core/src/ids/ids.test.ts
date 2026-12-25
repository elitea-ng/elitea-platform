import assert from 'node:assert/strict';
import { test } from 'node:test';

import { hasId, idOrNone, isObjectId, parseObjectId, sameId } from './ids';

const GUID = '0f8fad5b-d9cb-469f-a165-70867728950e';
const OTHER = '3f2c9e0a-0000-4000-8000-000000000000';

test('sameId compares two ids and ignores the case of the digits', () => {
  assert.equal(sameId(GUID, GUID), true);
  assert.equal(sameId(GUID, GUID.toUpperCase()), true);
  assert.equal(sameId(GUID, OTHER), false);
});

test('sameId is false when an id is missing', () => {
  assert.equal(sameId(undefined, undefined), false);
  assert.equal(sameId(null, GUID), false);
  assert.equal(sameId('', ''), false);
});

test('hasId reads missing and empty text as not set', () => {
  assert.equal(hasId(''), false);
  assert.equal(hasId(undefined), false);
  assert.equal(hasId(null), false);
  assert.equal(hasId(GUID), true);
});

test('idOrNone keeps text that is not empty, as it is', () => {
  assert.equal(idOrNone(GUID), GUID);
});

test('idOrNone gives undefined for everything else, a number too', () => {
  for (const bad of [0, 7, -1, 1.5, Number.NaN, '', undefined, null, true, {}, [], [GUID]]) {
    assert.equal(idOrNone(bad), undefined, String(bad));
  }
});

test('parseObjectId keeps a GUID in lower case', () => {
  assert.equal(parseObjectId(GUID.toUpperCase()), GUID);
  assert.equal(parseObjectId(GUID), GUID);
});

test('parseObjectId refuses what is not a GUID, an old number included', () => {
  for (const bad of ['', '0', '42', 42, '007', '-3', '1.5', 'abc', 0, -3, 1.5, null, undefined, {}, '12345678901234567890']) {
    assert.equal(parseObjectId(bad), null, String(bad));
  }
});

test('isObjectId reads the shape only', () => {
  assert.equal(isObjectId(GUID), true);
  assert.equal(isObjectId(5), false);
  assert.equal(isObjectId('5'), false);
  assert.equal(isObjectId(0), false);
});
