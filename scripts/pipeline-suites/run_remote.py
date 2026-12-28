#!/usr/bin/env python3
"""Run one pipeline suite of testdata/pipeline-suites against a running platform (remote mode).

    run_remote.py <suite> [TEST_ID ...] [--report FILE] [--junit FILE] [--keep]
                  [--timeout SEC] [--env-file PATH] [--parallel N]

Target platform (process env): ELITEA_URL, ELITEA_PROJECT_ID, ELITEA_TOKEN (a PAT).
The target can be a stack started by CI (http://localhost:8080) or a deployed one.
Toolkit credentials: the process environment, then --env-file (optional).

The same suites run in local mode in the worker crate
(services/elitea-worker-rust/src/agents/pipeline_suites_local_tests.rs): see README.md here.

Flow (per suite): setup steps from suites/<suite>/pipeline.yaml (credential, toolkit,
toolkit_invoke) -> for each test: create pipeline, link toolkits, conversation,
start the turn, read the SSE stream, read test_passed from the final result ->
cleanup (pipelines, conversations, toolkits; credentials are kept).

A test passes only when the final pipeline result has test_passed == true.
Exit code: 0 all passed, 1 some failed, 2 setup or usage error.
"""
import argparse
import concurrent.futures
import datetime
import fnmatch
import json
import os
import pathlib
import re
import sys
import threading
import time
import urllib.error
import urllib.request
import uuid

import yaml

REPO = pathlib.Path(__file__).resolve().parents[2]
CORPUS = REPO / "testdata" / "pipeline-suites"
SUITES_DIR = CORPUS / "suites"
CONFIGS_DIR = CORPUS / "configs"
LOGS_DIR = pathlib.Path(os.environ.get("PIPELINE_SUITES_LOG_DIR") or REPO / "pipeline-suites-logs")
DEFAULT_ENV_FILE = pathlib.Path(__file__).resolve().parent / ".env"
VAR_RE = re.compile(r"\$\{([A-Za-z0-9_]+)(?::([^}]*))?\}")
TERMINAL = {"pipeline_finish", "execution.failed", "execution_failed", "error",
            # NG pauses for an operator when a node result is invalid; the run never ends by itself
            "agent_node_recovery_required",
            # platform approval gate for sensitive (write/delete) tools; waits for a human
            "agent_hitl_interrupt"}
RUNNER_TAG = "autotest_pipesuite"
_print_lock = threading.Lock()


# --------------------------------------------------------------------------- utils
def load_dotenv(path):
    values = {}
    if not path.is_file():
        return values
    for line in path.read_text().splitlines():
        line = line.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        key, value = line.split("=", 1)
        key = key.strip().removeprefix("export ").strip()
        value = value.strip()
        if len(value) >= 2 and value[0] == value[-1] and value[0] in "\"'":
            value = value[1:-1]
        values[key] = value
    return values


class Vars:
    """${VAR} / ${VAR:default} resolution over a layered dict."""

    def __init__(self, base):
        self.values = dict(base)
        self.missing = set()

    def sub(self, text):
        def repl(match):
            name, default = match.group(1), match.group(2)
            value = self.values.get(name)
            if value not in (None, ""):
                return str(value)
            if default is not None:
                return default
            self.missing.add(name)
            return match.group(0)
        return VAR_RE.sub(repl, text)

    def deep(self, obj):
        if isinstance(obj, str):
            # A string that is exactly one reference keeps the value's type.
            match = VAR_RE.fullmatch(obj)
            if match and not isinstance(self.values.get(match.group(1)), (str, type(None))):
                return self.values[match.group(1)]
            return self.sub(obj)
        if isinstance(obj, list):
            return [self.deep(x) for x in obj]
        if isinstance(obj, dict):
            return {k: self.deep(v) for k, v in obj.items()}
        return obj


class Masker:
    def __init__(self, secrets):
        self.secrets = sorted({s for s in secrets if s and len(s) >= 6}, key=len, reverse=True)

    def __call__(self, text):
        for secret in self.secrets:
            text = text.replace(secret, "***")
        return text


class Log:
    def __init__(self, path, mask, echo=True):
        self.path, self.mask, self.echo = path, mask, echo
        self.fh = open(path, "a", encoding="utf-8")

    def __call__(self, msg, echo=None):
        line = f"{datetime.datetime.now():%H:%M:%S} {self.mask(str(msg))}"
        self.fh.write(line + "\n")
        self.fh.flush()
        if self.echo if echo is None else echo:
            with _print_lock:
                print(line, flush=True)

    def close(self):
        self.fh.close()


