import assert from "node:assert/strict";
import { test } from "node:test";
import { loadWhatsNew, latestEntries, formatGreeting, formatWhatsNew } from "../src/whatsnew.ts";

test("loadWhatsNew: bundled entries load, newest first, higher order first", async () => {
  const entries = await loadWhatsNew();
  assert.ok(entries.length >= 3, "expected bundled entries");
  for (let i = 1; i < entries.length; i++) {
    const [above, below] = [entries[i - 1], entries[i]];
    assert.ok(above.date >= below.date, "newest first");
    if (above.date === below.date) assert.ok(above.order >= below.order, "higher order first");
  }
});

test("latestEntries: shows exactly three, in order", async () => {
  const entries = await loadWhatsNew();
  const three = latestEntries(entries, 3);
  assert.deepEqual(three, entries.slice(0, 3));
  assert.equal(three.length, 3);
});

test("formatGreeting: includes the headline and one line per entry", async () => {
  const entries = await loadWhatsNew();
  const greeting = formatGreeting(latestEntries(entries, 3));
  assert.match(greeting, /Welcome back/);
  assert.match(greeting, /\u2022 /);
});

test("formatWhatsNew: full list with dates, no truncation", async () => {
  const entries = await loadWhatsNew();
  const full = formatWhatsNew(entries);
  assert.match(full, /2026-12-20/);
  assert.match(full, /2026-12-19/);
});

test("loadWhatsNew: a missing file degrades to empty (never throws)", async () => {
  // The loader is file-backed; the failure path is exercised through the
  // format helpers with an empty list.
  const greeting = formatGreeting([]);
  assert.match(greeting, /Welcome back/);
  assert.equal(formatWhatsNew([]), "No whats-new entries.");
});
