// Command recoverproof runs recovery drills: it restores your backups into an
// isolated sandbox, brings your app up against them and proves it works.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/sithija-jayasinghe/recoverproof/internal/version"
)

// Exit codes. A drill that ran and failed (1, added with drills) is different
// from a usage error.
const (
	exitOK       = 0
	exitUsage    = 2
	exitNotReady = 3
)

const usage = `recoverproof: proof your app comes back.

Usage:
  recoverproof drill --config <file>   Run a recovery drill (not implemented yet)
  recoverproof version                 Print the version
  recoverproof help                    Show this help
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	switch args[0] {
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "recoverproof %s (%s)\n", version.Version, version.Commit)
		return exitOK
	case "help", "--help", "-h":
		fmt.Fprint(stdout, usage)
		return exitOK
	case "drill":
		return drill(args[1:], stderr)
	default:
		fmt.Fprintf(stderr, "recoverproof: unknown command %q\n\n%s", args[0], usage)
		return exitUsage
	}
}

func drill(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("drill", flag.ContinueOnError)
	fs.SetOutput(stderr)
	config := fs.String("config", "", "path to the drill config file")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if *config == "" {
		fmt.Fprintln(stderr, "recoverproof: --config is required")
		return exitUsage
	}
	// Fail closed until drills are implemented: never report success for work
	// that did not happen.
	fmt.Fprintln(stderr, "recoverproof: drills are not implemented yet")
	return exitNotReady
}