class Api:
    def __init__(self, url, project, token, mask):
        self.root = url.rstrip("/")
        self.base = self.root + "/api/v2"
        self.p = project
        self.token = token
        self.mask = mask

    def call(self, method, path, body=None, log=None, timeout=90, stream=False):
        # A transport error (status 0) or 502/503 means the server restarted; wait and retry
        # idempotent reads only, so a create is never sent twice.
        for attempt in range(6):
            status, parsed = self._call(method, path, body, log, timeout, stream)
            if method != "GET" or stream or status not in (0, 502, 503) or attempt == 5:
                return status, parsed
            time.sleep(5 + 5 * attempt)
        return status, parsed

    def _call(self, method, path, body=None, log=None, timeout=90, stream=False):
        url = path if path.startswith("http") else self.base + path
        data = json.dumps(body).encode() if body is not None else None
        req = urllib.request.Request(url, data=data, method=method, headers={
            "Authorization": f"Bearer {self.token}", "Content-Type": "application/json",
            "Accept": "text/event-stream" if stream else "application/json"})
        try:
            resp = urllib.request.urlopen(req, timeout=timeout)
            if stream:
                return resp.status, resp
            raw, status = resp.read().decode(errors="replace"), resp.status
        except urllib.error.HTTPError as err:
            raw, status = err.read().decode(errors="replace"), err.code
        except (urllib.error.URLError, TimeoutError, OSError) as err:
            raw, status = json.dumps({"transport_error": str(err)}), 0
        try:
            parsed = json.loads(raw) if raw else None
        except json.JSONDecodeError:
            parsed = raw
        if log:
            short = url.replace(self.base, "")
            log(f"  {method} {short} -> {status}" + (f" {raw[:500]}" if status >= 300 or status == 0 else ""),
                echo=False)
        return status, parsed


def ok(status):
    return 200 <= status < 300


def err_text(body):
    if isinstance(body, dict):
        for key in ("code", "error", "message", "detail", "safe_message"):
            if body.get(key):
                text = body[key] if isinstance(body[key], str) else json.dumps(body[key])
                extra = body.get("message") or body.get("detail") if key == "code" else None
                return f"{text}: {extra}" if extra and extra != text else text
        return json.dumps(body)[:300]
    return str(body)[:300]


def json_path(obj, path):
    """Tiny JSONPath: $.a.b[0].c"""
    if not path.startswith("$"):
        return path
    cur = obj
    for part in re.findall(r"\.([A-Za-z0-9_]+)|\[(\d+)\]", path[1:]):
        key, index = part
        try:
            if isinstance(cur, str):
                cur = json.loads(cur)
            cur = cur[key] if key else cur[int(index)]
        except (KeyError, IndexError, TypeError, ValueError, json.JSONDecodeError):
            return None
    return cur


def test_id_of(doc, path):
    name = str(doc.get("name") or "")
    match = re.match(r"\s*([A-Za-z]+\d+[A-Za-z0-9]*)\b", name)
    return match.group(1) if match else path.stem


# ------------------------------------------------------------------------ result
def parse_result(text):
    """Return the dict a pipeline produced, from fenced or plain JSON text."""
    if isinstance(text, dict):
        return text
    if not isinstance(text, str):
        return None
    stripped = text.strip()
    candidates = [stripped]
    # A fenced block counts only when the whole text is that block (a JSON value may itself
    # contain fenced code, e.g. a "preview" field).
    fence = re.fullmatch(r"```(?:json)?\s*(.*?)\s*```", stripped, re.S)
    if fence:
        candidates.append(fence.group(1).strip())
    candidates.append(stripped[stripped.find("{"):stripped.rfind("}") + 1])
    for candidate in candidates:
        try:
            value = json.loads(candidate)
            if isinstance(value, dict):
                return value
        except (json.JSONDecodeError, ValueError):
            continue
    return None


def find_test_passed(obj, depth=0):
    if depth > 6:
        return None
    if isinstance(obj, dict):
        if isinstance(obj.get("test_passed"), bool):
            return obj["test_passed"]
        for value in obj.values():
            found = find_test_passed(value, depth + 1)
            if found is not None:
                return found
    elif isinstance(obj, list):
        for value in obj:
            found = find_test_passed(value, depth + 1)
            if found is not None:
                return found
    elif isinstance(obj, str) and "test_passed" in obj:
        return find_test_passed(parse_result(obj), depth + 1)
    return None


