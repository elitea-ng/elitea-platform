package pgtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The converted database.
//
// The gateway shares its database with elitea-main, and elitea-main writes it in
// the form a deployment has after the upgrade: every project, agent, toolkit and
// skill id is a GUID, and a budget scope id of a project is the GUID text. A
// test that builds that schema from the migration files alone gets the form
// before the conversion, which the product never writes.
//
// elitea-main already owns the one way to make the converted schema
// (internal/infra/db/dbtest: the migrations, then the conversion in place as a
// fresh install does it, kept as a template database on the server). This
// module cannot import that package (it is internal to another module), so the
// tests call a small command of it, templatectl, which makes sure the template
// exists and creates one database from it.

// convertedError marks a failure of the converted template itself: a test must
// fail on it, not skip.
type convertedError struct{ err error }

func (e *convertedError) Error() string { return e.err.Error() }
func (e *convertedError) Unwrap() error { return e.err }

// Converted is Database with the converted schema of elitea-main: an owner
// connection to a copy of the converted template, with every shared migration
// (the gateway schema included) already applied. The first call in a process
// builds the command; the first call on a server builds the template (a few
// seconds to a minute), later calls copy it in a fraction of a second.
func Converted(t testing.TB, prefix string, maxConns int32) *pgxpool.Pool {
	t.Helper()
	return create(t, prefix, maxConns, func(_ context.Context, _ *pgxpool.Pool, name, _ string) error {
		// The build of the command and of the template can take minutes, so it
		// has a deadline of its own, not the minute of the connection.
		ctx, cancel := context.WithTimeout(context.Background(), buildDeadline)
		defer cancel()
		binary, err := buildTemplateCommand(ctx)
		if err != nil {
			return &convertedError{err}
		}
		command := exec.CommandContext(ctx, binary, name)
		command.Env = os.Environ()
		var output bytes.Buffer
		command.Stdout, command.Stderr = &output, &output
		if err := command.Run(); err != nil {
			return &convertedError{fmt.Errorf("make the converted database: %w\n%s", err, tail(output.String(), 6000))}
		}
		return nil
	})
}

var (
	commandOnce sync.Once
	commandPath string
	commandErr  error
)

// buildDeadline bounds the build of the command and of the converted template.
const buildDeadline = 15 * time.Minute

// templateCommand is the package of the command, relative to elitea-main.
const templateCommand = "./internal/infra/db/dbtest/templatectl"

// buildTemplateCommand builds templatectl once for each process. The Go build
// cache makes the later builds short; the binary is replaced by rename, so a
// process that runs the old one is not disturbed.
func buildTemplateCommand(ctx context.Context) (string, error) {
	commandOnce.Do(func() {
		_, file, _, ok := runtime.Caller(0)
		if !ok {
			commandErr = errors.New("cannot find the source of pgtest")
			return
		}
		// .../services/elitea-llm-gateway/internal/pgtest/converted.go
		main := filepath.Join(filepath.Dir(file), "..", "..", "..", "elitea-main")
		if _, err := os.Stat(filepath.Join(main, "go.mod")); err != nil {
			commandErr = fmt.Errorf("the elitea-main sources are not at %s: %w", main, err)
			return
		}
		directory := filepath.Join(os.TempDir(), fmt.Sprintf("elitea-gateway-pgtest-%d", os.Getuid()))
		if err := os.MkdirAll(directory, 0o700); err != nil {
			commandErr = err
			return
		}
		binary := filepath.Join(directory, "templatectl")
		partial := fmt.Sprintf("%s.%d.part", binary, os.Getpid())
		defer func() { _ = os.Remove(partial) }()
		goTool, err := exec.LookPath("go")
		if err != nil {
			commandErr = fmt.Errorf("the go command is not on PATH: %w", err)
			return
		}
		command := exec.CommandContext(ctx, goTool, "build", "-o", partial, templateCommand)
		command.Dir = main
		command.Env = withoutTestFlags(os.Environ())
		if output, err := command.CombinedOutput(); err != nil {
			commandErr = fmt.Errorf("build %s: %w\n%s", templateCommand, err, tail(string(output), 6000))
			return
		}
		if err := os.Rename(partial, binary); err != nil {
			commandErr = err
			return
		}
		commandPath = binary
	})
	return commandPath, commandErr
}

var heavyFlag = regexp.MustCompile(`^-(race|cover|covermode|coverpkg|msan|asan)(=.*)?$`)

// withoutTestFlags drops the flags of a test run from GOFLAGS: the command is a
// helper, and a race or coverage build of it only costs time.
func withoutTestFlags(environment []string) []string {
	out := make([]string, 0, len(environment))
	for _, entry := range environment {
		name, value, found := strings.Cut(entry, "=")
		if found && name == "GOFLAGS" {
			var kept []string
			for _, flag := range strings.Fields(value) {
				if !heavyFlag.MatchString(flag) {
					kept = append(kept, flag)
				}
			}
			entry = "GOFLAGS=" + strings.Join(kept, " ")
		}
		out = append(out, entry)
	}
	return out
}

func tail(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return "..." + text[len(text)-limit:]
}
