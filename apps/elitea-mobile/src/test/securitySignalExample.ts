/*
 * Test-only: the `SecuritySignalDetail` example of `v2.yaml` (client contract
 * 1.87), the one source of the signal fixture (mocks come from the contract
 * examples; the generated client carries the same example).
 */
import { parse } from 'yaml';

// The app's tsconfig has no Node types; jest runs this file in Node.
declare const __dirname: string;
interface NodeFs {
  readFileSync(path: string, encoding: 'utf8'): string;
}
const fs = require('fs') as NodeFs;

const SPEC = `${__dirname}/../../../../services/elitea-main/api/openapi/v2.yaml`;

interface Spec {
  readonly components: { readonly schemas: Record<string, { readonly example?: Record<string, unknown> }> };
}

let example: Readonly<Record<string, unknown>> | null = null;

/** The wire value of the `SecuritySignalDetail` schema example. */
export function securitySignalDetailExample(): Readonly<Record<string, unknown>> {
  if (example === null) {
    const spec = parse(fs.readFileSync(SPEC, 'utf8'), { uniqueKeys: false }) as Spec;
    const value = spec.components.schemas.SecuritySignalDetail?.example;
    if (value === undefined) throw new Error('v2.yaml has no SecuritySignalDetail example');
    example = value;
  }
  return example;
}
