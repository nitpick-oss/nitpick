import * as vscode from "vscode";
import type { FindingsStore } from "./diagnostics";
import type { NitpickFinding, Severity } from "./types";

type TreeNode = FileNode | FindingNode;

interface FileNode {
  kind: "file";
  label: string;
  uri: vscode.Uri;
  findings: NitpickFinding[];
}

interface FindingNode {
  kind: "finding";
  uri: vscode.Uri;
  finding: NitpickFinding;
}

function severityIcon(sev: Severity): vscode.ThemeIcon {
  switch (sev) {
    case "critical":
    case "error":
      return new vscode.ThemeIcon("error");
    case "warning":
      return new vscode.ThemeIcon("warning");
    case "info":
      return new vscode.ThemeIcon("info");
    case "nit":
      return new vscode.ThemeIcon("lightbulb");
  }
}

export class FindingsTreeProvider implements vscode.TreeDataProvider<TreeNode> {
  private readonly emitter = new vscode.EventEmitter<TreeNode | undefined>();
  readonly onDidChangeTreeData = this.emitter.event;

  constructor(private readonly store: FindingsStore) {}

  refresh(): void {
    this.emitter.fire(undefined);
  }

  getTreeItem(element: TreeNode): vscode.TreeItem {
    if (element.kind === "file") {
      const item = new vscode.TreeItem(
        element.label,
        vscode.TreeItemCollapsibleState.Expanded,
      );
      item.description = `${element.findings.length}`;
      item.resourceUri = element.uri;
      item.iconPath = vscode.ThemeIcon.File;
      return item;
    }

    const f = element.finding;
    const item = new vscode.TreeItem(
      f.title,
      vscode.TreeItemCollapsibleState.None,
    );
    item.description = `L${f.line} · ${f.severity} · ${f.class}`;
    item.tooltip = f.rationale || f.title;
    item.iconPath = severityIcon(f.severity);
    const lineZero = Math.max(0, f.line - 1);
    item.command = {
      command: "vscode.open",
      title: "Open finding",
      arguments: [
        element.uri,
        {
          selection: new vscode.Range(lineZero, 0, lineZero, 0),
        },
      ],
    };
    return item;
  }

  getChildren(element?: TreeNode): TreeNode[] {
    if (!element) {
      const grouped = new Map<string, FileNode>();
      for (const { uri, finding } of this.store.entries()) {
        const key = uri.toString();
        let node = grouped.get(key);
        if (!node) {
          node = {
            kind: "file",
            label: finding.path,
            uri,
            findings: [],
          };
          grouped.set(key, node);
        }
        node.findings.push(finding);
      }
      return Array.from(grouped.values()).sort((a, b) =>
        a.label.localeCompare(b.label),
      );
    }

    if (element.kind === "file") {
      return element.findings
        .slice()
        .sort((a, b) => a.line - b.line)
        .map((finding) => ({
          kind: "finding",
          uri: element.uri,
          finding,
        }));
    }

    return [];
  }
}
