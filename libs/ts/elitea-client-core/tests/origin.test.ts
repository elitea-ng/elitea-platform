import assert from "node:assert/strict";
import { test } from "node:test";
import { normalizeOrigin } from "../src/origin.ts";

test("normalizeOrigin removes the trailing slashes only", () => {
  assert.equal(normalizeOrigin("https://elitea.example.com"), "https://elitea.example.com");
  assert.equal(normalizeOrigin("https://elitea.example.com///"), "https://elitea.example.com");
  assert.equal(normalizeOrigin("https://elitea.example.com//a"), "https://elitea.example.com//a");
  assert.equal(normalizeOrigin("///"), "");
  assert.equal(normalizeOrigin(""), "");
});

test("normalizeOrigin answers in linear time for a long run of slashes", () => {
  const start = performance.now();
  normalizeOrigin(`a${"/".repeat(150_000)}b`);
  assert.ok(performance.now() - start < 3000);
});