def failure_summary(result):
    if not isinstance(result, dict):
        return ""
    for holder in [result] + [v for v in result.values() if isinstance(v, dict)]:
        for key in ("error", "failure_reason", "reason", "message"):
            if holder.get(key):
                return str(holder[key])[:200]
    return ""


# ------------------------------------------------------------------------ runner
class SuiteRunner:
    def __init__(self, args):
        self.args = args
        self.suite = args.suite
        self.suite_dir = SUITES_DIR / self.suite
        stamp = datetime.datetime.now().strftime("%Y%m%d-%H%M%S")
        self.run_dir = LOGS_DIR / self.suite / stamp
        self.run_dir.mkdir(parents=True, exist_ok=True)
        self.dotenv = load_dotenv(pathlib.Path(args.env_file))
        # Toolkit credentials: the env file, then the process environment over it
        # (CI maps repository secrets into the process environment by name).
        env = {k: v for k, v in self.dotenv.items() if not k.startswith("ELITEA_")}
        for key, value in os.environ.items():
            if not key.startswith("ELITEA_") and value:
                env[key] = value
        self.ts = datetime.datetime.now().strftime("%Y%m%d%H%M%S")
        env.setdefault("TIMESTAMP", self.ts)
        self.vars = Vars(env)
        secret_keys = re.compile(r"(TOKEN|KEY|SECRET|PASSWORD|CONNECTION_STRING)")
        secrets = [v for k, v in env.items() if secret_keys.search(k)] + list(self.dotenv.values())
        secrets.append(os.environ.get("ELITEA_TOKEN", ""))
        self.mask = Masker(secrets)
        self.log = Log(self.run_dir / "run.log", self.mask)
        for key in ("ELITEA_URL", "ELITEA_PROJECT_ID", "ELITEA_TOKEN"):
            if not os.environ.get(key):
                self.fatal(f"{key} is not set")
        self.api = Api(os.environ["ELITEA_URL"], int(os.environ["ELITEA_PROJECT_ID"]),
                       os.environ["ELITEA_TOKEN"], self.mask)
        self.config = yaml.safe_load((self.suite_dir / "pipeline.yaml").read_text())
        # env_mapping gives suite-local names to .env values (e.g. confluence_api_key).
        for key, value in (self.config.get("env_mapping") or {}).items():
            resolved = Vars(self.vars.values)
            value = resolved.sub(str(value)) if value is not None else ""
            if not resolved.missing and value:
                self.vars.values.setdefault(key, value)
        self.created = {"toolkits": [], "apps": [], "conversations": [], "credentials": []}
        self.toolkits_by_name = {}
        self.model = None

    def fatal(self, msg):
        self.log(f"FATAL: {msg}")
        raise SystemExit(2)

    # -------------------------------------------------------------- precheck
    def required_vars(self):
        """Variables a setup step needs that have no default and no value."""
        probe = Vars(self.vars.values)
        for step in self.config.get("setup") or []:
            if step.get("enabled", True) is False:
                continue
            probe.deep(step.get("config") or {})
        # Variables a later setup step saves are not missing.
        saved = {s["key"] for st in self.config.get("setup") or [] for s in st.get("save_to_env") or []}
        return sorted(probe.missing - saved)

    # ---------------------------------------------------------------- setup
    def default_model(self):
        st, body = self.api.call("GET", f"/configurations/models/{self.api.p}?section=llm&include_shared=true",
                                 log=self.log)
        if not ok(st) or not body.get("default_model_name"):
            self.fatal(f"cannot read the default LLM model: {err_text(body)}")
        self.model = {"model_name": body["default_model_name"],
                      "model_project_id": body.get("default_model_project_id")}
        self.log(f"model: {self.model['model_name']} (project {self.model['model_project_id']})")

    def find_credential(self, title):
        st, body = self.api.call(
            "GET", f"/configurations/configurations/{self.api.p}?elitea_title={title}&limit=50", log=self.log)
        rows = body.get("items") or body.get("rows") or [] if isinstance(body, dict) else body or []
        if isinstance(body, dict) and not rows:
            rows = (body.get("project") or {}).get("items") or []
        for row in rows:
            if isinstance(row, dict) and row.get("elitea_title") == title:
                return row
        return None

    def step_configuration(self, cfg):
        ctype, title = cfg["config_type"], cfg["elitea_title"]
        data = {k: v for k, v in (cfg.get("data") or {}).items() if v not in (None, "")}
        existing = self.find_credential(title)
        if existing:
            st, body = self.api.call("PUT", f"/configurations/configuration/{self.api.p}/{existing['id']}",
                                     {"label": existing.get("label") or title, "data": data}, log=self.log)
            action = "updated"
        else:
            st, body = self.api.call("POST", f"/configurations/configurations/{self.api.p}", {
                "type": ctype, "elitea_title": title, "label": title, "shared": False, "data": data},
                log=self.log)
            action = "created"
        if not ok(st):
            raise RuntimeError(f"credential {title} ({ctype}): HTTP {st} {err_text(body)}")
        self.log(f"credential {title} ({ctype}) {action}")
        return body if isinstance(body, dict) else {}

    def find_toolkit(self, name):
        st, body = self.api.call("GET", f"/elitea_core/tools/prompt_lib/{self.api.p}?query={name}&limit=50",
                                 log=self.log)
        rows = (body.get("rows") or body.get("items") or []) if isinstance(body, dict) else body or []
        for row in rows:
            if isinstance(row, dict) and row.get("name") == name:
                return row
        return None

    def step_toolkit(self, step, cfg):
        if step.get("action") != "create_or_update":
            raise RuntimeError(f"unsupported toolkit setup action {step.get('action')!r}")
        config_file = cfg.get("config_file", "")
        path = CONFIGS_DIR / pathlib.Path(config_file).name
        settings = json.loads(path.read_text()) if path.is_file() else {}
        settings = self.vars.deep(settings)
        for key, value in (cfg.get("overrides") or {}).items():
            key = {"space_key": "space"}.get(key, key) if cfg["toolkit_type"] == "confluence" else key
            if key in ("cloud", "active_branch_override"):
                continue
            if value is None:
                settings.pop(key, None)
            else:
                settings[key] = value
        # Credentials must be shared-by-title references in this project.
        for key, value in settings.items():
            if key.endswith("_configuration") and isinstance(value, dict) and "elitea_title" in value:
                value["private"] = True
        name = cfg["toolkit_name"]
        body = {"type": cfg["toolkit_type"], "name": name,
                "description": f"{self.suite} suite toolkit ({RUNNER_TAG})", "settings": settings}
        existing = self.find_toolkit(name)
        if existing:
            st, res = self.api.call("PUT", f"/elitea_core/tool/prompt_lib/{self.api.p}/{existing['id']}",
                                    {**body, "id": existing["id"]}, log=self.log)
            action = "updated"
        else:
            st, res = self.api.call("POST", f"/elitea_core/tools/prompt_lib/{self.api.p}", body, log=self.log)
            action = "created"
        if not ok(st):
            raise RuntimeError(f"toolkit {name} ({cfg['toolkit_type']}): HTTP {st} {err_text(res)}")
        res = res if isinstance(res, dict) and res.get("id") else (existing or {}) | (res or {})
        self.created["toolkits"].append(res["id"])
        self.toolkits_by_name[name] = res["id"]
        self.log(f"toolkit {name} ({cfg['toolkit_type']}) {action}: id={res['id']}")
        return {"id": res["id"], "name": name}

    def step_toolkit_invoke(self, cfg):
        st, res = self.api.call("POST", f"/elitea_core/test_tool/prompt_lib/{self.api.p}/{cfg['toolkit_id']}",
                                {"tool_name": cfg["tool_name"], "tool_params": cfg.get("tool_params") or {}},
                                log=self.log, timeout=180)
        if not ok(st) or (isinstance(res, dict) and res.get("ok") is False):
            raise RuntimeError(f"toolkit_invoke {cfg['tool_name']}: HTTP {st} {err_text(res)}")
        self.log(f"toolkit_invoke {cfg['tool_name']} ok")
        return res

    def setup(self):
        for step in self.config.get("setup") or []:
            if step.get("enabled", True) is False:
                continue
            name, kind = step.get("name", step.get("type")), step.get("type")
            cfg = self.vars.deep(step.get("config") or {})
            self.log(f"setup: {name}")
            try:
                if kind == "configuration":
                    result = self.step_configuration(cfg)
                elif kind == "toolkit":
                    result = self.step_toolkit(step, cfg)
                elif kind == "toolkit_invoke":
                    result = self.step_toolkit_invoke(cfg)
                else:
                    raise RuntimeError(f"unsupported setup step type {kind!r}")
            except RuntimeError as err:
                if step.get("continue_on_error"):
                    self.log(f"setup step failed, continuing: {err}")
                    result = {}
                else:
                    self.fatal(f"setup step '{name}' failed: {err}")
            for save in step.get("save_to_env") or []:
                value = json_path(result, str(save.get("value", "")))
                if value in (None, ""):
                    value = self.vars.sub(str(save.get("default", ""))) or None
                if value is None:
                    self.log(f"  save_to_env {save['key']}: no value")
                    continue
                self.vars.values[save["key"]] = value
                self.log(f"  save_to_env {save['key']}={value}")

    # ------------------------------------------------------------------ tests
    def substitutions(self):
        subs = dict(self.vars.values)
        for key, value in ((self.config.get("execution") or {}).get("substitutions") or {}).items():
            subs[key] = self.vars.sub(str(value))
        subs["DEFAULT_LLM_MODEL"] = self.model["model_name"]
        return Vars(subs)

    def collect_tests(self, wanted):
        execution = self.config.get("execution") or {}
        files = sorted((self.suite_dir / execution.get("test_directory", "tests")).glob("*.yaml"))
        order = execution.get("order") or []
        if order:
            ranked = []
            for pattern in order:
                ranked += [f for f in files if fnmatch.fnmatch(f.name, pattern) and f not in ranked]
            files = ranked + [f for f in files if f not in ranked]
        tests = []
        for path in files:
            doc = yaml.safe_load(path.read_text())
            tests.append((test_id_of(doc, path), path))
        if wanted:
            want = {w.upper() for w in wanted}
            unknown = want - {t.upper() for t, _ in tests}
            if unknown:
                self.fatal(f"unknown test ids: {', '.join(sorted(unknown))}; "
                           f"available: {', '.join(t for t, _ in tests)}")
            tests = [(t, p) for t, p in tests if t.upper() in want]
        return tests

    def build_pipeline(self, path, subs, tlog):
        text = subs.sub(path.read_text())
        unresolved = sorted({m.group(1) for m in VAR_RE.finditer(text) if m.group(2) is None})
        doc = yaml.safe_load(text)
        meta = {k: doc.pop(k, None) for k in ("name", "description", "toolkits")}
        for node in doc.get("nodes") or []:
            if node.get("type") == "toolkit" and node.get("toolkit_name") not in self.toolkits_by_name:
                tlog(f"warning: node {node.get('id')} uses toolkit {node.get('toolkit_name')!r} "
                     f"that this run did not set up")
        if unresolved:
            tlog(f"warning: unresolved variables in test YAML: {', '.join(unresolved)}")
        return meta, yaml.safe_dump(doc, sort_keys=False, allow_unicode=True, width=10_000)

    def stream(self, events_url, timeout, tlog):
        if events_url.startswith("/"):
            events_url = self.api.root + events_url
        for attempt in range(6):
            st, resp = self.api.call("GET", events_url, stream=True, timeout=timeout, log=tlog)
            if st != 429:
                break
            time.sleep(2 + 3 * attempt)  # "event authorization capacity is busy"
        if not ok(st):
            return [], {"type": "error", "code": f"HTTP_{st}", "safe_message": err_text(resp)}
        events, wire, last = [], "", None
        deadline = time.monotonic() + timeout
        try:
            for raw in resp:
                if time.monotonic() > deadline:
                    last = {"type": "timeout", "safe_message": f"no terminal event within {timeout}s"}
                    break
                line = raw.decode(errors="replace").rstrip("\r\n")
                if line.startswith("event:"):
                    wire = line.split(":", 1)[1].strip()
                    continue
                if not line.startswith("data:"):
                    continue
                try:
                    event = json.loads(line.split(":", 1)[1])
                except json.JSONDecodeError:
                    continue
                kind = str(event.get("type") or wire) if isinstance(event, dict) else wire
                if isinstance(event, dict):
                    event.setdefault("type", kind)
                wire = ""
                events.append(event)
                if kind in ("agent_tool_start", "agent_llm_start", "agent_tool_end"):
                    rm = event.get("response_metadata") or {}
                    tlog(f"  event {kind} {rm.get('tool_name') or ''}", echo=False)
                if kind in TERMINAL:
                    last = event
                    break
        except (TimeoutError, OSError) as err:
            last = {"type": "timeout", "safe_message": f"stream read failed: {err}"}
        finally:
            resp.close()
        return events, last

    TRANSIENT = ("MODEL_UNAVAILABLE", "MODEL_REQUEST_REJECTED", "transport_error")

    def run_test_retry(self, test_id, path, subs, timeout):
        """Re-run a test once when it failed on a transient model or transport error (not a test result)."""
        result = self.run_test(test_id, path, subs, timeout)
        if not result["passed"] and any(t in result["reason"] for t in self.TRANSIENT):
            self.log(f"retry {test_id}: transient failure ({result['reason'][:60]})")
            time.sleep(10)
            result = self.run_test(test_id, path, subs, timeout)
        return result

    def run_test(self, test_id, path, subs, timeout):
        tlog = Log(self.run_dir / f"{test_id}.log", self.mask, echo=False)
        started = time.monotonic()
        result = {"id": test_id, "file": path.name, "passed": False, "reason": "", "duration": 0.0}
        try:
            meta, instructions = self.build_pipeline(path, subs, tlog)
            (self.run_dir / f"{test_id}.yaml").write_text(self.mask(instructions))
            result["name"] = meta["name"]
            tlog(f"test {test_id}: {meta['name']}")
            app_name = f"{test_id} {RUNNER_TAG} {self.ts[-6:]}"[:32]
            llm = {**self.model, "temperature": 0.1, "max_tokens": 4096}
            st, app = self.api.call("POST", f"/elitea_core/applications/prompt_lib/{self.api.p}", {
                "name": app_name, "description": (meta.get("description") or "")[:1000],
                "versions": [{"name": "base", "agent_type": "pipeline", "instructions": instructions,
                              "llm_settings": llm, "tags": [{"name": RUNNER_TAG}], "tools": [],
                              "variables": [], "meta": {"step_limit": 100}}]}, log=tlog)
            if not ok(st):
                raise RuntimeError(f"pipeline save refused: HTTP {st} {err_text(app)}")
            app_id, ver_id = app["id"], app["versions"][0]["id"]
            self.created["apps"].append(app_id)
            for tk in meta.get("toolkits") or []:
                tk_id = tk.get("id") if isinstance(tk, dict) else None
                if tk_id in (None, "") or not str(tk_id).isdigit():
                    tk_id = self.toolkits_by_name.get(tk.get("name") if isinstance(tk, dict) else tk)
                if not tk_id:
                    tlog(f"warning: toolkit {tk} has no id; not linked")
                    continue
                st, body = self.api.call("PATCH", f"/elitea_core/tool/prompt_lib/{self.api.p}/{tk_id}", {
                    "entity_id": app_id, "entity_version_id": ver_id, "entity_type": "agent",
                    "has_relation": True}, log=tlog)
                if not ok(st):
                    raise RuntimeError(f"link toolkit {tk_id}: HTTP {st} {err_text(body)}")
            participant = {"entity_name": "application", "entity_meta": {"id": app_id, "project_id": self.api.p},
                           "entity_settings": {"version_id": ver_id}}
            st, conv = self.api.call("POST", f"/elitea_core/conversations/prompt_lib/{self.api.p}", {
                "name": f"{test_id} {RUNNER_TAG} {self.ts}"[:50], "is_private": True,
                "participants": [participant]}, log=tlog)
            if not ok(st):
                raise RuntimeError(f"conversation create: HTTP {st} {err_text(conv)}")
            self.created["conversations"].append(conv["id"])
            parts = [x for x in conv.get("participants") or [] if x.get("entity_name") == "application"]
            if not parts:
                st, added = self.api.call("POST", f"/elitea_core/participants/prompt_lib/{self.api.p}/{conv['id']}",
                                          [participant], log=tlog)
                parts = [x for x in (added if isinstance(added, list) else [added] if added else [])
                         if isinstance(x, dict) and x.get("entity_name") == "application"]
            if not parts:
                raise RuntimeError("pipeline participant missing in the conversation")
            st, start = self.api.call(
                "POST", f"/elitea_core/messages/prompt_lib/{self.api.p}/{conv['uuid']}"
                        f"?execution_contract=agent.execute.application.v1",
                {"project_id": self.api.p, "conversation_uuid": conv["uuid"], "participant_id": parts[0]["id"],
                 "question_id": str(uuid.uuid4()), "interaction_uuid": str(uuid.uuid4()),
                 "payload": {"user_input": "run"}, "user_input": "run"}, log=tlog)
            if not ok(st) or not isinstance(start, dict) or not start.get("events_url"):
                raise RuntimeError(f"turn start: HTTP {st} {err_text(start)}")
            events, last = self.stream(start["events_url"], timeout, tlog)
            (self.run_dir / f"{test_id}.events.json").write_text(self.mask(json.dumps(events, indent=1)))
            kind = (last or {}).get("type")
            if kind != "pipeline_finish":
                code = (last or {}).get("code") or kind or "NO_TERMINAL_EVENT"
                message = (last or {}).get("safe_message") or (last or {}).get("content") or ""
                if kind == "agent_node_recovery_required":
                    rec = ((last.get("response_metadata") or {}).get("node_recovery_required_v1") or {})
                    code = "NODE_RECOVERY_REQUIRED"
                    message = f"node {rec.get('node_id') or rec.get('node')} failure_class={rec.get('failure_class')}"
                if kind == "agent_hitl_interrupt":
                    hi = ((last.get("response_metadata") or {}).get("hitl_interrupt") or {})
                    code = "HITL_APPROVAL_REQUIRED"
                    message = f"platform approval gate on {hi.get('action_label')} (source={(hi.get('approval_rule') or {}).get('source')})"
                raise RuntimeError(f"{code}: {message}".strip(": "))
            final = parse_result(last.get("content"))
            if final is None:
                st, msgs = self.api.call("GET", f"/elitea_core/messages/prompt_lib/{self.api.p}/{conv['uuid']}",
                                         log=tlog)
                (self.run_dir / f"{test_id}.messages.json").write_text(self.mask(json.dumps(msgs, indent=1)))
                final = find_result_in_messages(msgs)
            passed = find_test_passed(final) if final is not None else None
            tlog(f"final result: {json.dumps(final)[:4000] if final is not None else last.get('content')!r}")
            result["passed"] = passed is True
            if passed is None:
                result["reason"] = "no test_passed in the final result"
            elif not passed:
                result["reason"] = "test_passed=false" + (f" ({failure_summary(final)})"
                                                          if failure_summary(final) else "")
        except RuntimeError as err:
            result["reason"] = str(err)[:300]
        except Exception as err:  # noqa: BLE001 - report, never crash the suite
            result["reason"] = f"runner error: {type(err).__name__}: {err}"[:300]
        result["duration"] = round(time.monotonic() - started, 1)
        tlog(f"{'PASS' if result['passed'] else 'FAIL'} {result['reason']}")
        tlog.close()
        self.log(f"{'PASS' if result['passed'] else 'FAIL'} {test_id} ({result['duration']}s)"
                 + (f" - {result['reason']}" if result["reason"] else ""))
        return result

    # ---------------------------------------------------------------- cleanup
    def cleanup(self):
        if self.args.keep:
            self.log(f"--keep: leaving {json.dumps(self.created)}")
            return
        p = self.api.p
        for conv in self.created["conversations"]:
            self.api.call("DELETE", f"/elitea_core/conversation/prompt_lib/{p}/{conv}", log=self.log)
        for app in self.created["apps"]:
            self.api.call("DELETE", f"/elitea_core/application/prompt_lib/{p}/{app}", log=self.log)
        for tk in [] if self.args.keep_toolkits else self.created["toolkits"]:
            self.api.call("DELETE", f"/elitea_core/tool/prompt_lib/{p}/{tk}", log=self.log)
        self.log(f"cleanup: {len(self.created['conversations'])} conversations, {len(self.created['apps'])} "
                 f"pipelines, {len(self.created['toolkits'])} toolkits deleted (credentials kept)")

    # -------------------------------------------------------------------- main
    def run(self):
        self.log(f"suite {self.suite} -> {self.api.root} project {self.api.p}; logs {self.run_dir}")
        tests = self.collect_tests(self.args.tests)
        missing = self.required_vars()
        if missing:
            self.fatal(f"missing variables (set them in {self.args.env_file}): {', '.join(missing)}")
        self.default_model()
        results = []
        try:
            self.setup()
            subs = self.substitutions()
            settings = (self.config.get("execution") or {}).get("settings") or {}
            timeout = self.args.timeout or int(settings.get("timeout") or 300)
            parallel = max(1, self.args.parallel or int(settings.get("parallel") or 1))
            self.log(f"running {len(tests)} tests (parallel={parallel}, timeout={timeout}s)")
            with concurrent.futures.ThreadPoolExecutor(parallel) as pool:
                futures = [pool.submit(self.run_test_retry, tid, path, subs, timeout) for tid, path in tests]
                results = [f.result() for f in futures]
        finally:
            self.cleanup()
        return results


