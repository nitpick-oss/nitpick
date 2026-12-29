package config

import (
	"fmt"
	"strings"
	"time"
)

// GroundingMode selects whether an external deterministic checker runs when
// detected on PATH or stays disabled.
type GroundingMode string

// Supported grounding modes for external CLI typecheckers and LSP servers.
const (
	// GroundingAuto runs the checker when its binary is available on PATH and
	// stays quiet when the binary is absent.
	GroundingAuto GroundingMode = "auto"

	// GroundingOff disables the checker even when its binary is installed.
	GroundingOff GroundingMode = "off"
)

// Default grounding budgets.
const (
	DefaultGroundingVerifyTurns      = 3
	DefaultGroundingInitTimeout      = 15 * time.Second
	DefaultGroundingQueryTimeout     = 5 * time.Second
	DefaultGroundingTypecheckTimeout = 30 * time.Second
	DefaultGroundingAnalysisTimeout  = 20 * time.Second
)

// Grounding configures deterministic symbol resolution, CLI typechecking, LSP
// queries, and targeted verification turns during critique and verification.
type Grounding struct {
	// Enabled turns deterministic claim grounding on or off. On by default.
	Enabled *bool `yaml:"enabled"`

	// TreeSitter enables pure-Go tree-sitter AST symbol resolution across Go,
	// TypeScript/TSX, JavaScript, Python, Java, Ruby, C#, and Rust. On by default.
	TreeSitter *bool `yaml:"tree_sitter"`

	// Cache persists parsed per-blob AST symbol/import/call summaries under
	// $XDG_CACHE_HOME/nitpick/lsp (overridable via NITPICK_LSP_CACHE_DIR).
	// On by default.
	Cache *bool `yaml:"cache"`

	// Typecheck controls flag-isolated CLI typecheckers (go vet, tsc, pyright).
	// Default "auto".
	Typecheck GroundingMode `yaml:"typecheck"`

	// LSP controls lazy per-language JSON-RPC LSP clients (gopls,
	// typescript-language-server, pyright-langserver, jdtls, solargraph).
	// Default "auto".
	LSP GroundingMode `yaml:"lsp"`

	// VerifyTurns caps targeted verification lookup turns enforced in
	// deep_critique before a submission is accepted. Default 3.
	VerifyTurns int `yaml:"verify_turns"`

	// InitTimeout bounds cold-start initialization of a single LSP server.
	// Default 15s.
	InitTimeout time.Duration `yaml:"init_timeout"`

	// QueryTimeout bounds one on-demand LSP or symbol resolution query.
	// Default 5s.
	QueryTimeout time.Duration `yaml:"query_timeout"`

	// TypecheckTimeout bounds one CLI typechecker invocation. Default 30s.
	TypecheckTimeout time.Duration `yaml:"typecheck_timeout"`

	// AnalysisTimeout bounds the bundled in-process Go (go/types) and AST
	// semantic analysis per review. Default 20s.
	AnalysisTimeout time.Duration `yaml:"analysis_timeout"`
}

// DefaultGrounding returns the built-in grounding settings.
func DefaultGrounding() Grounding {
	return Grounding{
		Enabled:          ptr(true),
		TreeSitter:       ptr(true),
		Cache:            ptr(true),
		Typecheck:        GroundingAuto,
		LSP:              GroundingAuto,
		VerifyTurns:      DefaultGroundingVerifyTurns,
		InitTimeout:      DefaultGroundingInitTimeout,
		QueryTimeout:     DefaultGroundingQueryTimeout,
		TypecheckTimeout: DefaultGroundingTypecheckTimeout,
		AnalysisTimeout:  DefaultGroundingAnalysisTimeout,
	}
}

// IsEnabled reports whether deterministic grounding is active.
func (g Grounding) IsEnabled() bool {
	if g.Enabled == nil {
		return true
	}
	return *g.Enabled
}

// UseTreeSitter reports whether pure-Go tree-sitter symbol resolution is active.
func (g Grounding) UseTreeSitter() bool {
	if !g.IsEnabled() {
		return false
	}
	if g.TreeSitter == nil {
		return true
	}
	return *g.TreeSitter
}

