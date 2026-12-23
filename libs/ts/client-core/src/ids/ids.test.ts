import assert from 'node:assert/strict';
import { test } from 'node:test';

import { hasId, sameId, wireId, wireIdOrNone } from './ids';

test('sameId treats a number and its text as one id', () => {
  assert.equal(sameId(7, '7'), true);
  assert.equal(sameId('7', 7), true);
  assert.equal(sameId(7, 8), false);
});

test('sameId is false when an id is missing', () => {
  assert.equal(sameId(undefined, undefined), false);
  assert.equal(sameId(null, 0), false);
  assert.equal(sameId('', ''), false);
});

test('sameId keeps the local negative id of an unsaved version and 0 equal to itself', () => {
  assert.equal(sameId(-1, -1), true);
  assert.equal(sameId(0, 0), true);
  assert.equal(sameId(-1, -2), false);
});

test('hasId reads missing, empty text, 0, NaN and a negative number as not set', () => {
  assert.equal(hasId(0), false);
  assert.equal(hasId(-1), false);
  assert.equal(hasId(Number.NaN), false);
  assert.equal(hasId(''), false);
  assert.equal(hasId(undefined), false);
  assert.equal(hasId(null), false);
  assert.equal(hasId(7), true);
  assert.equal(hasId('0'), true);
  assert.equal(hasId('3f2c9e0a-0000-4000-8000-000000000000'), true);
});

test('wireId turns the text of a number into the number and leaves the rest', () => {
  assert.equal(wireId('42'), 42);
  assert.equal(wireId(42), 42);
  assert.equal(wireId(undefined), undefined);
  assert.equal(wireId(null), null);
  assert.equal(wireId('3f2c9e0a-0000-4000-8000-000000000000'), '3f2c9e0a-0000-4000-8000-000000000000');
});

test('wireIdOrNone gives a number only for the form the server takes today', () => {
  assert.equal(wireIdOrNone('7'), 7);
  assert.equal(wireIdOrNone(7), 7);
  assert.equal(wireIdOrNone(0), undefined);
  assert.equal(wireIdOrNone('0'), undefined);
  assert.equal(wireIdOrNone('07'), undefined);
  assert.equal(wireIdOrNone('7.5'), undefined);
  assert.equal(wireIdOrNone('3f2c9e0a-0000-4000-8000-000000000000'), undefined);
  assert.equal(wireIdOrNone(undefined), undefined);
  assert.equal(wireIdOrNone(null), undefined);
});
