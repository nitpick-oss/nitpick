package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/nitpick-oss/nitpick/internal/learnings"
	"github.com/nitpick-oss/nitpick/internal/signals"
	"github.com/nitpick-oss/nitpick/internal/standards"
)

func runLearningSync(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("learn sync", flag.ContinueOnError)
	repo := fs.String("repository", "", "repository identity (owner/repo)")
	signalsFile := fs.String("signals", "", "JSON signals report file (from `nitpick learn signals`)")
	repoDir := fs.String("repo", "", "local repository path to measure standards conventions from")
	insightsURL := fs.String("insights", strings.TrimSpace(os.Getenv("NITPICK_INSIGHTS_URL")), "insights server URL for auto-learnings sync")
	insightsToken := fs.String("insights-token", strings.TrimSpace(os.Getenv("NITPICK_INSIGHTS_TOKEN")), "insights write token")
	minSignals := fs.Int("min-signals", learnings.DefaultAutoMinSignals, "minimum qualifying resolutions per exception")
	minPeople := fs.Int("min-people", learnings.DefaultAutoMinPeople, "minimum distinct reviewers per exception")
	minPRs := fs.Int("min-prs", learnings.DefaultAutoMinPullRequests, "minimum distinct merged pull requests per exception")
	ttlDays := fs.Int("ttl-days", learnings.DefaultAutoTTLDays, "days before an automatic learning expires")
	maxPerRepo := fs.Int("max-per-repo", learnings.DefaultMaxAutoPerRepo, "maximum active automatic learnings per repository")
	maxPerFile := fs.Int("max-per-file", learnings.DefaultMaxAutoPerFile, "maximum active automatic learnings per file")
	dryRun := fs.Bool("dry-run", false, "print evaluated automatic learnings without posting to the server")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("learn sync takes flags only and no positional arguments")
	}
	if strings.TrimSpace(*repo) == "" {
		return errors.New("learn sync requires -repository")
	}
	if strings.TrimSpace(*signalsFile) == "" && strings.TrimSpace(*repoDir) == "" {
		return errors.New("learn sync requires -signals and/or -repo")
	}

	pol := learnings.AutoPolicy{
		MinSignals:      *minSignals,
		MinPeople:       *minPeople,
		MinPullRequests: *minPRs,
		TTLDays:         *ttlDays,
		MaxPerRepo:      *maxPerRepo,
		MaxPerFile:      *maxPerFile,
	}
	now := time.Now().UTC()

	var (
		entries     []learnings.AutoEntry
		retractions []learnings.AutoRetraction
	)
	if path := strings.TrimSpace(*signalsFile); path != "" {
		var rep signals.Report
		if err := readLearningJSON(path, &rep); err != nil {
			return fmt.Errorf("read signals report: %w", err)
		}
		e, r := learnings.EvaluateSignals(*repo, rep.Cells, pol, now)
		entries = append(entries, e...)
		retractions = append(retractions, r...)
	}
	if dir := strings.TrimSpace(*repoDir); dir != "" {
		stdRes, err := measureStandards(ctx, dir, "", standards.Options{})
		if err != nil {
			return fmt.Errorf("measure repository standards: %w", err)
		}
		entries = append(entries, learnings.PromoteStandards(*repo, stdRes.Report, pol, now)...)
	}

	payload := struct {
		Repo        string                     `json:"repo"`
		Entries     []learnings.AutoEntry      `json:"entries"`
		Retractions []learnings.AutoRetraction `json:"retractions"`
		MaxPerRepo  int                        `json:"max_per_repo,omitempty"`
		MaxPerFile  int                        `json:"max_per_file,omitempty"`
	}{
		Repo:        strings.TrimSpace(*repo),
		Entries:     entries,
		Retractions: retractions,
		MaxPerRepo:  pol.MaxPerRepo,
		MaxPerFile:  pol.MaxPerFile,
	}

	if *dryRun {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(payload)
	}
	if strings.TrimSpace(*insightsURL) == "" {
		return errors.New("learn sync requires -insights (or NITPICK_INSIGHTS_URL) unless -dry-run is set")
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode auto-learnings sync payload: %w", err)
	}
	endpoint := strings.TrimRight(strings.TrimSpace(*insightsURL), "/") + "/v1/insights/auto-learnings"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("build auto-learnings request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := strings.TrimSpace(*insightsToken); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("post auto-learnings to %s: %w", endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read insights server response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("insights server returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	_, err = fmt.Fprintf(out, "%s\n", strings.TrimSpace(string(body)))
	return err
}