// UseCache reports whether persistent per-blob LSP disk caching is active.
func (g Grounding) UseCache() bool {
	if !g.UseTreeSitter() {
		return false
	}
	if g.Cache == nil {
		return true
	}
	return *g.Cache
}

// EffectiveTypecheck resolves the CLI typechecker mode.
func (g Grounding) EffectiveTypecheck() GroundingMode {
	if !g.IsEnabled() {
		return GroundingOff
	}
	if g.Typecheck == "" {
		return GroundingAuto
	}
	return GroundingMode(strings.ToLower(strings.TrimSpace(string(g.Typecheck))))
}

// EffectiveLSP resolves the JSON-RPC LSP client mode.
func (g Grounding) EffectiveLSP() GroundingMode {
	if !g.IsEnabled() {
		return GroundingOff
	}
	if g.LSP == "" {
		return GroundingAuto
	}
	return GroundingMode(strings.ToLower(strings.TrimSpace(string(g.LSP))))
}

// EffectiveVerifyTurns returns the configured critique verification turn cap.
func (g Grounding) EffectiveVerifyTurns() int {
	if g.VerifyTurns <= 0 {
		return DefaultGroundingVerifyTurns
	}
	return g.VerifyTurns
}

// EffectiveInitTimeout returns the LSP initialization timeout.
func (g Grounding) EffectiveInitTimeout() time.Duration {
	if g.InitTimeout <= 0 {
		return DefaultGroundingInitTimeout
	}
	return g.InitTimeout
}

// EffectiveQueryTimeout returns the per-query LSP timeout.
func (g Grounding) EffectiveQueryTimeout() time.Duration {
	if g.QueryTimeout <= 0 {
		return DefaultGroundingQueryTimeout
	}
	return g.QueryTimeout
}

// EffectiveTypecheckTimeout returns the CLI typechecker timeout.
func (g Grounding) EffectiveTypecheckTimeout() time.Duration {
	if g.TypecheckTimeout <= 0 {
		return DefaultGroundingTypecheckTimeout
	}
	return g.TypecheckTimeout
}

// EffectiveAnalysisTimeout returns the bundled pure-Go semantic and go/types
// analysis budget.
func (g Grounding) EffectiveAnalysisTimeout() time.Duration {
	if g.AnalysisTimeout <= 0 {
		return DefaultGroundingAnalysisTimeout
	}
	return g.AnalysisTimeout
}

func (g Grounding) validate() []error {
	var errs []error
	switch GroundingMode(strings.ToLower(strings.TrimSpace(string(g.Typecheck)))) {
	case "", GroundingAuto, GroundingOff:
	default:
		errs = append(errs, fmt.Errorf("review.grounding.typecheck %q is not one of %s, %s",
			g.Typecheck, GroundingAuto, GroundingOff))
	}
	switch GroundingMode(strings.ToLower(strings.TrimSpace(string(g.LSP)))) {
	case "", GroundingAuto, GroundingOff:
	default:
		errs = append(errs, fmt.Errorf("review.grounding.lsp %q is not one of %s, %s",
			g.LSP, GroundingAuto, GroundingOff))
	}
	if g.VerifyTurns < 0 || g.VerifyTurns > 10 {
		errs = append(errs, fmt.Errorf("review.grounding.verify_turns must be from 0 to 10, got %d", g.VerifyTurns))
	}
	if g.InitTimeout < 0 {
		errs = append(errs, fmt.Errorf("review.grounding.init_timeout cannot be negative, got %s", g.InitTimeout))
	}
	if g.QueryTimeout < 0 {
		errs = append(errs, fmt.Errorf("review.grounding.query_timeout cannot be negative, got %s", g.QueryTimeout))
	}
	if g.TypecheckTimeout < 0 {
		errs = append(errs, fmt.Errorf("review.grounding.typecheck_timeout cannot be negative, got %s", g.TypecheckTimeout))
	}
	if g.AnalysisTimeout < 0 {
		errs = append(errs, fmt.Errorf("review.grounding.analysis_timeout cannot be negative, got %s", g.AnalysisTimeout))
	}
	return errs
}
