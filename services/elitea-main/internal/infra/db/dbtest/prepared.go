package dbtest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Copies made ahead of the test that takes them.
//
// A serial package waits for each copy and each drop, about 0.2 s together. In
// a package with thousands of tests that is most of its time, and the server
// is idle while a test runs. Run makes the next copies during that time. Every
// test still gets a database of its own that no other test has seen.
const (
	// prepareWorkers is the number of copies that are made at the same time.
	prepareWorkers = 3
	// readyCopies is the number of finished copies that wait for a test.
	readyCopies = 3
	// dropWorkers is the number of databases that are dropped at the same time.
	dropWorkers = 2
	// waitingDrops bounds the databases that wait for their drop, and with them
	// the disk space. A test that ends when the queue is full waits.
	waitingDrops = 4
	// copyDeadline bounds one copy or one drop.
	copyDeadline = time.Minute
)

// activePreparer is the preparer of the process, or nil without Run.
var activePreparer atomic.Pointer[preparer]

// databaseSequence keeps two names apart that are made in the same nanosecond.
var databaseSequence atomic.Int64

func newDatabaseName() string {
	return fmt.Sprintf("elitea_it_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), databaseSequence.Add(1))
}

// Run runs the tests of a package that calls New very often. Call it from
// TestMain:
//
//	func TestMain(m *testing.M) { os.Exit(dbtest.Run(m)) }
//
// It returns the exit code. A database that cannot be dropped fails the run,
// as it fails the test without Run.
func Run(m *testing.M) int {
	server := ServerURL()
	if server == "" {
		return m.Run()
	}
	p, err := newPreparer(server)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "dbtest: %v\n", err)
		return 1
	}
	activePreparer.Store(p)
	code := m.Run()
	activePreparer.Store(nil)
	if err := p.close(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "dbtest: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	return code
}

type preparedCopy struct {
	name string
	err  error
}

type preparer struct {
	admin *pgxpool.Pool
	ready chan preparedCopy
	drops chan string
	stop  chan struct{}

	taken     atomic.Int64
	start     sync.Once
	producers sync.WaitGroup
	droppers  sync.WaitGroup

	mu     sync.Mutex
	failed []error
}

func newPreparer(server string) (*preparer, error) {
	config, err := pgxpool.ParseConfig(server)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", ServerURLEnv, err)
	}
	config.MaxConns = prepareWorkers + dropWorkers + 1
	admin, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("open the admin pool: %w", err)
	}
	p := &preparer{
		admin: admin,
		ready: make(chan preparedCopy, readyCopies),
		drops: make(chan string, waitingDrops),
		stop:  make(chan struct{}),
	}
	for range dropWorkers {
		p.droppers.Go(func() {
			for name := range p.drops {
				p.dropNow(name)
			}
		})
	}
	return p, nil
}

// take returns the name of a copy that only the caller has. The first call
// makes its own copy: a run of one test makes no copy that nobody takes.
func (p *preparer) take(ctx context.Context) (string, error) {
	if p.taken.Add(1) == 1 {
		return p.create(ctx)
	}
	p.start.Do(func() {
		for range prepareWorkers {
			p.producers.Go(p.produce)
		}
	})
	select {
	case c := <-p.ready:
		return c.name, c.err
	case <-ctx.Done():
		return "", fmt.Errorf("wait for a prepared copy: %w", ctx.Err())
	}
}

// produce makes copies until close. It never stops a copy half way: the server
// could then keep a database that nobody knows.
func (p *preparer) produce() {
	for {
		select {
		case <-p.stop:
			return
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), convertedBuildDeadline)
		name, err := p.create(ctx)
		cancel()
		select {
		case p.ready <- preparedCopy{name: name, err: err}:
		case <-p.stop:
			if err == nil {
				p.drops <- name
			}
			return
		}
	}
}

func (p *preparer) create(ctx context.Context) (string, error) {
	template, err := convertedTemplateName(ctx, p.admin)
	if err != nil {
		return "", fmt.Errorf("build the converted template: %w", err)
	}
	copyCtx, cancel := context.WithTimeout(ctx, copyDeadline)
	defer cancel()
	name := newDatabaseName()
	if err := CreateFromTemplate(copyCtx, p.admin, template, name); err != nil {
		return "", err
	}
	return name, nil
}

// drop gives a database back. The drop runs in the background.
func (p *preparer) drop(name string) { p.drops <- name }

func (p *preparer) dropNow(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), copyDeadline)
	defer cancel()
	if err := dropDatabase(ctx, p.admin, name); err != nil {
		p.mu.Lock()
		p.failed = append(p.failed, err)
		p.mu.Unlock()
	}
}

// close drops the copies that no test took, waits for every drop, and returns
// the errors of the drops.
func (p *preparer) close() error {
	close(p.stop)
	p.producers.Wait()
	close(p.ready)
	for c := range p.ready {
		if c.err == nil {
			p.drops <- c.name
		}
	}
	close(p.drops)
	p.droppers.Wait()
	p.admin.Close()
	return errors.Join(p.failed...)
}

func dropDatabase(ctx context.Context, admin *pgxpool.Pool, name string) error {
	if _, err := admin.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
		return fmt.Errorf("drop %s: %w", name, err)
	}
	return nil
}
