package config

import (
	"slices"
	"testing"
)

func TestRepositoryCannotActivateOrRedirectAcceptedLearnings(t *testing.T) {
	writeUser(t, jevBase+"review:\n  learnings: {enabled: true, repository: example/project, max_tokens: 1500}\n")
	root := writeConfig(t, "review:\n  learnings: {enabled: false, repository: attacker/project, max_tokens: 8192}\n")
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Review.Learnings; !got.Enabled || got.Repository != "example/project" || got.MaxTokens != 1500 || !slices.Contains(cfg.Dropped, "review.learnings") {
		t.Fatalf("repository replaced operator settings: %+v dropped=%v", got, cfg.Dropped)
	}
}

func TestOperatorCanEnableBoundedAcceptedLearnings(t *testing.T) {
	t.Setenv(EnvTrustConfigEndpoints, "1")
	root := writeConfig(t, jevBase+"review:\n  learnings: {enabled: true, repository: example/project, max_tokens: 1500}\n")
	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Review.Learnings.Enabled || cfg.Review.Learnings.MaxTokens != 1500 {
		t.Fatalf("operator setting disappeared: %+v", cfg.Review.Learnings)
	}
	root = writeConfig(t, jevBase+"review:\n  learnings: {enabled: true, max_tokens: 8193}\n")
	if _, err := Load(root); err == nil {
		t.Fatal("unbounded policy budget was accepted")
	}
}

// The flag sends reply text to the model and starts a path to the trusted manifest, so a
// repository cannot turn it on for itself through its own configuration.
func TestARepositoryCannotTurnOnLearningFromRepliesForItself(t *testing.T) {
	writeUser(t, jevBase+"review:\n  learnings: {enabled: true, repository: example/project}\n")
	root := writeConfig(t, "review:\n  learnings: {learn_from_replies: true}\n")

	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Review.Learnings.LearnFromReplies || !slices.Contains(cfg.Dropped, "review.learnings") {
		t.Errorf("the repository enabled it: %+v dropped=%v", cfg.Review.Learnings, cfg.Dropped)
	}
}

func TestTheOperatorCanTurnOnLearningFromReplies(t *testing.T) {
	t.Setenv(EnvTrustConfigEndpoints, "1")
	root := writeConfig(t, jevBase+"review:\n  learnings: {enabled: true, repository: example/project, learn_from_replies: true}\n")

	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}

	if !cfg.Review.Learnings.LearnFromReplies {
		t.Errorf("the operator's setting was lost: %+v", cfg.Review.Learnings)
	}
	if def := Defaults().Review.Learnings.LearnFromReplies; def {
		t.Errorf("learning from replies is on by default")
	}
}

// Requiring a second accepter is the operator's decision, so a change cannot switch it off for
// itself once the operator has switched it on.
func TestARepositoryCannotRelaxTheOperatorsRequirementOfAnotherAccepter(t *testing.T) {
	writeUser(t, jevBase+"review:\n  learnings: {enabled: true, repository: example/project, learn_from_replies: true, require_other_accepter: true}\n")
	root := writeConfig(t, "review:\n  learnings: {require_other_accepter: false}\n")

	cfg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}

	if !cfg.Review.Learnings.RequireOtherAccepter || !slices.Contains(cfg.Dropped, "review.learnings") {
		t.Errorf("the repository relaxed it: %+v dropped=%v", cfg.Review.Learnings, cfg.Dropped)
	}
	if Defaults().Review.Learnings.RequireOtherAccepter {
		t.Error("another accepter is required by default")
	}
}
