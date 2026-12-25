package docker

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
)

// ComposeConfig has docker compose spell out a Compose file, as JSON. It
// only reads: nothing is started. The file must already be cut down to what
// a drill uses (see the compose package), because this runs on this machine
// with env in its environment.
//
// folder is where the user's own Compose file is. Together with the user's
// home it only decides what ./ and ~ in the file stand for: Compose is given
// every file it reads by name.
func (e *Engine) ComposeConfig(ctx context.Context, folder string, file []byte, env map[string]string) ([]byte, error) {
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
	if home := homeDir(); home != "" {
		withEnv.env = append(withEnv.env, "HOME="+home)
	} else if bytes.Contains(file, []byte("~")) {
		return nil, errors.New("the Compose file has a ~, and this machine does not say which folder that is; set HOME")
	}
	for _, k := range sortedKeys(env) {
		withEnv.env = append(withEnv.env, k+"="+env[k])
	}
	out, err := withEnv.run(ctx, "compose", "--project-name", "recoverproof", "--project-directory", folder,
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

// homeDir is the user's home, also where HOME is not set, as in some system
// services. It is "" if nothing says.
func homeDir() string {
	if home, err := os.UserHomeDir(); err == nil {
		return home
	}
	if u, err := user.Current(); err == nil {
		return u.HomeDir
	}
	return ""
}
