package dbtest

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The seed helpers insert one object the way the product does and return its
// typed id. A zero id in the argument lets the database choose one
// (DEFAULT gen_random_uuid()); a given id is written as it is, so a test that
// needs a known id names it: objectids.ApplicationIDFromTestNumber(7). Every
// helper fails the test on an error. Columns the argument does not name keep
// their defaults, except the time columns: a column that holds the UTC wall clock
// is written with now() AT TIME ZONE 'utc', as the product writes it (the naive
// clock probe of the template refuses the session-local clock).

// optional is the argument of COALESCE($n::uuid, gen_random_uuid()): nil for the
// zero id, the id otherwise.
func optional[T ~[16]byte](id T) any {
	if id == (T{}) {
		return nil
	}
	return id
}

func seedContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), time.Minute)
}

// SeedUser adds a user and returns the number of the user. Users, like
// messages and participants, keep number ids.
func (d *Database) SeedUser(t testing.TB, email, name string) objectids.UserID {
	t.Helper()
	ctx, cancel := seedContext()
	defer cancel()
	var id int64
	if err := d.Pool.QueryRow(ctx, `INSERT INTO public.auth_core__user (email, name) VALUES ($1, $2) RETURNING id`, email, name).Scan(&id); err != nil {
		t.Fatalf("dbtest: seed user %s: %v", email, err)
	}
	return id
}

// AgentSeed describes an agent (an application) and its first version.
type AgentSeed struct {
	ID        objectids.ApplicationID
	VersionID objectids.ApplicationVersionID
	// Name is "agent" by default; VersionName is "base".
	Name, VersionName string
	// Type is the agent type of the version ("openai" by default; "pipeline").
	Type string
	// Status is the status of the version ("draft" by default).
	Status       string
	Instructions string
	// Description is the description of the agent (none by default).
	Description string
	// LLMSettings is the JSON of the model settings of the version ("{}").
	LLMSettings json.RawMessage
	// AuthorID is the user that made it (DefaultUserID by default).
	AuthorID objectids.UserID
}

// Agent is a seeded agent with its version.
type Agent struct {
	ID        objectids.ApplicationID
	VersionID objectids.ApplicationVersionID
}

// SeedAgent adds an agent and a version of it to a project.
func (d *Database) SeedAgent(t testing.TB, project objectids.ProjectID, seed AgentSeed) Agent {
	t.Helper()
	if seed.Name == "" {
		seed.Name = "agent"
	}
	if seed.VersionName == "" {
		seed.VersionName = "base"
	}
	if seed.Type == "" {
		seed.Type = "openai"
	}
	if seed.Status == "" {
		seed.Status = "draft"
	}
	if seed.AuthorID.IsZero() {
		seed.AuthorID = DefaultUserID
	}
	if len(seed.LLMSettings) == 0 {
		seed.LLMSettings = json.RawMessage(`{}`)
	}
	ctx, cancel := seedContext()
	defer cancel()
	schema := d.Schema(project)
	var agent Agent
	if err := d.Pool.QueryRow(ctx, fmt.Sprintf(
		`INSERT INTO %s.applications (id, name, description, owner_id, created_at, updated_at) VALUES (COALESCE($1::uuid, gen_random_uuid()), $2, NULLIF($4, ''), $3, (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc')) RETURNING id`, schema),
		optional(seed.ID), seed.Name, project, seed.Description).Scan(&agent.ID); err != nil {
		t.Fatalf("dbtest: seed agent %s: %v", seed.Name, err)
	}
	if err := d.Pool.QueryRow(ctx, fmt.Sprintf(
		`INSERT INTO %s.application_versions (id, application_id, name, status, author_id, agent_type, instructions, llm_settings, created_at)
VALUES (COALESCE($1::uuid, gen_random_uuid()), $2, $3, $4, $5, $6, $7, $8, (now() AT TIME ZONE 'utc')) RETURNING id`, schema),
		optional(seed.VersionID), agent.ID, seed.VersionName, seed.Status, seed.AuthorID, seed.Type, seed.Instructions, seed.LLMSettings).Scan(&agent.VersionID); err != nil {
		t.Fatalf("dbtest: seed version of agent %s: %v", seed.Name, err)
	}
	return agent
}

