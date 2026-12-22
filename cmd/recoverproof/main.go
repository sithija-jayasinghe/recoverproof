// Command recoverproof runs recovery drills: it restores your backups into an
// isolated sandbox, checks them and writes an evidence report.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"syscall"
	"time"

	"github.com/sithija-jayasinghe/recoverproof/internal/config"
	"github.com/sithija-jayasinghe/recoverproof/internal/drill"
	"github.com/sithija-jayasinghe/recoverproof/internal/notify"
	"github.com/sithija-jayasinghe/recoverproof/internal/report"
	"github.com/sithija-jayasinghe/recoverproof/internal/version"
)

// Exit codes.
const (
	exitOK        = 0 // the drill passed and the report was written
	exitDrillFail = 1 // the drill failed, or its report or a notification could not be delivered
	exitUsage     = 2 // bad arguments or an invalid config file
)

const usage = `recoverproof: proof your app comes back.

Usage:
  recoverproof drill --config <file> [--trigger <name>]
                                       Run a recovery drill
  recoverproof version                 Print the version
  recoverproof help                    Show this help

Exit codes: 0 passed, 1 drill failed (or a report or notification failed),
2 usage or config error.
`

var triggerName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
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
		return runDrill(ctx, args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "recoverproof: unknown command %q\n\n%s", args[0], usage)
		return exitUsage
	}
}

func runDrill(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("drill", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "", "path to the drill config file")
	trigger := fs.String("trigger", "manual", "what started this drill, recorded in the report (for example manual, schedule, ci)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "recoverproof: unexpected argument %q\n", fs.Arg(0))
		return exitUsage
	}
	if *configPath == "" {
		fmt.Fprintln(stderr, "recoverproof: --config is required")
		return exitUsage
	}
	if !triggerName.MatchString(*trigger) {
		fmt.Fprintln(stderr, "recoverproof: --trigger must be 1-32 characters of a-z, 0-9, '.', '_' or '-'")
		return exitUsage
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "recoverproof: %v\n", err)
		return exitUsage
	}

	r := drill.Run(ctx, cfg, drill.Options{
		Version: version.Version,
		Trigger: *trigger,
		Now:     time.Now,
	})
	r.Notifications = sendNotifications(ctx, cfg.Notify, r, newSender())
	return finish(r, cfg.Report.Path, stdout, stderr)
}

// newSender is replaced in tests.
var newSender = notify.New

// sendNotifications sends the result to each configured target and records
// what happened. A target whose URL variable is unset is a failure.
func sendNotifications(ctx context.Context, n *config.Notify, r *report.Report, s *notify.Sender) []report.Notification {
	out := []report.Notification{}
	if n == nil {
		return out
	}
	targets := []struct{ kind, env string }{
		{"slack", n.SlackWebhookEnv},
		{"webhook", n.WebhookURLEnv},
	}
	for _, t := range targets {
		if t.env == "" {
			continue
		}
		res := report.Notification{Target: t.kind}
		switch u := os.Getenv(t.env); {
		case r.Passed() && n.On == config.NotifyOnFailure:
			res.Status, res.Detail = report.NotifySkipped, "the drill passed and notify.on is failure"
		case u == "":
			res.Status, res.Detail = report.NotifyFailed, t.env+" is not set"
		default:
			if err := s.Send(ctx, notify.Target{Kind: t.kind, URL: u}, r); err != nil {
				res.Status, res.Detail = report.NotifyFailed, err.Error()
			} else {
				res.Status, res.Detail = report.NotifySent, "ok"
			}
		}
		out = append(out, res)
	}
	return out
}

// finish writes the report and prints a one-line summary. A report that
// cannot be written, or a notification that failed, fails the run even if
// the drill passed.
func finish(r *report.Report, path string, stdout, stderr io.Writer) int {
	passed := 0
	for _, c := range r.Checks {
		if c.Status == report.Pass {
			passed++
		}
	}
	if err := r.WriteFile(path); err != nil {
		fmt.Fprintf(stderr, "recoverproof: %v\n", err)
		fmt.Fprintf(stderr, "recoverproof: FAIL %s: the drill was %s but its report could not be written\n", r.Drill, r.Status)
		return exitDrillFail
	}
	fmt.Fprintf(stdout, "recoverproof: %s %s, %d/%d checks passed, restore %.2fs, report: %s\n",
		r.Status, r.Drill, passed, len(r.Checks), r.Recovery.RestoreSeconds, path)
	code := exitOK
	if !r.Passed() {
		for _, e := range r.Errors {
			fmt.Fprintf(stderr, "  - %s\n", e)
		}
		code = exitDrillFail
	}
	for _, n := range r.Notifications {
		if n.Status == report.NotifyFailed {
			fmt.Fprintf(stderr, "recoverproof: %s notification failed: %s\n", n.Target, n.Detail)
			code = exitDrillFail
		}
	}
	return code
}
