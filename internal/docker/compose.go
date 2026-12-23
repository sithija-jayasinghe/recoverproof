package docker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

// ComposeConfig has docker compose spell out a Compose file, as JSON. It
// only reads: nothing is started. The file must already be cut down to what
// a drill uses (see the compose package), because this runs on this machine
// with env in its environment.
func (e *Engine) ComposeConfig(ctx context.Context, file []byte, env map[string]string) ([]byte, error) {
	if _, err := e.run(ctx, "compose", "version"); err != nil {
		return nil, errors.New("docker compose is not installed for all users; app drills need the Compose plugin")
	}
	dir, err := os.MkdirTemp(e.dir, "compose-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	// An empty .env, named outright, so that no other one is looked for.
	name, none := filepath.Join(dir, "compose.yml"), filepath.Join(dir, "none.env")
	if err := errors.Join(os.WriteFile(name, file, 0o600), os.WriteFile(none, nil, 0o600)); err != nil {
		return nil, err
	}
	withEnv := *e
	withEnv.env = append([]string{}, e.env...)
	for _, k := range sortedKeys(env) {
		withEnv.env = append(withEnv.env, k+"="+env[k])
	}
	out, err := withEnv.run(ctx, "compose", "--project-name", "recoverproof", "--project-directory", dir,
		"--env-file", none, "--file", name, "config", "--format", "json")
	if ctx.Err() != nil {
		return nil, err
	}
	if err != nil {
		// Compose's own message can quote a value.
		return nil, errors.New("docker compose cannot read the Compose file; run docker compose config on it to see why")
	}
	return []byte(out), nil
}
