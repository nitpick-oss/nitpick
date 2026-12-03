package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/signals"
)

// runLearningSignals prints what people did on this reviewer's findings across recent merged
// pull requests: counts per file and class, and a reason for every thread that did not count.
// It reads the forge and writes nothing, and it prints no login and no comment text. It is meant
// for a default-branch or scheduled job, because a pull request job runs content its author wrote.
func runLearningSignals(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("learn signals", flag.ContinueOnError)
	repository := fs.String("repository", "", "owner/repository to read")
	last := fs.Int("last", 50, "how many recently merged pull requests to read, at most 100")
	if err := fs.Parse(args); err != nil {
		return err
	}
	owner, repo, ok := strings.Cut(*repository, "/")
	if fs.NArg() != 0 || !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return errors.New("learn signals requires -repository owner/repo")
	}
	gh, err := githubProvider("")
	if err != nil {
		return err
	}
	bot := os.Getenv("NITPICK_BOT_LOGIN")
	if bot == "" {
		return errors.New("learn signals requires NITPICK_BOT_LOGIN, the login this reviewer posts as")
	}
	return printSignals(ctx, gh, owner, repo, bot, *last, out)
}

func printSignals(ctx context.Context, src signals.Source, owner, repo, bot string, last int, out io.Writer) error {
	report, collectErr := signals.Collect(ctx, src, owner, repo, bot, last)
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		return err
	}
	return collectErr
}