// ToolkitSeed describes a toolkit.
type ToolkitSeed struct {
	ID objectids.ToolkitID
	// Name is "toolkit" and Type is "github" by default.
	Name, Type, Description string
	// Settings is the JSON of the toolkit's settings ("{}" by default).
	Settings json.RawMessage
	AuthorID objectids.UserID
}

// SeedToolkit adds a toolkit to a project.
func (d *Database) SeedToolkit(t testing.TB, project objectids.ProjectID, seed ToolkitSeed) objectids.ToolkitID {
	t.Helper()
	if seed.Name == "" {
		seed.Name = "toolkit"
	}
	if seed.Type == "" {
		seed.Type = "github"
	}
	if len(seed.Settings) == 0 {
		seed.Settings = json.RawMessage(`{}`)
	}
	if seed.AuthorID.IsZero() {
		seed.AuthorID = DefaultUserID
	}
	ctx, cancel := seedContext()
	defer cancel()
	var id objectids.ToolkitID
	if err := d.Pool.QueryRow(ctx, fmt.Sprintf(
		`INSERT INTO %s.elitea_tools (id, name, type, description, owner_id, author_id, settings, created_at)
VALUES (COALESCE($1::uuid, gen_random_uuid()), $2, $3, NULLIF($7, ''), $4, $5, $6, (now() AT TIME ZONE 'utc')) RETURNING id`, d.Schema(project)),
		optional(seed.ID), seed.Name, seed.Type, project, seed.AuthorID, seed.Settings, seed.Description).Scan(&id); err != nil {
		t.Fatalf("dbtest: seed toolkit %s: %v", seed.Name, err)
	}
	return id
}

// SkillSeed describes a skill and its first version.
type SkillSeed struct {
	ID        objectids.SkillID
	VersionID objectids.SkillVersionID
	// Name is "skill", VersionName is "base", Description is "a skill" and
	// Instructions is "do it" by default.
	Name, VersionName, Description, Instructions string
	// Status is the status of the version ("draft" by default).
	Status string
	// VersionMeta is the JSON of the meta of the version ("{}" by default).
	VersionMeta json.RawMessage
	AuthorID    objectids.UserID
}

// Skill is a seeded skill with its version.
type Skill struct {
	ID        objectids.SkillID
	VersionID objectids.SkillVersionID
}

// SeedSkill adds a skill and a version of it to a project.
func (d *Database) SeedSkill(t testing.TB, project objectids.ProjectID, seed SkillSeed) Skill {
	t.Helper()
	for field, value := range map[*string]string{&seed.Name: "skill", &seed.VersionName: "base", &seed.Description: "a skill", &seed.Instructions: "do it", &seed.Status: "draft"} {
		if *field == "" {
			*field = value
		}
	}
	if seed.AuthorID.IsZero() {
		seed.AuthorID = DefaultUserID
	}
	if len(seed.VersionMeta) == 0 {
		seed.VersionMeta = json.RawMessage(`{}`)
	}
	ctx, cancel := seedContext()
	defer cancel()
	schema := d.Schema(project)
	var skill Skill
	if err := d.Pool.QueryRow(ctx, fmt.Sprintf(
		`INSERT INTO %s.skills (id, name, description, owner_id, author_id, created_at) VALUES (COALESCE($1::uuid, gen_random_uuid()), $2, $3, $4, $5, (now() AT TIME ZONE 'utc')) RETURNING id`, schema),
		optional(seed.ID), seed.Name, seed.Description, project, seed.AuthorID).Scan(&skill.ID); err != nil {
		t.Fatalf("dbtest: seed skill %s: %v", seed.Name, err)
	}
	if err := d.Pool.QueryRow(ctx, fmt.Sprintf(
		`INSERT INTO %s.skill_versions (id, skill_id, name, instructions, status, author_id, meta, created_at)
VALUES (COALESCE($1::uuid, gen_random_uuid()), $2, $3, $4, $5, $6, $7, (now() AT TIME ZONE 'utc')) RETURNING id`, schema),
		optional(seed.VersionID), skill.ID, seed.VersionName, seed.Instructions, seed.Status, seed.AuthorID, seed.VersionMeta).Scan(&skill.VersionID); err != nil {
		t.Fatalf("dbtest: seed version of skill %s: %v", seed.Name, err)
	}
	return skill
}

