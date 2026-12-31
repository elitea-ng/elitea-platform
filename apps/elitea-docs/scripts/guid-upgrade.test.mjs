/**
 * The GUID upgrade page (ADR-0068, Amendment 2) describes a program, a chart and
 * two compose services, so it must not drift from them. This reads the code and
 * the deploy files and holds the page to them:
 *
 *   - every exit code of `elitea-migrate upgrade` is in the exit-code table, with
 *     its number, and the table names no other;
 *   - every subcommand, every step label of the window table and every log
 *     message that the page quotes exists in the Go code;
 *   - every Helm value and environment variable the page names exists, with the
 *     default the page states;
 *   - the workloads the page names are in the chart and in the compose file;
 *   - the page names none of the operator flags of the old `switch` runbook.
 */
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { join } from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

const REPO = fileURLToPath(new URL('../../../', import.meta.url));
const read = (rel) => readFileSync(join(REPO, rel), 'utf8');
const PAGE = read('apps/elitea-docs/src/content/docs/deployment/guid-upgrade.mdx');
const UPGRADE_DIR = 'services/elitea-main/internal/upgrade';
const goSources = readdirSync(join(REPO, UPGRADE_DIR))
  .filter((f) => f.endsWith('.go') && !f.endsWith('_test.go'))
  .map((f) => read(`${UPGRADE_DIR}/${f}`))
  // The two passes that log their progress are outside the package: the migrations of the projects
  // and the steps of the conversion.
  .concat(['services/elitea-main/cmd/elitea-migrate/migrate_flow.go', 'services/elitea-main/internal/guidswitch/engine.go'].map(read))
  .join('\n');
const exitGo = read(`${UPGRADE_DIR}/exit.go`);
const windowGo = read(`${UPGRADE_DIR}/window.go`);
const boundsGo = read(`${UPGRADE_DIR}/bounds.go`);
const commandGo = read('services/elitea-main/cmd/elitea-migrate/upgrade.go');
const values = read('deploy/helm/elitea/values.yaml');
const compose = read('deploy/docker-compose.standalone-full.yml');

// The text of a "## " section.
function section(title) {
  const start = PAGE.indexOf(`\n## ${title}\n`);
  assert.notEqual(start, -1, `the page has no section "${title}"`);
  const end = PAGE.indexOf('\n## ', start + 1);
  return PAGE.slice(start, end < 0 ? undefined : end);
}

// The rows of a Markdown table: arrays of cells.
function rows(text) {
  return text
    .split('\n')
    .filter((l) => l.startsWith('|') && !/^\|\s*-/.test(l))
    .slice(1)
    .map((l) => l.replace(/^\||\|$/g, '').split(/(?<!\\)\|/).map((c) => c.trim()));
}

