import * as fs from "node:fs";
import * as path from "node:path";

export interface ResolveOptions {
  /** Every open workspace folder. A binary inside any of them is refused. */
  workspaceRoots: string[];
  /** Directory a relative path is resolved against: the child's working directory. */
  cwd: string;
  pathEnv?: string;
  platform?: NodeJS.Platform;
}

/**
 * Resolves the configured binary to an absolute path and refuses one that the
 * workspace supplies. Opening a cloned repository must not be enough to run a
 * program that repository contains, so the refusal is an error and not a
 * fall-through to the next PATH entry.
 */
export function resolveBinary(binaryPath: string, opts: ResolveOptions): string {
  const platform = opts.platform ?? process.platform;
  const found = candidates(binaryPath, opts, platform).find((c) => isExecutable(c, platform));
  if (found === undefined) {
    throw new Error(
      `Could not find '${binaryPath}'. Install nitpick or set nitpick.binaryPath in settings.`,
    );
  }

  // Both spellings are compared: the path as named, so a link the repository
  // ships is refused wherever it points, and the target, so a link outside the
  // workspace cannot lead back into it.
  const spellings = [found, fs.realpathSync.native(found)];
  for (const root of opts.workspaceRoots) {
    const roots = [path.resolve(root), realpathOrSelf(root)];
    if (spellings.some((file) => roots.some((dir) => isInside(dir, file)))) {
      throw new Error(
        `Refusing to run '${found}': it is inside the workspace folder '${root}'. ` +
          "Install nitpick outside the workspace or set nitpick.binaryPath in user settings.",
      );
    }
  }

  // The path as named and not its target: version managers install shims that
  // are links to one program, which picks the tool from the name it is run as.
  return found;
}

function candidates(binaryPath: string, opts: ResolveOptions, platform: NodeJS.Platform): string[] {
  const windows = platform === "win32";
  const named = binaryPath.includes("/") || (windows && binaryPath.includes("\\"));
  const bases =
    named || path.isAbsolute(binaryPath)
      ? [path.resolve(opts.cwd, binaryPath)]
      : (opts.pathEnv ?? process.env.PATH ?? "")
          .split(windows ? ";" : ":")
          // An empty PATH entry means the working directory, as it does to execvp.
          .map((dir) => path.resolve(opts.cwd, dir, binaryPath));
  // execFile runs only .exe and .com on Windows without a shell.
  return windows ? bases.flatMap((b) => [b, `${b}.exe`, `${b}.com`]) : bases;
}

function isExecutable(file: string, platform: NodeJS.Platform): boolean {
  try {
    if (platform === "win32" && !/\.(exe|com)$/i.test(file)) {
      return false;
    }
    fs.accessSync(file, fs.constants.X_OK);
    return fs.statSync(file).isFile();
  } catch {
    return false;
  }
}

function realpathOrSelf(dir: string): string {
  try {
    return fs.realpathSync.native(dir);
  } catch {
    return path.resolve(dir);
  }
}

function isInside(dir: string, file: string): boolean {
  const rel = path.relative(dir, file);
  return rel !== ".." && !rel.startsWith(`..${path.sep}`) && !path.isAbsolute(rel);
}
