package drill

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/report"
)

func TestSweepSandboxes(t *testing.T) {
	temp := t.TempDir()
	at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	mk := func(name, expires string) string {
		dir := filepath.Join(temp, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "restored.db"), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
		if expires != "" {
			if err := os.WriteFile(filepath.Join(dir, expiryFile), []byte(expires), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	killed, err := newSandbox(temp, at.Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	// Just past its deadline, but it may still be cleaning up.
	ending, err := newSandbox(temp, at.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	keep := []string{
		ending,
		mk(sandboxPrefix+"no-expiry", ""),
		mk(sandboxPrefix+"bad-expiry", "yesterday"),
		mk("recoverproof-notes", "2020-01-01T00:00:00Z"),
		mk("other", "2020-01-01T00:00:00Z"),
	}

	sweepSandboxes(temp, at)

	if _, err := os.Stat(killed); !os.IsNotExist(err) {
		t.Errorf("the killed drill's sandbox is still there (%v)", err)
	}
	for _, dir := range keep {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("%s must be left alone: %v", filepath.Base(dir), err)
		}
	}
}

// A sandbox that cannot be removed holds restored data, so the drill fails.
func TestSandboxThatCannotBeRemovedFailsTheDrill(t *testing.T) {
	old := removeAll
	defer func() { removeAll = old }()
	removeAll = func(string) error { return errors.New("access denied") }

	r, _ := runDrill(t, baseConfig(appDB(t, t.TempDir())))
	if r.Passed() {
		t.Fatal("drill passed with restored data left behind")
	}
	if c := check(t, r, "cleanup.sandbox"); c.Status != report.Fail {
		t.Errorf("cleanup.sandbox = %s", c.Status)
	}
}
