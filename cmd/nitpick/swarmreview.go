package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/review"
)

const defaultSwarmPeers = 4

func runSwarmReview(ctx context.Context, args []string) error {
	return scopedReview(ctx, "swarm-review", args, applyDeepReviewCommandScope, configureDeepReview)
}

func dumpSwarmContract() error {
	spec, err := review.SwarmContract(true)
	if err != nil {
		return fmt.Errorf("load swarm contract: %w", err)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(spec)
}

func configureSwarmPeers(engine *review.Engine, peers int) {
	engine.SwarmPeers = peers
	prev := engine.OnPolicy
	engine.OnPolicy = func(e *review.Engine, cfg *config.Config) error {
		e.SwarmPeers = peers
		if prev != nil {
			return prev(e, cfg)
		}
		return nil
	}
}