def find_result_in_messages(msgs):
    rows = msgs if isinstance(msgs, list) else (msgs or {}).get("rows") or (msgs or {}).get("items") or []
    for row in reversed(rows):
        texts = []
        if isinstance(row, dict):
            texts.append(row.get("content"))
            for item in row.get("message_items") or row.get("items") or []:
                if isinstance(item, dict):
                    texts.append(item.get("item_details", {}).get("content") if isinstance(
                        item.get("item_details"), dict) else item.get("content"))
        for text in texts:
            parsed = parse_result(text)
            if parsed is not None:
                return parsed
    return None


def write_junit(path, suite, results):
    import xml.etree.ElementTree as ET
    failures = sum(not r["passed"] for r in results)
    root = ET.Element("testsuite", name=f"pipeline-suites.{suite}", tests=str(len(results)),
                      failures=str(failures), time=str(round(sum(r["duration"] for r in results), 1)))
    for r in results:
        case = ET.SubElement(root, "testcase", classname=f"pipeline-suites.{suite}",
                             name=f"{r['id']} {r.get('name') or r['file']}"[:200], time=str(r["duration"]))
        if not r["passed"]:
            ET.SubElement(case, "failure", message=r["reason"][:300]).text = r["reason"]
    pathlib.Path(path).parent.mkdir(parents=True, exist_ok=True)
    ET.ElementTree(root).write(path, encoding="utf-8", xml_declaration=True)


