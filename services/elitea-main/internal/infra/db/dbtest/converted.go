package dbtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The converted catalog.
//
// A converted database is what a fresh install of the upgrade program makes: the
// legacy-era schema and every migration on an empty database, then the
// conversion in place (internal/guidswitch), so that every project, chat,
// agent, version, toolkit and skill id is a GUID. The conversion lives in
// internal/guidswitch, which imports internal/infra/db/repos, so this package
// cannot import it: the tests of repos would then import themselves. The
// conversion is therefore a command of its own (templateconv) that this package
// builds with the Go toolchain and runs once for each fingerprint, on a scratch
// database that becomes the template (EnsureTemplate keeps it on the server for
// every later test process).
//
// The fingerprint covers the migrations (their checksums), the list of id
// columns, the legacy-era schema, and the source files of every package whose
// code decides the converted catalog, so a change to the conversion makes a new
// template and a stale one is never used.

// convertedBuildDeadline bounds the build of a converted template: a cold build
// of the command, the migrations and the conversion. It happens once for each
// fingerprint on a server.
const convertedBuildDeadline = 15 * time.Minute

// convertedPackage is the command that converts the scratch database.
const convertedPackage = "./internal/infra/db/dbtest/templateconv"

// convertedSources are the directories (relative to the module) whose source
// files decide the converted catalog. The migrations are covered by their
// checksums and the list of id columns by its bytes.
var convertedSources = []string{
	"internal/guidswitch",
	"internal/guids",
	"internal/guidswitchstores",
	"internal/infra/db/migrate",
	"internal/infra/db/migrations",
	"internal/infra/db/dbtest/templateconv",
	"../../libs/go/tenantschema",
}

// moduleDir is the directory of the elitea-main module, found from this file.
func moduleDir() (string, error) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("dbtest: cannot find the source of the package")
	}
	dir := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		return "", fmt.Errorf("dbtest: the module sources are not at %s (a converted template needs them to build the conversion): %w", dir, err)
	}
	return dir, nil
}

// convertedMaterial is the part of the fingerprint that belongs to the
// conversion. The Spec adds the migrations of the history itself.
func convertedMaterial() (string, error) {
	module, err := moduleDir()
	if err != nil {
		return "", err
	}
	// The history: the checksums of every migration that the command applies.
	spec := Spec{Files: platformmigrations.Files, Seed: bootstrapschema.Initial}
	history, err := spec.historyMaterial()
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	hash.Write(platformmigrations.IDColumns)
	hash.Write([]byte(bootstrapschema.Initial))
	for _, relative := range convertedSources {
		root := filepath.Join(module, relative)
		var files []string
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name := entry.Name()
			if entry.IsDir() {
				// The nested commands of other stories are not part of the catalog.
				return nil
			}
			if strings.HasSuffix(name, "_test.go") {
				return nil
			}
			if strings.HasSuffix(name, ".go") || strings.HasSuffix(name, ".sql") || strings.HasSuffix(name, ".json") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return "", fmt.Errorf("dbtest: read the conversion sources %s: %w", relative, err)
		}
		sort.Strings(files)
		for _, path := range files {
			content, err := os.ReadFile(path)
			if err != nil {
				return "", fmt.Errorf("dbtest: read %s: %w", path, err)
			}
			rel, _ := filepath.Rel(module, path)
			_, _ = fmt.Fprintf(hash, "%s %d\n", filepath.ToSlash(rel), len(content))
			hash.Write(content)
		}
	}
	return history + "sources " + hex.EncodeToString(hash.Sum(nil)) + "\n", nil
}

// BuildConverted fills the empty database name, which exists on the server of
// adminPool, with the converted catalog, the way EnsureTemplate does for a
// template. A test that compares a copy of the template with an independent
// build calls it; a test that needs a database calls New.
func BuildConverted(ctx context.Context, adminPool *pgxpool.Pool, name string) error {
	return applyConverted(ctx, adminPool, name, ConvertedSpec())
}

// applyConverted fills the scratch database: the command runs the migrations
// and the conversion, then the naive clock probe goes on.
func applyConverted(ctx context.Context, adminPool *pgxpool.Pool, scratchName string, spec Spec) error {
	binary, err := buildConverter(ctx)
	if err != nil {
		return err
	}
	dsn, err := databaseDSN(adminPool.Config().ConnString(), scratchName)
	if err != nil {
		return err
	}
	command := exec.CommandContext(ctx, binary)
	command.Env = append(os.Environ(), "DATABASE_URL="+dsn)
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	if err := command.Run(); err != nil {
		return fmt.Errorf("dbtest: convert the template database: %w\n%s", err, tail(output.String(), 8000))
	}
	if spec.WithoutNaiveClockProbe {
		return nil
	}
	config := adminPool.Config().Copy()
	config.ConnConfig.Database = scratchName
	config.MinConns, config.MaxConns = 0, 2
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return fmt.Errorf("dbtest: open template build database: %w", err)
	}
	defer pool.Close()
	return InstallNaiveClockProbe(ctx, pool)
}

func tail(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return "..." + text[len(text)-limit:]
}

// buildConverter builds the conversion command into the temporary directory,
// once for each fingerprint of its sources, and returns the path.
func buildConverter(ctx context.Context) (string, error) {
	module, err := moduleDir()
	if err != nil {
		return "", err
	}
	material, err := convertedMaterial()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(material))
	directory := filepath.Join(os.TempDir(), fmt.Sprintf("elitea-dbtest-%d", os.Getuid()))
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", fmt.Errorf("dbtest: %w", err)
	}
	binary := filepath.Join(directory, "templateconv-"+hex.EncodeToString(sum[:8]))
	if _, err := os.Stat(binary); err == nil {
		return binary, nil
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		return "", fmt.Errorf("the go command is not on PATH: %w", err)
	}
	partial := fmt.Sprintf("%s.%d.part", binary, os.Getpid())
	defer func() { _ = os.Remove(partial) }()
	command := exec.CommandContext(ctx, goTool, "build", "-o", partial, convertedPackage)
	command.Dir = module
	command.Env = buildEnvironment(os.Environ())
	if output, err := command.CombinedOutput(); err != nil {
		return "", fmt.Errorf("dbtest: build the conversion command (%s): %w\n%s", convertedPackage, err, tail(string(output), 8000))
	}
	if err := os.Rename(partial, binary); err != nil {
		return "", fmt.Errorf("dbtest: keep the conversion command: %w", err)
	}
	return binary, nil
}

var heavyFlag = regexp.MustCompile(`^-(race|cover|covermode|coverpkg|msan|asan)(=.*)?$`)

// buildEnvironment drops the flags of a test run from GOFLAGS: the command is a
// helper, and a race or coverage build of it only costs time.
func buildEnvironment(environment []string) []string {
	var out []string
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

var databaseKeyword = regexp.MustCompile(`(^|\s)dbname\s*=\s*('[^']*'|\S+)`)

// databaseDSN is the connection string of the admin pool with another database
// name, in the form the string already has (URL or keywords).
func databaseDSN(connString, database string) (string, error) {
	if strings.HasPrefix(connString, "postgres://") || strings.HasPrefix(connString, "postgresql://") {
		parsed, err := url.Parse(connString)
		if err != nil {
			return "", errors.New("dbtest: the admin connection string is not a URL")
		}
		parsed.Path = "/" + database
		parsed.RawPath = ""
		return parsed.String(), nil
	}
	replacement := "${1}dbname=" + database
	if databaseKeyword.MatchString(connString) {
		return databaseKeyword.ReplaceAllString(connString, replacement), nil
	}
	return connString + " dbname=" + database, nil
}
