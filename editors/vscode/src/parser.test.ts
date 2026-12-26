import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { describe, expect, it } from "vitest";
import {
  buildCommandArgs,
  extractSuggestionCode,
  normalizeSeverity,
  parseReviewJSON,
  parseSecurityJSON,
  parseSlopJSON,
} from "./parser";
import { runNitpick } from "./runner";

describe("buildCommandArgs", () => {
  it("builds argv arrays without shell interpolation", () => {
    expect(buildCommandArgs("review", { repoRoot: "/tmp/my repo" })).toEqual([
      "review",
      "-repo",
      "/tmp/my repo",
      "-format",
      "json",
    ]);

    expect(
      buildCommandArgs("review-base", {
        repoRoot: "/repo",
        configPath: "/etc/nitpick.yaml",
        baseBranch: "main",
      }),
    ).toEqual([
      "review",
      "-repo",
      "/repo",
      "-config",
      "/etc/nitpick.yaml",
      "-base",
      "main",
      "-format",
      "json",
    ]);

    expect(
      buildCommandArgs("security", { repoRoot: "/repo", targetPaths: ["cmd/app"] }),
    ).toEqual(["security", "-repo", "/repo", "-json", "cmd/app"]);

    expect(
      buildCommandArgs("slop", { repoRoot: "/repo", targetPaths: ["a.go"] }),
    ).toEqual(["slop", "-repo", "/repo", "-no-model", "-json", "a.go"]);
  });
});

describe("parseReviewJSON", () => {
  it("maps complete review findings with suggestion and end line", () => {
    const raw = JSON.stringify({
      result: "findings",
      complete: true,
      failed_stages: [],
      incomplete_reasons: [],
      findings: [
        {
          path: "internal/auth.go",
          line: 42,
          end_line: 45,
          severity: "critical",
          class: "security",
          title: "Token compared non-constant-time",
          rationale: "Use subtle.ConstantTimeCompare.",
          suggestion: "```go\nif subtle.ConstantTimeCompare(a, b) != 1 {\n```",
          source: "security-reviewer",
        },
      ],
    });
    const summary = parseReviewJSON(raw, "review");
    expect(summary.complete).toBe(true);
    expect(summary.findings).toHaveLength(1);
    expect(summary.findings[0]).toMatchObject({
      path: "internal/auth.go",
      line: 42,
      endLine: 45,
      severity: "critical",
      class: "security",
      source: "security-reviewer",
    });
  });

  it("never reports an incomplete empty review as complete", () => {
    const raw = JSON.stringify({
      result: "error",
      complete: false,
      incomplete_reasons: [{ kind: "stage", name: "review", detail: "provider timeout" }],
      findings: [],
    });
    const summary = parseReviewJSON(raw, "review");
    expect(summary.complete).toBe(false);
    expect(summary.findings).toHaveLength(0);
    expect(summary.incompleteReasons[0]?.detail).toBe("provider timeout");
  });

  it("rejects empty or non-JSON output loudly", () => {
    expect(() => parseReviewJSON("")).toThrow(/empty output/);
    expect(() => parseReviewJSON("not json")).toThrow(/invalid JSON/);
  });
});

describe("parseSecurityJSON", () => {
  it("preserves completeness, coverage note, and findings", () => {
    const raw = JSON.stringify({
      complete: false,
      failed: false,
      failed_stages: ["osv-scanner"],
      coverage_note: "osv-scanner did not run",
      findings: [
        {
          path: "secrets.env",
          line: 3,
          severity: "error",
          class: "security",
          title: "Hardcoded API key",
          rationale: "Remove secret from repository.",
        },
      ],
    });
    const summary = parseSecurityJSON(raw);
    expect(summary.complete).toBe(false);
    expect(summary.coverageNote).toBe("osv-scanner did not run");
    expect(summary.incompleteReasons).toEqual([
      { kind: "stage", name: "osv-scanner", detail: "stage did not complete" },
    ]);
    expect(summary.findings).toHaveLength(1);
    expect(summary.findings[0]?.source).toBe("security");
  });
});

describe("parseSlopJSON", () => {
  it("maps deterministic slop tells into info diagnostics", () => {
    const raw = JSON.stringify({
      files: 1,
      lines: 50,
      tells: [
        {
          path: "pkg/foo.go",
          line: 12,
          rule: "restating-comment",
          excerpt: "// SetName sets the name.",
          fix: "Delete the comment.",
        },
      ],
      model_ran: false,
    });
    const summary = parseSlopJSON(raw);
    expect(summary.complete).toBe(true);
    expect(summary.findings).toHaveLength(1);
    expect(summary.findings[0]).toMatchObject({
      path: "pkg/foo.go",
      line: 12,
      severity: "info",
      class: "slop",
      title: "AI slop tell: restating-comment",
      source: "slop/restating-comment",
    });
  });
});

describe("extractSuggestionCode", () => {
  it("strips fenced suggestion blocks and leaves plain snippets untouched", () => {
    expect(extractSuggestionCode("```suggestion\nreturn err\n```")).toBe("return err");
    expect(extractSuggestionCode("```go\nx := 1\ny := 2\n```")).toBe("x := 1\ny := 2");
    expect(extractSuggestionCode("plainLine()")).toBe("plainLine()");
  });

  it("normalizes unknown severities to warning", () => {
    expect(normalizeSeverity("CRITICAL")).toBe("critical");
    expect(normalizeSeverity("unknown")).toBe("warning");
  });
});

describe("runNitpick", () => {
  it("parses JSON output even when nitpick exits 1 (findings) or 2 (incomplete)", async () => {
    const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "nitpick-vscode-"));
    try {
      const bin = path.join(tmp, "fake-nitpick.sh");
      fs.writeFileSync(
        bin,
        `#!/bin/sh
echo '{"result":"findings","complete":true,"findings":[{"path":"a.go","line":7,"severity":"warning","class":"correctness","title":"Nil check","rationale":"Guard nil."}]}'
exit 1
`,
        { mode: 0o755 },
      );

      const repoRoot = path.join(tmp, "repo");
      fs.mkdirSync(repoRoot);
      const res = await runNitpick(bin, "review", { repoRoot });
      expect(res.exitCode).toBe(1);
      expect(res.summary.complete).toBe(true);
      expect(res.summary.findings).toHaveLength(1);
      expect(res.summary.findings[0]?.path).toBe("a.go");
    } finally {
      fs.rmSync(tmp, { recursive: true, force: true });
    }
  });

  it("surfaces a clear error when the binary is missing", async () => {
    await expect(
      runNitpick("/definitely/missing/nitpick-bin", "review", { repoRoot: os.tmpdir() }),
    ).rejects.toThrow(/Could not find/);
  });
});
