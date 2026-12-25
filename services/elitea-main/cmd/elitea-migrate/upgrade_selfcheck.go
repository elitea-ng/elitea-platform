package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

func init() {
	factories.Check = func(e *upgradeEnv) (upgrade.SelfCheck, error) {
		return &selfCheck{environ: os.Environ, binary: mainBinary}, nil
	}
}

// mainBinaryName is the server that the check starts. The image of the platform
// holds it beside elitea-migrate (services/elitea-main/Containerfile).
const mainBinaryName = "elitea-main"

// Output limits of the child: its answer is a few lines, and what it logs is
// kept only to tell why it failed.
const (
	selfCheckOutputLimit = 1 << 20
	selfCheckLogLines    = 12
	selfCheckLineLimit   = 500
)

// selfCheck is upgrade.SelfCheck (B6.8). It starts "elitea-main selfcheck" as a
// child process on the converted copy: the real composition root of the new
// server, built by the same code that serves, with a fixed list of calls through
// its router (cmd/elitea-main/selfcheck.go). It is a child process because the
// server is its own program, and because a failed start (a panic, an exit) must
// not take the upgrade job with it.
type selfCheck struct {
	environ func() []string
	binary  func() (string, error)
	// command makes the child. Tests replace it.
	command func(ctx context.Context, path string) *exec.Cmd
}

// mainBinary finds elitea-main: beside this program first, then on the path.
func mainBinary() (string, error) {
	if self, err := os.Executable(); err == nil {
		beside := filepath.Join(filepath.Dir(self), mainBinaryName)
		if info, err := os.Stat(beside); err == nil && !info.IsDir() {
			return beside, nil
		}
	}
	if path, err := exec.LookPath(mainBinaryName); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("%s is not beside elitea-migrate and not on the path: the image must hold both", mainBinaryName)
}

// Run is the check. It fails when the child cannot start, ends with an error, or
// reports a call that failed.
func (c *selfCheck) Run(ctx context.Context, env upgrade.Env) error {
	path, err := c.binary()
	if err != nil {
		return err
	}
	childEnv, err := selfCheckEnvironment(c.environ(), env.Run.Databases)
	if err != nil {
		return err
	}
	command := c.command
	if command == nil {
		command = func(ctx context.Context, path string) *exec.Cmd { return exec.CommandContext(ctx, path, "selfcheck") }
	}
	cmd := command(ctx, path)
	cmd.Env = childEnv
	var stdout, stderr limitedBuffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	env.Log.InfoContext(ctx, "self-check: the new server starts against the copy")
	runErr := cmd.Run()

	results := parseSelfCheck(stdout.Bytes())
	failed := 0
	for _, r := range results {
		if r.OK {
			env.Log.InfoContext(ctx, "self-check call passed", "check", r.Check)
			continue
		}
		failed++
		env.Log.ErrorContext(ctx, "self-check call failed", "check", r.Check, "detail", clip(r.Detail, selfCheckLineLimit))
	}
	if runErr == nil && failed == 0 && len(results) > 0 {
		env.Log.InfoContext(ctx, "self-check passed", "calls", len(results))
		return nil
	}
	for _, line := range lastLines(stderr.Bytes(), selfCheckLogLines) {
		env.Log.ErrorContext(ctx, "self-check: the new server said", "line", clip(line, selfCheckLineLimit))
	}
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("self-check: stopped: %w", context.Cause(ctx))
	case failed > 0:
		return fmt.Errorf("self-check: %d of %d calls failed on the converted copy", failed, len(results))
	case runErr != nil:
		return fmt.Errorf("self-check: the new server did not stand on the converted copy: %s", exitText(runErr))
	}
	return errors.New("self-check: the new server reported no result")
}

func exitText(err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return fmt.Sprintf("it ended with exit code %d", ee.ExitCode())
	}
	return err.Error()
}

