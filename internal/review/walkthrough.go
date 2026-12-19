package review

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/nitpick-oss/nitpick/internal/config"
	"github.com/nitpick-oss/nitpick/internal/md"
)

const maxWalkthroughDiagramFiles = 30

// renderWalkthrough builds an opt-in collapsed file-by-file change table and
// optional Mermaid flowchart from deterministic diff and finding facts.
func renderWalkthrough(report *Report, cfg config.Walkthrough) string {
	if !cfg.Enabled || report == nil || report.Plan == nil {
		return ""
	}
	type fileRow struct {
		path     string
		kind     string
		added    int
		removed  int
		findings int
	}
	findingCounts := map[string]int{}
	for _, f := range report.Findings {
		findingCounts[f.Path]++
	}
	seen := map[string]bool{}
	var rows []fileRow
	totalAdded, totalRemoved := 0, 0
	for _, batch := range report.Plan.Batches {
		for _, entry := range batch.Entries {
			if entry.SourceOnly || entry.File == nil || seen[entry.File.Path] {
				continue
			}
			seen[entry.File.Path] = true
			st := entry.File.Stats()
			totalAdded += st.Added
			totalRemoved += st.Removed
			rows = append(rows, fileRow{
				path:     entry.File.Path,
				kind:     string(entry.File.Kind),
				added:    st.Added,
				removed:  st.Removed,
				findings: findingCounts[entry.File.Path],
			})
		}
	}
	if len(rows) == 0 {
		return ""
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].path < rows[j].path })

	var b strings.Builder
	fmt.Fprintf(&b, "\n<details><summary>Walkthrough (%s, +%d/-%d)</summary>\n\n",
		plural(len(rows), "file"), totalAdded, totalRemoved)
	b.WriteString("| File | Change | Lines | Findings |\n")
	b.WriteString("| --- | --- | ---: | ---: |\n")
	for _, r := range rows {
		fmt.Fprintf(&b, "| %s | %s | +%d / -%d | %d |\n",
			md.CodeCell(oneLine(r.path)), r.kind, r.added, r.removed, r.findings)
	}

	if cfg.Diagram && len(rows) >= 2 {
		b.WriteString("\n```mermaid\nflowchart LR\n")
		byDir := map[string][]fileRow{}
		for i, r := range rows {
			if i >= maxWalkthroughDiagramFiles {
				break
			}
			dir := path.Dir(r.path)
			if dir == "." {
				dir = "(root)"
			}
			byDir[dir] = append(byDir[dir], r)
		}
		dirs := make([]string, 0, len(byDir))
		for d := range byDir {
			dirs = append(dirs, d)
		}
		sort.Strings(dirs)
		fileID := 0
		for di, d := range dirs {
			fmt.Fprintf(&b, "  d%d[%q]\n", di, mermaidLabel(d))
			for _, r := range byDir[d] {
				label := fmt.Sprintf("%s (+%d/-%d)", path.Base(r.path), r.added, r.removed)
				if r.findings > 0 {
					label += fmt.Sprintf(" · %d", r.findings)
				}
				fmt.Fprintf(&b, "  d%d --> f%d[%q]\n", di, fileID, mermaidLabel(label))
				fileID++
			}
		}
		if len(rows) > maxWalkthroughDiagramFiles {
			fmt.Fprintf(&b, "  more[\"+%d more files\"]\n", len(rows)-maxWalkthroughDiagramFiles)
		}
		b.WriteString("```\n")
	}

	b.WriteString("\n</details>\n")
	return b.String()
}

func mermaidLabel(s string) string {
	s = oneLine(s)
	s = strings.ReplaceAll(s, `"`, "'")
	s = strings.ReplaceAll(s, "<", "(")
	s = strings.ReplaceAll(s, ">", ")")
	return s
}
