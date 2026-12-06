// node --test scripts/ci/check-grpc-trace.test.mjs (run by no-binaries.yml)
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';

import { ALLOWLIST, blankComments, check, goFiles, problemsIn, workModules } from './check-grpc-trace.mjs';

const REPO = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');

const SERVER_WITH = `package a

func build() *grpc.Server {
	options := []grpc.ServerOption{grpctrace.ServerOption()}
	return grpc.NewServer(options...)
}
`;

test('the repository passes: every go.work server and client carries the option', () => {
  assert.deepEqual(check(REPO), []);
});

test('a server or client without the option fails, naming the file and line', () => {
  const text = `package a

func serve() {
	server := grpc.NewServer(grpc.Creds(creds))
	conn, _ := grpc.NewClient(target, grpc.WithTransportCredentials(creds))
	_ = conn
	_ = server
}
`;
  assert.deepEqual(problemsIn('svc/a.go', text), [
    'svc/a.go:4: a gRPC server is built without grpctrace.ServerOption() (libs/go/observability/grpctrace)',
    'svc/a.go:5: a gRPC client is built without grpctrace.ClientOption() (libs/go/observability/grpctrace)',
  ]);
});

test('the option anywhere in the same function passes', () => {
  assert.deepEqual(problemsIn('svc/a.go', SERVER_WITH), []);
  const client = `package a

func dial() {
	conn, err := grpc.NewClient(target,
		grpc.WithTransportCredentials(creds),
		grpctrace.ClientOption(),
	)
}
`;
  assert.deepEqual(problemsIn('svc/a.go', client), []);
});

test('the option in another function does not count', () => {
  const text = `package a

func options() []grpc.ServerOption {
	return []grpc.ServerOption{grpctrace.ServerOption()}
}

func build() *grpc.Server {
	return grpc.NewServer(grpc.Creds(creds))
}
`;
  assert.equal(problemsIn('svc/a.go', text).length, 1);
});

test('a comment naming the option does not count, and a commented-out construction is not one', () => {
  const text = `package a

func build() *grpc.Server {
	// grpctrace.ServerOption() would go here
	/* grpctrace.ServerOption() */
	return grpc.NewServer()
}

// grpc.NewClient(target) is how a client is built.
`;
  assert.equal(problemsIn('svc/a.go', text).length, 1);
  assert.equal(blankComments('a // b\nc').length, 'a // b\nc'.length);
  assert.equal(blankComments('s := "// not a comment"'), 's := "// not a comment"');
});

test('the deprecated Dial and DialContext are clients too', () => {
  const text = `package a

func dial() {
	grpc.Dial(target)
	grpc.DialContext(ctx, target)
}
`;
  assert.equal(problemsIn('svc/a.go', text).length, 2);
});

test('test files, testdata and nested modules are not read; go.work use lines are', () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'grpc-trace-'));
  try {
    const write = (rel, text) => {
      fs.mkdirSync(path.dirname(path.join(dir, rel)), { recursive: true });
      fs.writeFileSync(path.join(dir, rel), text);
    };
    write('svc/go.mod', 'module svc\n');
    write('svc/a.go', SERVER_WITH);
    write('svc/a_test.go', 'package a\nfunc x() { grpc.NewServer() }\n');
    write('svc/testdata/s.go', 'package s\nfunc x() { grpc.NewServer() }\n');
    write('svc/inner/go.mod', 'module inner\n');
    write('svc/inner/b.go', 'package b\nfunc x() { grpc.NewServer() }\n');
    assert.deepEqual(goFiles(dir, 'svc'), ['svc/a.go']);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
  assert.deepEqual(workModules('go 1.26\n\nuse (\n\t./a\n\t./b // note\n)\n\nuse ./c\n'), ['a', 'b', 'c']);
});

test('every allowlisted file exists and states a reason', () => {
  for (const [file, reason] of ALLOWLIST) {
    assert.ok(fs.existsSync(path.join(REPO, file)), `${file} does not exist`);
    assert.ok(reason.length > 10, `${file} has no reason`);
  }
});
