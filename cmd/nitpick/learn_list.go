package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/nitpick-oss/nitpick/internal/learnings"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// runLearningList prints the entries of a manifest file through the same loader a review uses,
// so a manifest that would fail a review fails here with the same message. It reads the file it
// is given, which is a checkout and not the trusted base, and says so: only the base is active.
func runLearningList(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("learn list", flag.ContinueOnError)
	repository := fs.String("repository", "", "owner/repository the entries must be bound to")
	manifest := fs.String("manifest", learnings.ManifestPath, "manifest file to read")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *repository == "" {
		return errors.New("learn list requires -repository")
	}
	overlay, reason, err := learnings.Load(ctx, *repository, "checkout", func(context.Context, string, string) ([]byte, error) {
		raw, err := os.ReadFile(*manifest)
		if errors.Is(err, os.ErrNotExist) {
			return nil, vcs.ErrNotFound
		}
		return raw, err
	})
	if err != nil {
		return err
	}
	entries := overlay.Entries()
	if len(entries) == 0 {
		_, err := fmt.Fprintf(out, "No learnings in %s (%s).\n", *manifest, reason)
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	rows := []string{"ID\tCLASSIFICATION\tPATHS\tCLASSES\tAPPROVED BY\tTITLE"}
	for _, e := range entries {
		classes := make([]string, len(e.Classes))
		for i, c := range e.Classes {
			classes[i] = string(c)
		}
		rows = append(rows, strings.Join([]string{e.ID, e.Classification, strings.Join(e.Paths, ","),
			strings.Join(classes, ","), e.ApprovedBy, e.Title}, "\t"))
	}
	if _, err := fmt.Fprintln(tw, strings.Join(rows, "\n")); err != nil {
		return err
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "\n%d from %s. A review uses only the manifest at the trusted base revision.\n", len(entries), *manifest)
	return err
}
