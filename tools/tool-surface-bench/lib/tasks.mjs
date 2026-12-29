// The 40 tasks of the benchmark, as data (tasks.json), and what loading one
// takes: a shape check, the groups, and the {{variables}} of a deployment.
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { checkProblem } from './checks.mjs';

/** The groups of the ADR's Benchmark section, with the tasks each holds. */
export const GROUPS = {
  data: 8,
  builder: 8,
  planner: 5,
  approval: 5,
  mcp: 5,
  followup: 4,
  plain: 5,
};

export const TASK_COUNT = Object.values(GROUPS).reduce((sum, n) => sum + n, 0);

const VARIABLE = /\{\{\s*([A-Za-z0-9_]+)\s*\}\}/g;

/** Every problem of a task list, as text. An empty list means the tasks are well formed. */
export function taskProblems(tasks, { partial = false } = {}) {
  const problems = [];
  const seen = new Set();
  if (!Array.isArray(tasks)) return ['tasks is not a list'];
  for (const [index, task] of tasks.entries()) {
    const where = `task ${task?.id ?? `#${index + 1}`}`;
    if (typeof task?.id !== 'string' || !/^[a-z0-9-]+$/.test(task.id)) problems.push(`${where}: id must be lower case letters, digits and dashes`);
    if (seen.has(task?.id)) problems.push(`${where}: id is used twice`);
    seen.add(task?.id);
    if (!(task?.group in GROUPS)) problems.push(`${where}: unknown group ${JSON.stringify(task?.group)}`);
    if (typeof task?.agent !== 'string' || task.agent === '') problems.push(`${where}: agent must name a profile`);
    if (!Array.isArray(task?.allowedTools) || !task.allowedTools.every((t) => typeof t === 'string')) problems.push(`${where}: allowedTools must be a list of names (it may be empty)`);
    if (!Array.isArray(task?.turns) || task.turns.length === 0) {
      problems.push(`${where}: turns must be a non-empty list`);
      continue;
    }
    for (const [i, turn] of task.turns.entries()) {
      if (typeof turn?.say !== 'string' || turn.say.trim() === '') problems.push(`${where} turn ${i + 1}: say must be text`);
      if (turn?.files !== undefined && !(Array.isArray(turn.files) && turn.files.every((f) => /^[A-Za-z0-9._-]+$/.test(f)))) problems.push(`${where} turn ${i + 1}: files must be names of files in fixtures/`);
      const problem = checkProblem(turn?.check, `${where} turn ${i + 1} check`);
      if (problem) problems.push(problem);
    }
  }
  if (partial) return problems;
  const counts = Object.fromEntries(Object.keys(GROUPS).map((g) => [g, tasks.filter((t) => t?.group === g).length]));
  for (const [group, want] of Object.entries(GROUPS)) {
    if (counts[group] !== want) problems.push(`group ${group} holds ${counts[group]} tasks, the design wants ${want}`);
  }
  return problems;
}

/** Load tasks.json (or, with `{ partial: true }`, a file of extra tasks that need not fill the groups): the tasks and a digest of the file (a resumed run must use the same tasks). */
export function loadTasks(path, options) {
  const raw = readFileSync(path, 'utf8');
  const tasks = JSON.parse(raw).tasks;
  const problems = taskProblems(tasks, options);
  if (problems.length > 0) throw new Error(`${path} is not valid:\n- ${problems.join('\n- ')}`);
  return { tasks, digest: createHash('sha256').update(raw).digest('hex').slice(0, 16) };
}

/** The variable names a value uses, in all of its strings. */
export function variablesOf(value) {
  const names = new Set();
  const walk = (v) => {
    if (typeof v === 'string') for (const m of v.matchAll(VARIABLE)) names.add(m[1]);
    else if (Array.isArray(v)) v.forEach(walk);
    else if (v && typeof v === 'object') Object.values(v).forEach(walk);
  };
  walk(value);
  return [...names];
}

/** A copy of `value` with every {{name}} replaced from `variables`. A name that is missing is an error. */
export function withVariables(value, variables) {
  const missing = variablesOf(value).filter((name) => typeof variables?.[name] !== 'string' || variables[name] === '');
  if (missing.length > 0) throw new Error(`the agents file has no variable ${missing.join(', ')}`);
  const walk = (v) => {
    if (typeof v === 'string') return v.replace(VARIABLE, (_, name) => variables[name]);
    if (Array.isArray(v)) return v.map(walk);
    if (v && typeof v === 'object') return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, walk(x)]));
    return v;
  };
  return walk(value);
}
