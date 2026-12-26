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
	"github.com/sithija-jayasinghe/recoverproof/internal/probe"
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
	// The first signal ends the drill cleanly: sandbox removed, report
	// written, alert sent. A second one stops the program at once.
	context.AfterFunc(ctx, stop)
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
	case probe.Command:
		// Recoverproof runs itself this way inside a drill's network.
		if err := probe.Run(ctx, os.Stdin, stdout); err != nil {
			fmt.Fprintf(stderr, "recoverproof: %v\n", err)
			return exitUsage
		}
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
		alertInvalidConfig(ctx, *configPath, *trigger, stderr)
		return exitUsage
	}

	r := drill.Run(ctx, cfg, drill.Options{
		Version: version.Version,
		Trigger: *trigger,
		Now:     time.Now,
		Crashed: func(stack []byte) {
			fmt.Fprintf(stderr, "recoverproof: a bug stopped the drill; please report it with these lines:\n%s\n", stack)
		},
	})
	return finish(ctx, r, cfg, stdout, stderr)
}

// alertInvalidConfig tells the config's notify targets that the drill could
// not start. Nobody may be watching a scheduled run's exit code. The message
// leaves out the error itself, which can quote the file.
func alertInvalidConfig(ctx context.Context, path, trigger string, stderr io.Writer) {
	name, n := config.AlertTarget(path)
	if n == nil {
		return
	}
	r := report.New(name, trigger, version.Version, time.Now())
	r.Add(report.Check{
		Name: "config.valid", Stage: "config", Status: report.Fail,
		Detail: "the config file is invalid, so the drill did not run; run it by hand to see why",
	})
	r.Finish(time.Now())
	r.Notifications = sendNotifications(ctx, n, r, newSender())
	printFailedNotifications(r, stderr)
}

// newSender is replaced in tests.
var newSender = notify.New

// sendNotifications sends the result to each configured target and records
// what happened. A target whose URL variable is unset, or holds a URL that
// would be refused, is a failure even when there is nothing to send: otherwise
// nobody would know until a drill fails and no alert comes.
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
		u := os.Getenv(t.env)
		urlErr := notify.CheckURL(u)
		switch {
		case u == "":
			res.Status, res.Detail = report.NotifyFailed, t.env+" is not set"
		case urlErr != nil:
			res.Status, res.Detail = report.NotifyFailed, urlErr.Error()
		case r.Passed() && n.On == config.NotifyOnFailure:
			res.Status, res.Detail = report.NotifySkipped, "the drill passed and notify.on is failure"
		default:
			if err := send(ctx, s, notify.Target{Kind: t.kind, URL: u}, r); err != nil {
				res.Status, res.Detail = report.NotifyFailed, err.Error()
			} else {
				res.Status, res.Detail = report.NotifySent, "ok"
			}
		}
		out = append(out, res)
	}
	return out
}

// Time limits for sending to one target. An interrupted run gets less,
// because a server that is shutting down does not wait long.
const (
	sendTimeout            = 75 * time.Second
	sendTimeoutInterrupted = 10 * time.Second
)

// send delivers to one target. It outlives ctx: an interrupted drill is a
// failed drill, and its alert must still go out.
func send(ctx context.Context, s *notify.Sender, t notify.Target, r *report.Report) error {
	limit := sendTimeout
	if ctx.Err() != nil {
		limit = sendTimeoutInterrupted
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	return s.Send(ctx, t, r)
}

// finish writes the report, sends the notifications and prints a one-line
// summary. A report that cannot be written, or a notification that failed,
// fails the run even if the drill passed.
//
// The report is written first, so that failing to write it is part of what
// the notifications say, and again once their outcome is known.
func finish(ctx context.Context, r *report.Report, cfg *config.Config, stdout, stderr io.Writer) int {
	path, drillStatus := cfg.Report.Path, r.Status
	writeErr := r.WriteFile(path)
	if writeErr != nil {
		r.Add(report.Check{Name: "report.write", Stage: "report", Status: report.Fail, Detail: writeErr.Error()})
		r.Finish(time.Now())
	}
	r.Notifications = sendNotifications(ctx, cfg.Notify, r, newSender())
	if writeErr == nil && len(r.Notifications) > 0 {
		writeErr = r.WriteFile(path)
	}

	passed := 0
	for _, c := range r.Checks {
		if c.Status == report.Pass {
			passed++
		}
	}
	if writeErr != nil {
		fmt.Fprintf(stderr, "recoverproof: %v\n", writeErr)
		fmt.Fprintf(stderr, "recoverproof: FAIL %s: the drill was %s but its report could not be written\n", r.Drill, drillStatus)
		printFailedNotifications(r, stderr)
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
	if printFailedNotifications(r, stderr) {
		code = exitDrillFail
	}
	return code
}

// printFailedNotifications lists the notifications that were not delivered
// and reports whether there were any.
func printFailedNotifications(r *report.Report, stderr io.Writer) bool {
	failed := false
	for _, n := range r.Notifications {
		if n.Status == report.NotifyFailed {
			fmt.Fprintf(stderr, "recoverproof: %s notification failed: %s\n", n.Target, n.Detail)
			failed = true
		}
	}
	return failed
}
