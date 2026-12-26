import { execFile } from "node:child_process";
import { resolveBinary } from "./binary";
import { buildCommandArgs, parseReviewJSON, parseSecurityJSON, parseSlopJSON } from "./parser";
import type { CommandOptions, RunMode, RunSummary } from "./types";

const MAX_OUTPUT_BYTES = 20 * 1024 * 1024;

export interface RunResult {
  summary: RunSummary;
  stderr: string;
  exitCode: number;
}

export async function runNitpick(
  binaryPath: string,
  mode: RunMode,
  opts: CommandOptions,
  signal?: AbortSignal,
): Promise<RunResult> {
  const args = buildCommandArgs(mode, opts);
  const binary = resolveBinary(binaryPath, {
    workspaceRoots: [opts.repoRoot, ...(opts.workspaceRoots ?? [])],
    cwd: opts.repoRoot,
  });

  const { stdout, stderr, exitCode } = await execFileSafe(
    binary,
    args,
    opts.repoRoot,
    signal,
  );

  // nitpick uses exit 1 for findings meeting fail_on and exit 2 for incomplete
  // runs while still emitting the structured JSON report on stdout. Only fail
  // before parsing when stdout is empty and the command errored out.
  if (stdout.trim() === "" && exitCode !== 0) {
    const detail = stderr.trim() || `exit code ${exitCode}`;
    throw new Error(`nitpick ${mode} failed: ${detail}`);
  }

  let summary: RunSummary;
  switch (mode) {
    case "review":
    case "review-base":
      summary = parseReviewJSON(stdout, mode);
      break;
    case "security":
      summary = parseSecurityJSON(stdout);
      break;
    case "slop":
      summary = parseSlopJSON(stdout);
      break;
  }

  return { summary, stderr, exitCode };
}

function execFileSafe(
  command: string,
  args: string[],
  cwd: string,
  signal?: AbortSignal,
): Promise<{ stdout: string; stderr: string; exitCode: number }> {
  return new Promise((resolve, reject) => {
    execFile(
      command,
      args,
      {
        cwd,
        maxBuffer: MAX_OUTPUT_BYTES,
        signal,
      },
      (err, stdout, stderr) => {
        if (!err) {
          resolve({ stdout, stderr, exitCode: 0 });
          return;
        }
        const code = (err as NodeJS.ErrnoException & { code?: number | string }).code;
        if (code === "ENOENT") {
          reject(
            new Error(
              `Could not find '${command}'. Install nitpick or set nitpick.binaryPath in settings.`,
            ),
          );
          return;
        }
        if (err.name === "AbortError") {
          reject(new Error("nitpick run cancelled"));
          return;
        }
        if (typeof code === "number") {
          resolve({ stdout, stderr, exitCode: code });
          return;
        }
        reject(err);
      },
    );
  });
}
