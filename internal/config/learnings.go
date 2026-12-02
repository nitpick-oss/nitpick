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
	// AllowSelfAccept lets the author of a pull request accept a learning drafted on it. Off by
	// default: an entry changes what the reviewer says about later changes, and the person whose
	// change it was drafted on has a stake in it. Operator-only, like the rest of this block.
	AllowSelfAccept bool `yaml:"allow_self_accept"`
}
