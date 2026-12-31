package seed

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Manifest is what the load profile reads: who can sign in, as what, and what
// exists. It holds the users' personal access tokens, so it is written with
// mode 0600 and nothing in this tool prints it.
type Manifest struct {
	Version  int            `json:"version"`
	Seed     int64          `json:"seed"`
	Model    Model          `json:"model"`
	Projects []ProjectEntry `json:"projects"`
	Agents   []AgentEntry   `json:"agents"`
	Users    []UserEntry    `json:"users"`
}

// Model names the platform model every agent uses.
type Model struct {
	Title         string `json:"title"`
	Name          string `json:"name"`
	PublicProject string `json:"public_project_id"`
}

// ProjectEntry is one team project.
type ProjectEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// AgentEntry is one agent and the project that holds it.
type AgentEntry struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ProjectID string `json:"project_id"`
}

// UserEntry is one user: the address the test identity provider signs in, the
// ids, the token and the conversations made for this user.
type UserEntry struct {
	Index             int      `json:"index"`
	Email             string   `json:"email"`
	ID                string   `json:"id"`
	PersonalProjectID string   `json:"personal_project_id"`
	TeamProjectID     string   `json:"team_project_id"`
	Token             string   `json:"token"`
	Conversations     []string `json:"conversations"`
}

// ReadManifest reads an earlier run's manifest. A missing file is not an error:
// it is a first run.
func ReadManifest(path string) (*Manifest, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read manifest: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("read manifest %s: %w", path, err)
	}
	return &m, nil
}

// WriteManifest writes the manifest atomically with mode 0600: a temporary file
// that is created private, then renamed. A reader never sees half a file, and
// the tokens are never in a file another user could read, not even for a moment.
func WriteManifest(path string, m *Manifest) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("write manifest: %w", err)
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".loadgen-manifest-*")
	if err != nil {
		return fmt.Errorf("write manifest: %w", err)
	}
	name := tmp.Name()
	cleanup := func() { _ = os.Remove(name) }
	// CreateTemp already makes the file 0600; say it again so a change of that
	// default cannot widen it.
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write manifest: %w", err)
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write manifest: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("write manifest: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		cleanup()
		return fmt.Errorf("write manifest: %w", err)
	}
	return nil
}
