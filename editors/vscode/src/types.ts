export type Severity = "critical" | "error" | "warning" | "info" | "nit";

export type RunMode = "review" | "review-base" | "security" | "slop";

export interface NitpickFinding {
  path: string;
  line: number;
  endLine?: number;
  severity: Severity;
  class: string;
  title: string;
  rationale: string;
  suggestion?: string;
  source?: string;
}

export interface IncompleteReason {
  kind: string;
  name?: string;
  detail: string;
}

export interface RunSummary {
  mode: RunMode;
  complete: boolean;
  result: string;
  findings: NitpickFinding[];
  incompleteReasons: IncompleteReason[];
  coverageNote?: string;
}

export interface CommandOptions {
  repoRoot: string;
  /** Every open workspace folder; repoRoot alone when unset. */
  workspaceRoots?: string[];
  configPath?: string;
  baseBranch?: string;
  targetPaths?: string[];
}
