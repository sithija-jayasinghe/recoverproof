package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want int
	}{
		{"no args", nil, exitUsage},
		{"version", []string{"version"}, exitOK},
		{"help", []string{"help"}, exitOK},
		{"unknown", []string{"nope"}, exitUsage},
		{"drill without config", []string{"drill"}, exitUsage},
		{"drill not ready fails closed", []string{"drill", "--config", "x.yml"}, exitNotReady},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if got := run(tt.args, &out, &errOut); got != tt.want {
				t.Fatalf("exit %d, want %d (stderr: %s)", got, tt.want, errOut.String())
			}
		})
	}
}

func TestVersionOutput(t *testing.T) {
	var out bytes.Buffer
	run([]string{"version"}, &out, &bytes.Buffer{})
	if !strings.HasPrefix(out.String(), "recoverproof ") {
		t.Fatalf("unexpected version output: %q", out.String())
	}
}
