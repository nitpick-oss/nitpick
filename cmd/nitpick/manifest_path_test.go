package main

import (
	"testing"

	"github.com/nitpick-oss/nitpick/internal/learnings"
	"github.com/nitpick-oss/nitpick/internal/vcs"
)

// vcs cannot import learnings, so the path the manifest proposal writes is written twice. A
// proposal that wrote anywhere else would open a pull request that no review ever loads.
func TestTheManifestProposalWritesThePathTheLoaderReads(t *testing.T) {
	if vcs.ManifestPath != learnings.ManifestPath {
		t.Errorf("vcs writes %q, the loader reads %q", vcs.ManifestPath, learnings.ManifestPath)
	}
}