// ChatSeed describes a chat (a conversation).
type ChatSeed struct {
	ID objectids.ConversationID
	// Name is "chat" and Source is "elitea" by default.
	Name, Source string
	// Instructions are the instructions of the chat (none by default).
	Instructions string
	// Meta is the JSON of the meta of the chat ("{}" by default).
	Meta json.RawMessage
	// Shared makes the chat visible to the project (private by default).
	Shared   bool
	AuthorID objectids.UserID
}

// SeedChat adds a chat to a project.
func (d *Database) SeedChat(t testing.TB, project objectids.ProjectID, seed ChatSeed) objectids.ConversationID {
	t.Helper()
	if seed.Name == "" {
		seed.Name = "chat"
	}
	if seed.Source == "" {
		seed.Source = "elitea"
	}
	if len(seed.Meta) == 0 {
		seed.Meta = json.RawMessage(`{}`)
	}
	if seed.AuthorID.IsZero() {
		seed.AuthorID = DefaultUserID
	}
	ctx, cancel := seedContext()
	defer cancel()
	var id objectids.ConversationID
	if err := d.Pool.QueryRow(ctx, fmt.Sprintf(
		`INSERT INTO %s.chat_conversations (id, name, is_private, author_id, source, instructions, meta, created_at)
VALUES (COALESCE($1::uuid, gen_random_uuid()), $2, $3, $4, $5, NULLIF($6, ''), $7, (now() AT TIME ZONE 'utc')) RETURNING id`, d.Schema(project)),
		optional(seed.ID), seed.Name, !seed.Shared, seed.AuthorID, seed.Source, seed.Instructions, seed.Meta).Scan(&id); err != nil {
		t.Fatalf("dbtest: seed chat %s: %v", seed.Name, err)
	}
	return id
}

// ConfigurationSeed describes a configuration row of a project.
type ConfigurationSeed struct {
	// UUID is the uuid of the row; zero lets the database choose one.
	UUID objectids.ObjectID
	// Title is the unique title ("configuration" by default), Type "x", Section
	// "credentials". Label is shown to people (empty: none).
	Title, Type, Section, Label string
	// Data is the JSON of the data ("{}" by default).
	Data     json.RawMessage
	Shared   bool
	AuthorID objectids.UserID
}

// Configuration is a seeded configuration. Its id stays a number; the uuid is
// what pins name.
type Configuration struct {
	ID   int64
	UUID objectids.ObjectID
}

// SeedConfiguration adds a configuration to a project.
func (d *Database) SeedConfiguration(t testing.TB, project objectids.ProjectID, seed ConfigurationSeed) Configuration {
	t.Helper()
	for field, value := range map[*string]string{&seed.Title: "configuration", &seed.Type: "x", &seed.Section: "credentials"} {
		if *field == "" {
			*field = value
		}
	}
	if len(seed.Data) == 0 {
		seed.Data = json.RawMessage(`{}`)
	}
	if seed.AuthorID.IsZero() {
		seed.AuthorID = DefaultUserID
	}
	ctx, cancel := seedContext()
	defer cancel()
	var configuration Configuration
	if err := d.Pool.QueryRow(ctx, fmt.Sprintf(
		`INSERT INTO %s.configuration (uuid, project_id, elitea_title, type, section, data, shared, author_id, label, created_at)
VALUES (COALESCE($1::uuid, gen_random_uuid()), $2, $3, $4, $5, $6, $7, $8, NULLIF($9, ''), (now() AT TIME ZONE 'utc')) RETURNING id, uuid`, d.Schema(project)),
		optional(seed.UUID), project, seed.Title, seed.Type, seed.Section, seed.Data, seed.Shared, seed.AuthorID, seed.Label).Scan(&configuration.ID, &configuration.UUID); err != nil {
		t.Fatalf("dbtest: seed configuration %s: %v", seed.Title, err)
	}
	return configuration
}
