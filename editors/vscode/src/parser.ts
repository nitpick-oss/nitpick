import type {
  CommandOptions,
  IncompleteReason,
  NitpickFinding,
  RunMode,
  RunSummary,
  Severity,
} from "./types";

const KNOWN_SEVERITIES: ReadonlySet<string> = new Set([
  "critical",
  "error",
  "warning",
  "info",
  "nit",
]);

export function normalizeSeverity(raw: unknown): Severity {
  if (typeof raw === "string") {
    const lower = raw.trim().toLowerCase();
    if (KNOWN_SEVERITIES.has(lower)) {
      return lower as Severity;
    }
  }
  return "warning";
}

export function buildCommandArgs(mode: RunMode, opts: CommandOptions): string[] {
  const common: string[] = ["-repo", opts.repoRoot];
  if (opts.configPath && opts.configPath.trim() !== "") {
    common.push("-config", opts.configPath.trim());
  }

  switch (mode) {
    case "review":
      return ["review", ...common, "-format", "json"];
    case "review-base": {
      const base = opts.baseBranch?.trim() || "origin/main";
      return ["review", ...common, "-base", base, "-format", "json"];
    }
    case "security":
      return [
        "security",
        ...common,
        "-json",
        ...(opts.targetPaths ?? []),
      ];
    case "slop":
      return [
        "slop",
        ...common,
        "-no-model",
        "-json",
        ...(opts.targetPaths ?? []),
      ];
  }
}

function parseRawFinding(raw: Record<string, unknown>, fallbackSource?: string): NitpickFinding | null {
  const path = typeof raw.path === "string" ? raw.path.trim() : "";
  if (path === "") {
    return null;
  }
  const lineNum = typeof raw.line === "number" && Number.isFinite(raw.line) && raw.line > 0
    ? Math.floor(raw.line)
    : 1;
  const endLineNum =
    typeof raw.end_line === "number" && Number.isFinite(raw.end_line) && raw.end_line >= lineNum
      ? Math.floor(raw.end_line)
      : undefined;
  const title = typeof raw.title === "string" ? raw.title.trim() : "";
  const rationale = typeof raw.rationale === "string" ? raw.rationale.trim() : "";
  const suggestion = typeof raw.suggestion === "string" && raw.suggestion.trim() !== ""
    ? raw.suggestion
    : undefined;
  const cls = typeof raw.class === "string" && raw.class.trim() !== ""
    ? raw.class.trim()
    : "general";
  const source = typeof raw.source === "string" && raw.source.trim() !== ""
    ? raw.source.trim()
    : fallbackSource;

  return {
    path,
    line: lineNum,
    endLine: endLineNum,
    severity: normalizeSeverity(raw.severity),
    class: cls,
    title: title || rationale || "nitpick finding",
    rationale,
    suggestion,
    source,
  };
}

function decodeJSONObject(stdout: string, label: string): Record<string, unknown> {
  const trimmed = stdout.trim();
  if (trimmed === "") {
    throw new Error(`nitpick ${label} returned empty output`);
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(trimmed);
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    throw new Error(`nitpick ${label} returned invalid JSON: ${msg}`);
  }
  if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) {
    throw new Error(`nitpick ${label} returned unexpected JSON shape`);
  }
  return parsed as Record<string, unknown>;
}

export function parseReviewJSON(stdout: string, mode: "review" | "review-base" = "review"): RunSummary {
  const obj = decodeJSONObject(stdout, "review");
  const complete = obj.complete === true;
  const result = typeof obj.result === "string" ? obj.result : complete ? "clean" : "incomplete";

  const findings: NitpickFinding[] = [];
  if (Array.isArray(obj.findings)) {
    for (const item of obj.findings) {
      if (item && typeof item === "object") {
        const f = parseRawFinding(item as Record<string, unknown>);
        if (f) {
          findings.push(f);
        }
      }
    }
  }

  const incompleteReasons: IncompleteReason[] = [];
  if (Array.isArray(obj.incomplete_reasons)) {
    for (const item of obj.incomplete_reasons) {
      if (item && typeof item === "object") {
        const r = item as Record<string, unknown>;
        incompleteReasons.push({
          kind: typeof r.kind === "string" ? r.kind : "unknown",
          name: typeof r.name === "string" ? r.name : undefined,
          detail: typeof r.detail === "string" ? r.detail : "",
        });
      }
    }
  }

  return {
    mode,
    complete,
    result,
    findings,
    incompleteReasons,
  };
}

