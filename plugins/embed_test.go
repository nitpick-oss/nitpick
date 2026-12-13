package plugins_test

import (
	"slices"
	"testing"

	"github.com/nitpick-oss/nitpick/internal/skillsmcp"
	"github.com/nitpick-oss/nitpick/plugins"
)

func TestEmbeddedSkillCatalogsLoadCleanly(t *testing.T) {
	local, err := skillsmcp.New(plugins.Skills, plugins.SkillsRoot)
	if err != nil {
		t.Fatalf("local skills catalog: %v", err)
	}
	var localNames []string
	for _, sk := range local.Skills() {
		name, _ := sk.Frontmatter["name"].(string)
		localNames = append(localNames, name)
	}
	wantLocal := []string{"ai-slop", "code-smell", "full-review", "review-change", "security"}
	if !slices.Equal(localNames, wantLocal) {
		t.Errorf("local skills = %v, want %v", localNames, wantLocal)
	}

	hub, err := skillsmcp.New(plugins.InsightsSkills, plugins.InsightsSkillsRoot)
	if err != nil {
		t.Fatalf("insights skills catalog: %v", err)
	}
	var hubNames []string
	for _, sk := range hub.Skills() {
		name, _ := sk.Frontmatter["name"].(string)
		hubNames = append(hubNames, name)
	}
	wantHub := []string{"find-hotspots", "report-review"}
	if !slices.Equal(hubNames, wantHub) {
		t.Errorf("insights skills = %v, want %v", hubNames, wantHub)
	}
}
