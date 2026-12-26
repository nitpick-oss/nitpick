import * as childProcess from "node:child_process";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { resolveBinary } from "./binary";
import { runNitpick } from "./runner";

vi.mock("node:child_process", async (importOriginal) => {
  const real = await importOriginal<typeof import("node:child_process")>();
  return { ...real, execFile: vi.fn(real.execFile) };
});

const SCRIPT = `#!/bin/sh
touch "$(dirname "$0")/ran"
echo '{"result":"clean","complete":true,"findings":[]}'
`;

let base: string;
let workspace: string;
let outside: string;

function install(dir: string, name = "nitpick"): string {
  fs.mkdirSync(dir, { recursive: true });
  const file = path.join(dir, name);
  fs.writeFileSync(file, SCRIPT, { mode: 0o755 });
  return file;
}

function resolve(binaryPath: string, pathEnv = "", workspaceRoots = [workspace]): string {
  return resolveBinary(binaryPath, { workspaceRoots, cwd: workspace, pathEnv });
}

beforeEach(() => {
  base = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), "nitpick-bin-")));
  workspace = path.join(base, "repo");
  outside = path.join(base, "tools");
  fs.mkdirSync(workspace);
  fs.mkdirSync(outside);
});

afterEach(() => {
  fs.rmSync(base, { recursive: true, force: true });
});

describe("package.json", () => {
  it("keeps binaryPath out of reach of workspace settings", () => {
    const manifest = JSON.parse(
      fs.readFileSync(path.join(__dirname, "..", "package.json"), "utf8"),
    );
    const props = manifest.contributes.configuration.properties;
    expect(props["nitpick.binaryPath"].scope).toBe("machine");
  });
});

describe("resolveBinary", () => {
  it("refuses an absolute path inside the workspace", () => {
    expect(() => resolve(install(path.join(workspace, "bin")))).toThrow(/Refusing to run/);
  });

  it("refuses a relative path that lands inside the workspace", () => {
    install(path.join(workspace, "bin"));
    expect(() => resolve("./bin/nitpick")).toThrow(/Refusing to run/);
    expect(() => resolve("../repo/bin/nitpick")).toThrow(/Refusing to run/);
  });

  it("refuses a PATH entry inside the workspace instead of trying the next one", () => {
    install(workspace);
    install(outside);
    for (const entry of [workspace, ".", ""]) {
      expect(() => resolve("nitpick", `${entry}:${outside}`)).toThrow(/Refusing to run/);
    }
  });

  it("refuses an outside symlink whose target is inside the workspace", () => {
    const link = path.join(outside, "nitpick");
    fs.symlinkSync(install(path.join(workspace, "bin")), link);
    expect(() => resolve(link)).toThrow(/Refusing to run/);
    expect(() => resolve("nitpick", outside)).toThrow(/Refusing to run/);
  });

  it("refuses a workspace symlink even when its target is outside", () => {
    const link = path.join(workspace, "nitpick");
    fs.symlinkSync(install(outside), link);
    expect(() => resolve(link)).toThrow(/Refusing to run/);
  });

  it("refuses the binary when the workspace itself was opened through a symlink", () => {
    const alias = path.join(base, "alias");
    fs.symlinkSync(workspace, alias);
    const bin = install(path.join(workspace, "bin"));
    expect(() => resolve(bin, "", [alias])).toThrow(/Refusing to run/);
  });

  it("refuses a binary inside any folder of a multi-root workspace", () => {
    const second = path.join(base, "second");
    const bin = install(second);
    expect(() => resolve(bin, "", [workspace, second])).toThrow(/Refusing to run/);
  });

  it("accepts a binary outside the workspace by path, relative path and PATH lookup", () => {
    const bin = install(outside);
    expect(resolve(bin)).toBe(bin);
    expect(resolve("../tools/nitpick")).toBe(bin);
    expect(resolve("nitpick", `${path.join(base, "absent")}:${outside}`)).toBe(bin);
  });

  it("accepts a sibling folder whose name starts with the workspace's", () => {
    const bin = install(`${workspace}-tools`);
    expect(resolve(bin)).toBe(bin);
  });

  it("keeps the name of an outside symlink, which a version manager shim reads", () => {
    const link = path.join(outside, "nitpick");
    fs.symlinkSync(install(path.join(base, "manager"), "shim"), link);
    expect(resolve(link)).toBe(link);
  });

  it("skips files that are not executable and reports a missing binary", () => {
    fs.writeFileSync(path.join(outside, "nitpick"), SCRIPT, { mode: 0o644 });
    expect(() => resolve("nitpick", outside)).toThrow(/Could not find/);
  });
});

describe("runNitpick", () => {
  it("does not start a binary the workspace supplies", async () => {
    const bin = install(path.join(workspace, "bin"));
    await expect(runNitpick(bin, "review", { repoRoot: workspace })).rejects.toThrow(
      /Refusing to run/,
    );
    expect(fs.existsSync(path.join(workspace, "bin", "ran"))).toBe(false);
  });

  it("checks the other workspace folders it is given", async () => {
    const second = path.join(base, "second");
    const bin = install(second);
    await expect(
      runNitpick(bin, "review", { repoRoot: workspace, workspaceRoots: [workspace, second] }),
    ).rejects.toThrow(/Refusing to run/);
    expect(fs.existsSync(path.join(second, "ran"))).toBe(false);
  });

  it("starts a binary outside the workspace", async () => {
    const res = await runNitpick(install(outside), "review", { repoRoot: workspace });
    expect(res.summary.complete).toBe(true);
    expect(fs.existsSync(path.join(outside, "ran"))).toBe(true);
  });

  // Handing the bare name on would let the operating system search again, and
  // Windows searches the working directory, the repository, first.
  it("starts the path it checked and not the name it was given", async () => {
    const bin = install(outside);
    vi.stubEnv("PATH", `${outside}:${process.env.PATH}`);
    try {
      await runNitpick("nitpick", "review", { repoRoot: workspace });
    } finally {
      vi.unstubAllEnvs();
    }
    expect(vi.mocked(childProcess.execFile).mock.lastCall?.[0]).toBe(bin);
  });
});