describe('the GUID upgrade page', () => {
  it('has the parts of an upgrade', () => {
    for (const title of [
      'The short version',
      'Before you start',
      'What to do',
      'What the job needs',
      'What it does, step by step',
      'How to read the log',
      'Exit codes',
      'When the upgrade stops',
      'Decided without a question',
      'A job that is killed',
      'The way back',
      'After the swap',
      'What people notice',
      'Values',
    ]) {
      section(title);
    }
    for (const tab of ['Helm', 'Argo CD', 'compose', 'native']) assert.ok(PAGE.includes(`<Tab title="${tab}">`), `no tab for ${tab}`);
  });

  it('explains every exit code of the command, with its number, and no other', () => {
    const fromCode = new Map([...exitGo.matchAll(/^\tExit(\w+)\s*=\s*(\d)/gm)].map((m) => [m[2], m[1]]));
    assert.ok(fromCode.size >= 6, `found ${fromCode.size} exit codes: the scan stopped finding them`);
    const table = rows(section('Exit codes'));
    const documented = table.map((r) => r[0].replace(/`/g, ''));
    assert.deepEqual([...documented].sort(), [...fromCode.keys()].sort(), 'the exit-code table and exit.go list different codes');
  });

  it('names every subcommand of the command and no other', () => {
    const line = /case ("open"[^:]*):/.exec(commandGo)?.[1];
    assert.ok(line, 'the scan stopped finding the subcommands');
    const subcommands = [...line.matchAll(/"([a-z-]+)"/g)].map((m) => m[1]);
    assert.ok(subcommands.length >= 5);
    for (const name of subcommands) assert.ok(PAGE.includes(name), `the subcommand ${name} is not on the page`);
    // A subcommand written as code: `upgrade return`, `elitea-migrate upgrade open`.
    for (const m of PAGE.matchAll(/(?:elitea-migrate upgrade|`upgrade)\s+([a-z][a-z-]*)/g)) {
      assert.ok(subcommands.includes(m[1]), `the page runs "upgrade ${m[1]}", which the command does not have`);
    }
  });

  it('shows every step of the window table, by its label', () => {
    const labels = [...windowGo.matchAll(/^\t"([^"]+)":\s+"([^"]+)",$/gm)]
      .filter(([, key]) => !key.startsWith('return:'))
      .map(([, , label]) => label);
    assert.ok(labels.length >= 14, `found ${labels.length} labels`);
    const steps = section('What it does, step by step');
    for (const label of labels) assert.ok(steps.includes(label), `the step "${label}" is not in the steps table`);
  });

  it('quotes only log messages that the code writes', () => {
    const table = rows(section('How to read the log').split('The lines that matter')[1].split('The table at the end')[0]);
    assert.ok(table.length >= 10, `found ${table.length} messages`);
    for (const [msg] of table) {
      const text = msg.replace(/^`|`$/g, '').replace(/`/g, '');
      const head = text.split(/\.\.\./)[0].trim();
      for (const part of head.split(/,\s+/)) {
        assert.ok(goSources.includes(part.trim()), `the log message "${part.trim()}" is not in the code`);
      }
    }
    for (const field of ['helm_timeout', 'disk_bytes_needed', 'copy_stops_at_bytes', 'fits_the_bound']) {
      assert.ok(goSources.includes(`"${field}"`), `the code does not log ${field}`);
      assert.ok(PAGE.includes(`\`${field}\``), `the page does not name ${field}`);
    }
  });

  it('names the Helm values that exist, with their defaults', () => {
    const upgradeBlock = values.slice(values.indexOf('\nupgrade:\n'), values.indexOf('\n# Settings that belong to the DEPLOYMENT'));
    assert.ok(upgradeBlock.length > 200, 'the upgrade block of values.yaml was not found');
    const named = [...section('Values').matchAll(/`upgrade\.([a-zA-Z.]+)/g)].map((m) => m[1]);
    assert.ok(named.length >= 8);
    for (const path of named) {
      const leaf = path.replace(/\.$/, '').split('.').pop();
      assert.ok(new RegExp(`^\\s+${leaf}:`, 'm').test(upgradeBlock), `the value upgrade.${path} is not in values.yaml`);
    }
    assert.match(upgradeBlock, /maxSeconds:\s*14400/);
    assert.match(upgradeBlock, /runsSeconds:\s*600/);
    assert.match(upgradeBlock, /keepDays:\s*14/);
    const text = section('Values');
    assert.match(text, /`14400`/);
    assert.match(text, /`600`/);
    assert.match(text, /\| `14` \|/);
  });

  it('names the environment variables that the program reads', () => {
    const env = [...boundsGo.matchAll(/(Env\w+)\s*=\s*"(ELITEA_UPGRADE_\w+)"/g)].map((m) => m[2]);
    assert.equal(env.length, 3, 'the three operator bounds');
    for (const name of env) assert.ok(PAGE.includes(`\`${name}\``), `the page does not name ${name}`);
    for (const m of PAGE.matchAll(/ELITEA_UPGRADE_[A-Z_]+/g)) {
      assert.ok(compose.includes(m[0]) || boundsGo.includes(m[0]) || goSources.includes(m[0]), `${m[0]} is not read anywhere`);
    }
    assert.match(boundsGo, /KeepDays:\s+14/);
    assert.match(boundsGo, /Window:\s+14400 \* time\.Second/);
    assert.match(boundsGo, /RunsDrain:\s+600 \* time\.Second/);
    assert.match(boundsGo, /StaleHeartbeat:\s+10 \* time\.Minute/);
  });

  it('names workloads that the chart and the compose file have', () => {
    const jobs = ['upgrade', 'upgrade-open', 'upgrade-watchdog', 'upgrade-cleanup', 'upgrade-return'];
    for (const suffix of jobs) {
      const chart = readdirSync(join(REPO, 'deploy/helm/elitea/templates/upgrade'))
        .map((f) => read(`deploy/helm/elitea/templates/upgrade/${f}`))
        .join('\n');
      assert.ok(chart.includes(`"suffix" "${suffix}"`), `the chart has no workload ${suffix}`);
    }
    for (const name of ['elitea-main-upgrade', 'elitea-main-upgrade-open', 'elitea-main-upgrade-watchdog', 'elitea-main-upgrade-cleanup']) {
      assert.ok(PAGE.includes(name), `the page does not name ${name}`);
    }
    for (const service of ['elitea-upgrade', 'elitea-upgrade-open', 'elitea-upgrade-cleanup']) {
      assert.match(compose, new RegExp(`^  ${service}:`, 'm'), `the compose file has no service ${service}`);
      assert.ok(PAGE.includes(service), `the page does not name ${service}`);
    }
    assert.match(compose, /elitea\.upgrade\.writer/);
    assert.ok(PAGE.includes('elitea.upgrade.writer'));
    assert.match(read('deploy/helm/elitea/Chart.yaml'), /kubeVersion:\s*">=1\.29/);
    assert.ok(PAGE.includes('Kubernetes 1.29'));
  });

  it('lists the stops that need a person', () => {
    const table = rows(section('When the upgrade stops'));
    assert.ok(table.length >= 6);
    const text = section('When the upgrade stops');
    for (const stop of ['does not open', 'same GUID', 'audit export', 'required reference', 'DeepWiki or Inventory', 'agent-state']) {
      assert.ok(text.toLowerCase().includes(stop.toLowerCase()), `no stop about "${stop}"`);
    }
  });

  it('says what must not be done after the swap', () => {
    const text = section('After the swap');
    for (const word of ['--atomic', 'helm rollback', '<name>_pre_guid', 'maintenance']) assert.ok(text.includes(word), `the section does not say "${word}"`);
    assert.ok(section('What to do').includes('--atomic'));
  });

  it('names none of the flags of the old switch command', () => {
    for (const flag of ['-confirm-switch', '-mapping-file', '-no-mapping-file', '-streams-empty', '-no-budget-counters', '-allow-deferred', '-compare-url', '-public-project']) {
      assert.ok(!PAGE.includes(flag), `the page names ${flag}, which an operator no longer gives`);
    }
  });
  it('states the facts of the checklist and of the users part from the code', () => {
    const minimum = /ContractMinimum\s*=\s*"([\d.]+)"/.exec(read('services/elitea-main/internal/clientversion/clientversion.go'))?.[1];
    assert.ok(minimum, 'the minimum client version was not found');
    for (const part of ['Before you start', 'What people notice']) {
      assert.ok(section(part).includes(minimum), `"${part}" does not name the minimum app version ${minimum}`);
      assert.ok(section(part).includes('426'), `"${part}" does not name the 426 answer`);
    }
    assert.match(boundsGo, /AuditBound:\s+900 \* time\.Second/);
    assert.ok(section('Before you start').includes('15 minutes'), 'the audit wait of 900 seconds is 15 minutes');
    assert.match(section('Before you start'), /2\.5 times/);
    assert.match(read('services/elitea-main/internal/infra/db/repos/upgrade_presentation.go'), /UpgradeCancelReason = "platform_upgrade"/);
    assert.ok(PAGE.includes('platform_upgrade'));
  });

  it('describes the object store probe and the sponsor groups from the code', () => {
    const probe = read('services/elitea-main/cmd/elitea-migrate/upgrade_bucket_probe.go');
    // The page says the probe writes, lists, reads and deletes one object: the code does each.
    for (const call of ['store.Put(', 'store.List(', 'store.Get(', 'store.Delete(']) assert.ok(probe.includes(call), `the probe does not call ${call}`);
    assert.match(section('What it does, step by step'), /writes, lists, reads and deletes one probe object/);
    // The survey runs it before the window.
    assert.ok(read('services/elitea-main/cmd/elitea-migrate/upgrade_survey.go').includes('checkBuckets('), 'the input check does not probe the buckets');
    // The sponsor groups are in the catalog of settings the upgrade translates, and the page says so.
    const catalog = read('services/elitea-main/internal/upgradesettings/upgradesettings.go');
    assert.match(catalog, /Names:\s*\[\]string\{"ELITEA_ENTRA_AGENT_ID_SPONSOR_GROUPS"\}/);
    assert.ok(!/is not: a key that is not/.test(PAGE), 'the page still says the sponsor groups are not translated');
    assert.match(PAGE, /project keys inside `ELITEA_ENTRA_AGENT_ID_SPONSOR_GROUPS`/);
    assert.ok(PAGE.includes('ELITEA_ENTRA_AGENT_ID_CONFIG_FILE'));
    // The file is translated by the server with the numbers the job stores.
    const entra = read('services/elitea-main/cmd/elitea-main/agent_identity_entra.go');
    assert.ok(entra.includes('translateSponsorKeys('), 'the server does not translate the number keys of the sponsor groups');
    const numbersGo = read('services/elitea-main/internal/upgradesettings/numbers.go');
    const numbersSection = /NumbersSection = "([a-z_]+)"/.exec(numbersGo)?.[1];
    assert.ok(numbersSection && PAGE.includes(numbersSection), 'the page does not name the section of the stored project numbers');
    assert.ok(goSources.includes('SaveProjectNumbers('), 'the job does not store the project numbers');
    assert.ok(!/stops elitea-main at start and the message names the key/.test(PAGE), 'the page still says that a number key in the file stops the server');
  });

  it('describes the new installation from the code, the compose file and the chart', () => {
    assert.match(PAGE, /A new installation:\*\* the first project/);
    const fresh = read('services/elitea-main/internal/upgrade/fresh_project.go');
    assert.ok(fresh.includes('Nothing was written'), 'the refusal of a setting that is no GUID does not say that nothing was written');
    assert.ok(fresh.includes('n == 1'), 'the old number 1 is not the one allowed number');
    // The job gets the setting in compose, and the chart fills it from platform.aiProjectId.
    const job = compose.slice(compose.indexOf('\n  elitea-upgrade:\n'), compose.indexOf('\n  elitea-upgrade-open:'));
    assert.ok(job.includes('ELITEA_AI_PROJECT_ID'), 'the compose upgrade job does not get ELITEA_AI_PROJECT_ID');
    assert.ok(read('deploy/native/standalone-full.mjs').includes('ELITEA_AI_PROJECT_ID: d("ELITEA_AI_PROJECT_ID", "")'));
    assert.ok(read('deploy/helm/elitea/templates/upgrade/_helpers.tpl').includes('"ELITEA_AI_PROJECT_ID" $aiProjectId'));
  });

  it('describes the note of a stopped upgrade and the open step by hand from the code and the chart', () => {
    assert.ok(PAGE.includes('## When the job has stopped for good'));
    const note = read(`${UPGRADE_DIR}/operator_note.go`);
    for (const head of ['THE UPGRADE HAS STOPPED AFTER THE SWAP', 'BACK IN THE OLD STATE']) {
      assert.ok(note.includes(head), `the code does not print "${head}"`);
    }
    assert.ok(PAGE.includes('THE UPGRADE HAS STOPPED'));
    // The command in the note and the CronJob of the chart agree on the labels.
    const cron = read('deploy/helm/elitea/templates/upgrade/open-by-hand-cronjob.yaml');
    assert.ok(cron.includes('"upgrade-open-by-hand"') && cron.includes('suspend: true'));
    assert.ok(note.includes('app.kubernetes.io/component=upgrade-open-by-hand') && note.includes('create job upgrade-open-by-hand'));
    assert.ok(PAGE.includes('app.kubernetes.io/component=upgrade-open-by-hand'));
    assert.ok(commandGo.includes('/dev/termination-log'), 'the termination message path changed');
  });
});
