// Package seed fills a disposable test installation with the data of the load
// test: users, projects, agents and conversations, through the product's own
// public routes. It is test tooling and is not built into any image.
package seed

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"
)

// Config is the whole input of a seed run. There is no default for the target:
// where the data goes is always named by the caller.
type Config struct {
	BaseURL string
	// DisposableHost is the typed confirmation: the host (and port) of BaseURL,
	// repeated by the caller. See guard.go.
	DisposableHost string
	AdminEmail     string
	ManifestPath   string
	ModelAPIBase   string
	ModelName      string

	Seed        int64
	Scale       float64
	Users       int
	Projects    int
	Agents      int
	Conversions int
	EmailDomain string
	Concurrency int
	DryRun      bool
	// SignInsPerMinute spaces the users' sign-ins; 0 means no spacing. The
	// installation admits 120 sign-in starts a minute from one client address.
	SignInsPerMinute int
	// TokenDays is how long the minted tokens live.
	TokenDays int

	// Timeouts a test shortens.
	PersonalProjectWait time.Duration
	Sleep               func(time.Duration)
}

// ParseFlags reads `loadgen seed` arguments. It prints nothing but usage on a
// bad flag; no flag carries a secret, and nothing here reads the environment.
func ParseFlags(args []string, usage io.Writer) (Config, error) {
	var c Config
	fs := flag.NewFlagSet("loadgen seed", flag.ContinueOnError)
	fs.SetOutput(usage)
	fs.StringVar(&c.BaseURL, "base-url", "", "origin of the test installation, e.g. http://host:8080 (required, no default)")
	fs.StringVar(&c.DisposableHost, "disposable-test-installation", "",
		"the host[:port] of --base-url, typed again: the explicit statement that this installation may be filled with test data and is thrown away")
	fs.StringVar(&c.AdminEmail, "admin-email", "", "the administrator the test identity provider signs in (required)")
	fs.StringVar(&c.ManifestPath, "manifest", "loadgen-manifest.json", "where the manifest is written (mode 0600; it holds the users' tokens)")
	fs.StringVar(&c.ModelAPIBase, "model-api-base", "", "address the gateway reaches the mock model at, as the installation sees it (required)")
	fs.StringVar(&c.ModelName, "model-name", "vllm/E2E-MOCK-MODEL", "the mock model's name")
	fs.Int64Var(&c.Seed, "seed", 1, "makes every name and client id reproducible")
	fs.Float64Var(&c.Scale, "scale", 1.0, "1 is the full set (5,000 users, 500 projects, 200 agents); 0.01 is the smoke set")
	fs.IntVar(&c.Users, "users", 0, "number of users (default: from --scale)")
	fs.IntVar(&c.Projects, "projects", 0, "number of team projects (default: from --scale)")
	fs.IntVar(&c.Agents, "agents", 0, "number of agents (default: from --scale)")
	fs.IntVar(&c.Conversions, "conversations-per-user", defaultConversationCount, "conversations made for every user")
	fs.StringVar(&c.EmailDomain, "email-domain", "loadgen.test", "domain of the seeded users' addresses")
	fs.IntVar(&c.Concurrency, "concurrency", 4, "users seeded at the same time")
	fs.IntVar(&c.SignInsPerMinute, "sign-ins-per-minute", 100, "users signed in per minute, spaced evenly (the installation admits 120 sign-in starts a minute per client address); 0 for no spacing")
	fs.IntVar(&c.TokenDays, "token-days", 3, "days a user's token lives")
	fs.BoolVar(&c.DryRun, "dry-run", false, "check the installation and print the plan; write nothing")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() != 0 {
		return Config{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return c, c.validate()
}

func (c *Config) validate() error {
	if c.BaseURL == "" {
		return errors.New("--base-url is required: this tool has no default target")
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("--base-url must be an http or https origin")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("--base-url must be an origin only: no credentials, path, query or fragment")
	}
	c.BaseURL = strings.TrimRight(c.BaseURL, "/")
	if c.AdminEmail == "" {
		return errors.New("--admin-email is required")
	}
	if c.ModelAPIBase == "" {
		return errors.New("--model-api-base is required")
	}
	if !(c.Scale > 0) || c.Scale > 1 {
		return errors.New("--scale must be above 0 and at most 1")
	}
	if c.Users == 0 {
		c.Users = scaled(fullUsers, c.Scale)
	}
	if c.Projects == 0 {
		c.Projects = scaled(fullProjects, c.Scale)
	}
	if c.Agents == 0 {
		c.Agents = scaled(fullAgents, c.Scale)
	}
	if c.Users < 1 || c.Projects < 1 || c.Agents < 1 || c.Conversions < 0 {
		return errors.New("--users, --projects and --agents must be at least 1 and --conversations-per-user at least 0")
	}
	if c.Concurrency < 1 || c.Concurrency > 64 {
		return errors.New("--concurrency must be between 1 and 64")
	}
	if c.SignInsPerMinute < 0 || c.SignInsPerMinute > 100000 {
		return fmt.Errorf("--sign-ins-per-minute must be 0 or a number up to 100000")
	}
	if c.TokenDays < 1 {
		return errors.New("--token-days must be at least 1")
	}
	if c.PersonalProjectWait == 0 {
		c.PersonalProjectWait = 90 * time.Second
	}
	if c.Sleep == nil {
		c.Sleep = time.Sleep
	}
	return nil
}

// Plan is the names and counts this configuration makes.
func (c Config) Plan() Plan {
	return Plan{
		Seed: c.Seed, Users: c.Users, Projects: c.Projects, Agents: c.Agents,
		ConversationsPerUser: c.Conversions, EmailDomain: c.EmailDomain,
	}
}
