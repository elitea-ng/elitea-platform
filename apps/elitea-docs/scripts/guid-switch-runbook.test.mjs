/**
 * The GUID switch runbook (ADR-0068, stories 26 and 27) describes a command,
 * so it must not drift from it: every flag the command defines is in the
 * runbook's table, every flag the runbook names exists, every exit code of the
 * command is in the exit-code table, and the parts an operator needs in the
 * window are there.
 */
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

const RUNBOOK = fileURLToPath(new URL('../src/content/docs/deployment/guid-switch-runbook.mdx', import.meta.url));
const COMMAND = fileURLToPath(new URL('../../../services/elitea-main/cmd/elitea-migrate/switch.go', import.meta.url));

const runbook = readFileSync(RUNBOOK, 'utf8');
const command = readFileSync(COMMAND, 'utf8');

const flagsOfCommand = [...command.matchAll(/flags\.(?:Bool|Int|Int64|Float64|String|Duration)\("([a-z-]+)"/g)].map((m) => m[1]);
const exitCodes = [...command.matchAll(/switchExit\w+\s*=\s*(\d)/g)].map((m) => m[1]);

// The text of a "## " section.
function section(title) {
  const start = runbook.indexOf(`\n## ${title}\n`);
  assert.notEqual(start, -1, `the runbook has no section "${title}"`);
  const end = runbook.indexOf('\n## ', start + 1);
  return runbook.slice(start, end < 0 ? undefined : end);
}

describe('the GUID switch runbook', () => {
  it('finds the flags and the exit codes of the command', () => {
    assert.ok(flagsOfCommand.length >= 12, `found ${flagsOfCommand.length} flags: the scan stopped finding them`);
    assert.ok(exitCodes.length >= 5, `found ${exitCodes.length} exit codes`);
  });

  it('documents every flag of the command in its table', () => {
    const table = section('Flags');
    for (const flag of flagsOfCommand) assert.ok(table.includes(`\`-${flag}\``), `the flag -${flag} is not in the Flags table`);
  });

  it('names no flag that the command does not have', () => {
    // Flags in inline code (`-check`) and flags on the lines of a command (switch ..., sw ..., run_switch '[...]').
    const inline = [...runbook.matchAll(/`-([a-z][a-z-]*)`/g)].map((m) => m[1]);
    const onCommandLines = runbook
      .split('\n')
      .map((line) => line.replace(/\s#\s.*$/, ''))
      .filter((line) => /(?<![\w-])(?:switch|sw)(?![\w-])/.test(line) && !line.startsWith('|') && !line.startsWith('sw()'))
      .flatMap((line) => [...line.matchAll(/(?:^|[\s"])-([a-z][a-z-]*)/g)].map((m) => m[1]));
    const known = new Set([...flagsOfCommand, 'guid-status']);
    assert.ok(inline.length > 10 && onCommandLines.length > 5, 'the scan stopped finding flags');
    for (const flag of [...inline, ...onCommandLines]) assert.ok(known.has(flag), `the runbook names -${flag}, which the command does not have`);
  });

  it('explains every exit code of the command', () => {
    const table = section('Exit codes');
    for (const code of exitCodes) assert.ok(table.includes(`\`${code}\``), `exit code ${code} is not in the Exit codes table`);
  });

  it('has the parts of a window', () => {
    for (const title of ['How long it takes', 'Before the window', 'The window', 'Restore', 'Rehearse on a copy', 'The mapping file', 'What the switch does not do']) {
      section(title);
    }
    const window = section('The window');
    for (const step of ['Maintenance mode on', 'Snapshot both databases', 'Stop every server', 'Check', 'Run the switch', 'Read the end of the run', 'Start the new version', 'Open']) {
      assert.ok(window.includes(step), `the window has no step "${step}"`);
    }
    assert.ok(window.includes('<Tab title="Helm">') && window.includes('<Tab title="compose">'), 'the window gives commands for Helm and for compose');
  });

  it('says that the check also exits 3 for deferred columns, as the command does', () => {
    // The command sets ready=false when any column is deferred, so -check ends with 3
    // on a database that nothing stops. The runbook says how to read it.
    assert.match(command, /len\(report\.Deferred\) == 0/);
    assert.match(runbook, /ends with `3` also when nothing stops the switch/);
  });

  it('tells the operator to snapshot the agent-state database too', () => {
    assert.match(section('The window'), /main database \*\*and\*\* of the agent-state database/);
    assert.match(section('Restore'), /main database \*\*and\*\* the agent-state database/);
  });
});
