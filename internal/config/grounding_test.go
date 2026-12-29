package config

import (
	"strings"
	"testing"
	"time"
)

func TestGroundingDefaultsEnableAllLayers(t *testing.T) {
	cfg := Defaults()
	g := cfg.Review.Grounding
	if !g.IsEnabled() {
		t.Fatal("default grounding should be enabled")
	}
	if !g.UseTreeSitter() {
		t.Fatal("default grounding should enable tree_sitter")
	}
	if !g.UseCache() {
		t.Fatal("default grounding should enable cache")
	}
	if g.EffectiveTypecheck() != GroundingAuto {
		t.Fatalf("EffectiveTypecheck() = %q, want %q", g.EffectiveTypecheck(), GroundingAuto)
	}
	if g.EffectiveLSP() != GroundingAuto {
		t.Fatalf("EffectiveLSP() = %q, want %q", g.EffectiveLSP(), GroundingAuto)
	}
	if g.EffectiveVerifyTurns() != DefaultGroundingVerifyTurns {
		t.Fatalf("EffectiveVerifyTurns() = %d, want %d", g.EffectiveVerifyTurns(), DefaultGroundingVerifyTurns)
	}
	if g.EffectiveAnalysisTimeout() != DefaultGroundingAnalysisTimeout {
		t.Fatalf("EffectiveAnalysisTimeout() = %s, want %s", g.EffectiveAnalysisTimeout(), DefaultGroundingAnalysisTimeout)
	}
}

func TestGroundingDisabledTurnsOffSubLayers(t *testing.T) {
	g := Grounding{
		Enabled:    ptr(false),
		TreeSitter: ptr(true),
		Typecheck:  GroundingAuto,
		LSP:        GroundingAuto,
	}
	if g.IsEnabled() {
		t.Fatal("IsEnabled() = true, want false")
	}
	if g.UseTreeSitter() {
		t.Fatal("UseTreeSitter() = true when grounding disabled, want false")
	}
	if g.EffectiveTypecheck() != GroundingOff {
		t.Fatalf("EffectiveTypecheck() = %q, want %q", g.EffectiveTypecheck(), GroundingOff)
	}
	if g.EffectiveLSP() != GroundingOff {
		t.Fatalf("EffectiveLSP() = %q, want %q", g.EffectiveLSP(), GroundingOff)
	}
}

func TestGroundingValidateRejectsBadValues(t *testing.T) {
	cases := []struct {
		name string
		g    Grounding
		want string
	}{
		{
			name: "invalid typecheck mode",
			g:    Grounding{Typecheck: "always"},
			want: "review.grounding.typecheck",
		},
		{
			name: "invalid lsp mode",
			g:    Grounding{LSP: "strict"},
			want: "review.grounding.lsp",
		},
		{
			name: "negative verify turns",
			g:    Grounding{VerifyTurns: -1},
			want: "review.grounding.verify_turns",
		},
		{
			name: "verify turns above cap",
			g:    Grounding{VerifyTurns: 11},
			want: "review.grounding.verify_turns",
		},
		{
			name: "negative init timeout",
			g:    Grounding{InitTimeout: -time.Second},
			want: "review.grounding.init_timeout",
		},
		{
			name: "negative query timeout",
			g:    Grounding{QueryTimeout: -time.Second},
			want: "review.grounding.query_timeout",
		},
		{
			name: "negative typecheck timeout",
			g:    Grounding{TypecheckTimeout: -time.Second},
			want: "review.grounding.typecheck_timeout",
		},
		{
			name: "negative analysis timeout",
			g:    Grounding{AnalysisTimeout: -time.Second},
			want: "review.grounding.analysis_timeout",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := tc.g.validate()
			if len(errs) == 0 {
				t.Fatalf("expected error containing %q, got none", tc.want)
			}
			if !strings.Contains(errs[0].Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", errs[0].Error(), tc.want)
			}
		})
	}
}
