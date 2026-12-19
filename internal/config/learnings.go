package config

// Learnings controls repository references. Repository is required for local
// reviews, where a forge cannot supply the repository identity.
type Learnings struct {
	// Enabled includes accepted repository references in review prompts.
	Enabled bool `yaml:"enabled"`
	// Repository is the operator-authorized repository identity bound to each reference.
	Repository string `yaml:"repository"`
	// MaxTokens caps the complete rendered section. Zero selects the built-in
	// cap of 2,000 tokens; it does not mean unbounded.
	MaxTokens int `yaml:"max_tokens"`
	// LearnFromReplies lets a person ask for a learning to be drafted from a reply under one of
	// the reviewer's findings. It only drafts: nothing is written to the repository by it, and
	// the entry becomes active only after a separate approval. Off by default and, like the rest
	// of this block, settable only by the operator, since it sends reply text to the model.
	LearnFromReplies bool `yaml:"learn_from_replies"`
	// RequireOtherAccepter refuses an acceptance from the author of the pull request the learning
	// was drafted on. Off by default, so the author may accept; an operator who wants a second
	// person turns it on. Operator-only, like the rest of this block.
	RequireOtherAccepter bool `yaml:"require_other_accepter"`
	// Mode controls automatic learning from forge signals and measured standards:
	// off (default), approve (reply-driven drafts), propose (signal-driven draft
	// proposals), or auto (operator-owned server store with expiry and revocation).
	Mode string `yaml:"mode"`
	// MinSignals is the minimum qualifying resolutions required before a file/class
	// exception is proposed or activated automatically. Zero uses the default of 3.
	MinSignals int `yaml:"min_signals"`
	// MinPeople is the minimum distinct reviewers with write access required for an
	// automatic exception. Zero uses the default of 2.
	MinPeople int `yaml:"min_people"`
	// MinPullRequests is the minimum distinct merged pull requests required for an
	// automatic exception. Zero uses the default of 2.
	MinPullRequests int `yaml:"min_pull_requests"`
	// TTLDays is how long an automatic learning remains active without recurring
	// signals. Zero uses the default of 90 days.
	TTLDays int `yaml:"ttl_days"`
	// MaxAutoPerRepo caps active automatic learnings per repository. Zero uses 25.
	MaxAutoPerRepo int `yaml:"max_auto_per_repo"`
	// MaxAutoPerFile caps active automatic learnings per file. Zero uses 3.
	MaxAutoPerFile int `yaml:"max_auto_per_file"`
}
