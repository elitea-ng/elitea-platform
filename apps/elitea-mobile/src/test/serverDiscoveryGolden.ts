/*
 * Test-only: the discovery document the server's own code answers
 * (`TestDiscoveryDocumentMatchesTheGoldenFile` in the Go package
 * internal/api/v2/discovery writes and compares it). The desktop app reads the same file in its
 * Rust test, so both apps are tested against what the server really sends.
 */

// The app's tsconfig has no Node types; jest runs this file in Node.
declare const __dirname: string;
interface NodeFs {
  readFileSync(path: string, encoding: 'utf8'): string;
}
const fs = require('fs') as NodeFs;

const GOLDEN = `${__dirname}/../../../../services/elitea-main/internal/api/v2/discovery/testdata/discovery.golden.json`;

export function serverDiscoveryGolden(): Record<string, unknown> {
  return JSON.parse(fs.readFileSync(GOLDEN, 'utf8')) as Record<string, unknown>;
}
