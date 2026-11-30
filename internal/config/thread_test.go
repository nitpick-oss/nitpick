package config

import "testing"

// An unset thread has to mean the review body. A default that silently became
// the sticky comment would start editing a second comment on every pull
// request that never asked for one.
func TestAnUnsetThreadPostsTheSummaryInTheReview(t *testing.T) {
	var r Review
	if got := r.EffectiveThread(); got != ThreadReview {
		t.Fatalf("EffectiveThread() = %q, want %q", got, ThreadReview)
	}
	if errs := r.validateThread(); len(errs) != 0 {
		t.Fatalf("an unset thread was refused: %v", errs)
	}
}

// A misspelt style is refused by name. Falling back to the default would turn
// "sticky" typed as "stciky" into a quiet no-op.
func TestAThreadStyleThatIsNeitherNameIsRefused(t *testing.T) {
	for _, bad := range []ThreadStyle{"stciky", "Sticky", "comment", " "} {
		r := Review{Thread: bad}
		if errs := r.validateThread(); len(errs) != 1 {
			t.Errorf("thread %q: got %d errors, want 1", bad, len(errs))
		}
	}
	for _, ok := range []ThreadStyle{ThreadReview, ThreadSticky} {
		r := Review{Thread: ok}
		if errs := r.validateThread(); len(errs) != 0 {
			t.Errorf("thread %q was refused: %v", ok, errs)
		}
	}
}

// An image address a browser will not load is refused when the file is read,
// not discovered as a broken picture on a pull request.
func TestAnImagesURLThatIsNotHTTPSIsRefused(t *testing.T) {
	for _, bad := range []string{"http://img.example/v1", "//img.example/v1", "img.example/v1", "javascript:alert(1)"} {
		if errs := (Review{ImagesURL: bad}).validateImages(); len(errs) != 1 {
			t.Errorf("%q: got %d errors, want 1", bad, len(errs))
		}
	}
	for _, ok := range []string{"", "https://img.example/v1", "https://img.example/v1/"} {
		if errs := (Review{ImagesURL: ok}).validateImages(); len(errs) != 0 {
			t.Errorf("%q was refused: %v", ok, errs)
		}
	}
}