// selfCheckResult is a line of the child's answer.
type selfCheckResult struct {
	Check  string `json:"check"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

func parseSelfCheck(out []byte) []selfCheckResult {
	var results []selfCheckResult
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var r selfCheckResult
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.Check != "" {
			results = append(results, r)
		}
	}
	return results
}

func lastLines(b []byte, n int) []string {
	var lines []string
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// limitedBuffer keeps the start of what a child writes and drops the rest.
type limitedBuffer struct{ buf bytes.Buffer }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := selfCheckOutputLimit - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte { return b.buf.Bytes() }

var _ io.Writer = (*limitedBuffer)(nil)

// What the child must not reach: the other services and the outside world. The
// check starts the server without its runtime plane, without the live-update
// bus, the command and counter streams, the vector store, the audit export and
// the object store, so that nothing but the copy can be changed. The rest of
// the environment is the server's own: the keys, the authentication document,
// the settings that the boot reads.
var (
	selfCheckDropPrefixes = []string{
		"ELITEA_RUNTIME_", "ELITEA_EVENTS_NATS_", "GATEWAY_NATS_", "ELITEA_VECTOR_",
		"ELITEA_AUDIT_EXPORT_", "ELITEA_UPGRADE_", "OTEL_EXPORTER_", "ELITEA_ARTIFACT",
		// The mail and web-push senders run in the background of the server.
		"SMTP_", "ELITEA_WEB_PUSH",
		// The LLM gateway: with no address the server composes without it (each
		// consumer reports that posture), and the check makes no model call that
		// costs money. The identity and certificate settings go with it.
		"LLM_GATEWAY", "GATEWAY_IDENTITY_",
		// The wiki and the graph service hold data of their own, and the server
		// deletes there in the background.
		"ELITEA_DEEPWIKI_", "ELITEA_INVENTORY_",
	}
	selfCheckDropSuffixes = []string{"_SERVICE_CLIENTS", "_AUDIT_CLIENTS", "_INTROSPECTION_CLIENTS"}
	selfCheckSet          = map[string]string{
		"ELITEA_RUNTIME_ENABLED":   "false",
		"ELITEA_ARTIFACTS_ENABLED": "false",
		"ELITEA_DEEPWIKI_ENABLED":  "false",
		"ELITEA_INVENTORY_ENABLED": "false",
		"OTEL_SDK_DISABLED":        "true",
		"ELITEA_EMAIL_SUPPRESS":    "true",
	}
)

func dropFromSelfCheck(name string) bool {
	// The admin DSN opens every database of the server: the child never gets it.
	if name == envUpgradeAdminAlt {
		return true
	}
	for _, p := range selfCheckDropPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	for _, s := range selfCheckDropSuffixes {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	return false
}

// selfCheckEnvironment is the environment of the child: the one of the job with
// the outside removed (see above) and every address of an original database
// replaced by the address of its copy. The PostgreSQL password stays in the
// child's environment and nowhere else; no error holds a DSN.
func selfCheckEnvironment(parent []string, databases []upgrade.Database) ([]string, error) {
	copies := map[string]string{}
	for _, d := range databases {
		copies[d.Name] = d.CopyName()
	}
	var out []string
	for _, kv := range parent {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || dropFromSelfCheck(name) {
			continue
		}
		if _, set := selfCheckSet[name]; set {
			continue
		}
		if repointed, changed, err := repointDSN(value, copies); err != nil {
			return nil, fmt.Errorf("%w: %s is a PostgreSQL URL that cannot be read", upgrade.ErrUsage, name)
		} else if changed {
			value = repointed
		}
		out = append(out, name+"="+value)
	}
	for name, value := range selfCheckSet {
		out = append(out, name+"="+value)
	}
	return out, nil
}

// repointDSN replaces the database of a PostgreSQL URL by its copy when the
// database is one of the originals. Any other value is left as it is.
func repointDSN(value string, copies map[string]string) (string, bool, error) {
	if !strings.HasPrefix(value, "postgres://") && !strings.HasPrefix(value, "postgresql://") {
		return value, false, nil
	}
	u, err := url.Parse(value)
	if err != nil {
		return "", false, errors.New("not a URL")
	}
	name := strings.TrimPrefix(u.Path, "/")
	copyName, ok := copies[name]
	if !ok {
		return value, false, nil
	}
	u.Path = "/" + copyName
	u.RawPath = ""
	return u.String(), true, nil
}
