import * as vscode from "vscode";
import { NitpickCodeActionProvider } from "./codeActions";
import { FindingsStore } from "./diagnostics";
import { FindingsTreeProvider } from "./findingsTree";
import { runNitpick } from "./runner";
import type { RunMode, RunSummary } from "./types";

export function activate(context: vscode.ExtensionContext): void {
  const collection = vscode.languages.createDiagnosticCollection("nitpick");
  const store = new FindingsStore(collection);
  const tree = new FindingsTreeProvider(store);
  const output = vscode.window.createOutputChannel("nitpick");
  const statusBar = vscode.window.createStatusBarItem(vscode.StatusBarAlignment.Left, 100);
  statusBar.command = "nitpick.reviewWorkingTree";
  statusBar.text = "$(checklist) nitpick";
  statusBar.tooltip = "Run nitpick review on the working tree";
  statusBar.show();

  let activeController: AbortController | undefined;

  const execute = async (mode: RunMode, targetPaths?: string[]): Promise<void> => {
    const folder = vscode.workspace.workspaceFolders?.[0];
    if (!folder) {
      void vscode.window.showErrorMessage("nitpick: Open a workspace folder first.");
      return;
    }
    const cfg = vscode.workspace.getConfiguration("nitpick", folder.uri);
    const binaryPath = cfg.get<string>("binaryPath", "nitpick").trim() || "nitpick";
    const configPath = cfg.get<string>("configPath", "").trim();
    const baseBranch = cfg.get<string>("baseBranch", "origin/main").trim() || "origin/main";

    if (activeController) {
      activeController.abort();
    }
    const controller = new AbortController();
    activeController = controller;

    statusBar.text = `$(sync~spin) nitpick: running ${mode}…`;
    output.appendLine(`[nitpick] starting ${mode} in ${folder.uri.fsPath}`);

    try {
      const result = await vscode.window.withProgress(
        {
          location: vscode.ProgressLocation.Notification,
          title: `nitpick: running ${mode}`,
          cancellable: true,
        },
        async (_progress, token) => {
          token.onCancellationRequested(() => controller.abort());
          return runNitpick(
            binaryPath,
            mode,
            {
              repoRoot: folder.uri.fsPath,
              workspaceRoots: workspaceRoots(),
              configPath: configPath || undefined,
              baseBranch,
              targetPaths,
            },
            controller.signal,
          );
        },
      );

      if (result.stderr.trim() !== "") {
        output.appendLine(result.stderr.trim());
      }
      store.replaceAll(folder.uri.fsPath, result.summary.findings);
      tree.refresh();
      updateStatusBar(statusBar, result.summary);

      if (!result.summary.complete) {
        const detail =
          result.summary.coverageNote ||
          result.summary.incompleteReasons.map((r) => r.detail || r.name).filter(Boolean).join("; ") ||
          "one or more stages did not complete";
        void vscode.window.showWarningMessage(
          `nitpick ${mode} was incomplete (${result.summary.findings.length} finding(s)): ${detail}`,
        );
      }
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      output.appendLine(`[nitpick] error: ${msg}`);
      statusBar.text = "$(error) nitpick: error";
      statusBar.tooltip = msg;
      void vscode.window.showErrorMessage(msg);
    } finally {
      if (activeController === controller) {
        activeController = undefined;
      }
    }
  };

  context.subscriptions.push(
    collection,
    output,
    statusBar,
    vscode.window.registerTreeDataProvider("nitpick.findings", tree),
    vscode.languages.registerCodeActionsProvider(
      { scheme: "file" },
      new NitpickCodeActionProvider(store),
      { providedCodeActionKinds: NitpickCodeActionProvider.providedCodeActionKinds },
    ),
    vscode.commands.registerCommand("nitpick.reviewWorkingTree", () => execute("review")),
    vscode.commands.registerCommand("nitpick.reviewAgainstBase", () => execute("review-base")),
    vscode.commands.registerCommand("nitpick.securityScan", () => execute("security")),
    vscode.commands.registerCommand("nitpick.checkSlop", () => execute("slop")),
    vscode.commands.registerCommand("nitpick.clearDiagnostics", () => {
      store.clear();
      tree.refresh();
      statusBar.text = "$(checklist) nitpick";
      statusBar.tooltip = "Run nitpick review on the working tree";
    }),
    vscode.workspace.onDidSaveTextDocument(async (doc) => {
      if (doc.uri.scheme !== "file" || activeController) {
        return;
      }
      const folder = vscode.workspace.getWorkspaceFolder(doc.uri);
      if (!folder) {
        return;
      }
      const cfg = vscode.workspace.getConfiguration("nitpick", doc.uri);
      if (!cfg.get<boolean>("runSlopOnSave", false)) {
        return;
      }
      const binaryPath = cfg.get<string>("binaryPath", "nitpick").trim() || "nitpick";
      const configPath = cfg.get<string>("configPath", "").trim();
      try {
        const result = await runNitpick(binaryPath, "slop", {
          repoRoot: folder.uri.fsPath,
          workspaceRoots: workspaceRoots(),
          configPath: configPath || undefined,
          targetPaths: [doc.uri.fsPath],
        });
        store.replaceForFile(folder.uri.fsPath, doc.uri, result.summary.findings);
        tree.refresh();
      } catch (err) {
        const msg = err instanceof Error ? err.message : String(err);
        output.appendLine(`[nitpick] on-save slop check failed: ${msg}`);
      }
    }),
  );
}

function workspaceRoots(): string[] {
  return (vscode.workspace.workspaceFolders ?? []).map((f) => f.uri.fsPath);
}

function updateStatusBar(item: vscode.StatusBarItem, summary: RunSummary): void {
  const count = summary.findings.length;
  // Never present an incomplete run as a clean pass even when findings is empty.
  if (!summary.complete) {
    item.text = `$(warning) nitpick: incomplete (${count})`;
    item.tooltip =
      summary.coverageNote ||
      summary.incompleteReasons.map((r) => r.detail || r.name).filter(Boolean).join("; ") ||
      "Review did not complete";
    return;
  }
  if (count === 0) {
    item.text = "$(check) nitpick: 0 findings";
    item.tooltip = `Last ${summary.mode} completed with no findings`;
    return;
  }
  item.text = `$(warning) nitpick: ${count} finding(s)`;
  item.tooltip = `Last ${summary.mode} completed with ${count} finding(s)`;
}

export function deactivate(): void {
  // Subscriptions are disposed automatically by VS Code.
}