def append_report(path, suite, results):
    passed = sum(r["passed"] for r in results)
    failed = [r["id"] for r in results if not r["passed"]]
    line = (f"{datetime.datetime.now():%Y-%m-%d %H:%M} | {suite} | passed={passed} failed={len(failed)} "
            f"total={len(results)}" + (f" | failed: {','.join(failed)}" if failed else ""))
    with open(path, "a", encoding="utf-8") as fh:
        fh.write(line + "\n")
    return line


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("suite", help="suite folder name under suites/")
    parser.add_argument("tests", nargs="*", help="optional test ids, e.g. GH01 GH07")
    parser.add_argument("--report", help="append a one-line summary to this file")
    parser.add_argument("--keep", action="store_true", help="do not delete created pipelines/toolkits")
    parser.add_argument("--keep-toolkits", action="store_true",
                        help="delete pipelines but keep toolkits (for tools/tt.py debugging)")
    parser.add_argument("--timeout", type=int, help="per-test timeout in seconds (default from suite)")
    parser.add_argument("--parallel", type=int, help="tests at once (default from suite settings)")
    parser.add_argument("--junit", help="write a JUnit XML report to this file")
    parser.add_argument("--env-file", default=str(DEFAULT_ENV_FILE), help="credentials .env file")
    args = parser.parse_args()
    if not (SUITES_DIR / args.suite / "pipeline.yaml").is_file():
        available = sorted(p.name for p in SUITES_DIR.iterdir() if (p / "pipeline.yaml").is_file())
        print(f"unknown suite {args.suite!r}; available: {', '.join(available)}", file=sys.stderr)
        return 2
    runner = SuiteRunner(args)
    try:
        results = runner.run()
    except SystemExit as stop:
        if args.report:
            with open(args.report, "a", encoding="utf-8") as fh:
                fh.write(f"{datetime.datetime.now():%Y-%m-%d %H:%M} | {args.suite} | SETUP FAILED "
                         f"(see {runner.run_dir / 'run.log'})\n")
        return stop.code if isinstance(stop.code, int) else 2
    (runner.run_dir / "results.json").write_text(json.dumps(results, indent=1))
    passed = sum(r["passed"] for r in results)
    runner.log(f"summary: passed={passed} failed={len(results) - passed} total={len(results)}")
    for r in results:
        if not r["passed"]:
            runner.log(f"  FAILED {r['id']}: {r['reason']}")
    if args.report:
        runner.log(f"report: {append_report(args.report, args.suite, results)}")
    if args.junit:
        write_junit(args.junit, args.suite, results)
        runner.log(f"junit: {args.junit}")
    runner.log(f"logs: {runner.run_dir}")
    runner.log.close()
    return 0 if results and passed == len(results) else 1


if __name__ == "__main__":
    sys.exit(main())
