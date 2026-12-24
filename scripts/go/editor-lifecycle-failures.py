#!/usr/bin/env python3
"""Print the failed tests of a `go test -json` log with the output they wrote.

Used by editor-lifecycle-postgres.sh when the run fails, so the log of the CI job
names the failures and their messages (the JSON file is only an artifact).
"""
import collections
import json
import sys

MAX_LINES_PER_TEST = 60


def main(path):
    output = collections.defaultdict(list)
    failed = []
    build_output = []
    with open(path, encoding="utf-8", errors="replace") as handle:
        for raw in handle:
            try:
                event = json.loads(raw)
            except ValueError:
                build_output.append(raw.rstrip("\n"))
                continue
            test = event.get("Test")
            key = (event.get("Package", ""), test or "")
            action = event.get("Action")
            if action == "output":
                output[key].append(event.get("Output", "").rstrip("\n"))
            elif action == "fail":
                failed.append(key)
    if not failed and not build_output:
        print("editor lifecycle: the log holds no failed test (see the stderr below)")
        return 0
    print("--- failed tests ---")
    for package, test in failed:
        if not test:
            continue
        print("FAIL %s %s" % (package, test))
        lines = [l for l in output[(package, test)] if l.strip()]
        for line in lines[-MAX_LINES_PER_TEST:]:
            print("    " + line)
    for package, test in failed:
        if test:
            continue
        lines = [l for l in output[(package, "")] if l.strip()]
        print("FAIL package %s" % package)
        for line in lines[-MAX_LINES_PER_TEST:]:
            print("    " + line)
    for line in build_output[-MAX_LINES_PER_TEST:]:
        print("    " + line)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1]))