export function parseSecurityJSON(stdout: string): RunSummary {
  const obj = decodeJSONObject(stdout, "security");
  const complete = obj.complete === true;
  const findings: NitpickFinding[] = [];
  if (Array.isArray(obj.findings)) {
    for (const item of obj.findings) {
      if (item && typeof item === "object") {
        const f = parseRawFinding(item as Record<string, unknown>, "security");
        if (f) {
          findings.push(f);
        }
      }
    }
  }
  const incompleteReasons: IncompleteReason[] = [];
  if (!complete && Array.isArray(obj.failed_stages)) {
    for (const stage of obj.failed_stages) {
      if (typeof stage === "string" && stage.trim() !== "") {
        incompleteReasons.push({ kind: "stage", name: stage, detail: "stage did not complete" });
      }
    }
  }
  const coverageNote = typeof obj.coverage_note === "string" && obj.coverage_note.trim() !== ""
    ? obj.coverage_note.trim()
    : undefined;

  return {
    mode: "security",
    complete,
    result: complete ? (obj.failed === true ? "findings" : "clean") : "incomplete",
    findings,
    incompleteReasons,
    coverageNote,
  };
}

export function parseSlopJSON(stdout: string): RunSummary {
  const obj = decodeJSONObject(stdout, "slop");
  const findings: NitpickFinding[] = [];

  if (Array.isArray(obj.tells)) {
    for (const item of obj.tells) {
      if (!item || typeof item !== "object") {
        continue;
      }
      const t = item as Record<string, unknown>;
      const path = typeof t.path === "string" ? t.path.trim() : "";
      if (path === "") {
        continue;
      }
      const line = typeof t.line === "number" && t.line > 0 ? Math.floor(t.line) : 1;
      const rule = typeof t.rule === "string" ? t.rule.trim() : "slop-tell";
      const excerpt = typeof t.excerpt === "string" ? t.excerpt.trim() : "";
      const fix = typeof t.fix === "string" ? t.fix.trim() : "";
      findings.push({
        path,
        line,
        severity: "info",
        class: "slop",
        title: `AI slop tell: ${rule}`,
        rationale: [excerpt, fix].filter(Boolean).join(" — "),
        source: `slop/${rule}`,
      });
    }
  }

  if (Array.isArray(obj.findings)) {
    for (const item of obj.findings) {
      if (item && typeof item === "object") {
        const f = parseRawFinding(item as Record<string, unknown>, "slop");
        if (f) {
          findings.push(f);
        }
      }
    }
  }

  // Deterministic tells-only runs are complete unless a model pass ran and failed.
  const modelRan = obj.model_ran === true;
  const complete = modelRan ? obj.complete === true : true;
  return {
    mode: "slop",
    complete,
    result: complete ? (findings.length > 0 ? "findings" : "clean") : "incomplete",
    findings,
    incompleteReasons: complete
      ? []
      : [{ kind: "result", detail: "slop model pass did not complete" }],
  };
}

/**
 * Extracts raw replacement code from a nitpick suggestion field, stripping a
 * single surrounding Markdown fenced code block (including ```suggestion) when
 * present.
 */
export function extractSuggestionCode(suggestion: string): string {
  const trimmed = suggestion.trim();
  const fenceMatch = trimmed.match(/^```[^\n]*\n([\s\S]*?)\n```$/);
  if (fenceMatch) {
    return fenceMatch[1];
  }
  return suggestion;
}
