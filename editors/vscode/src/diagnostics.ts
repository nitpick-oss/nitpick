import * as path from "node:path";
import * as vscode from "vscode";
import type { NitpickFinding, Severity } from "./types";

export interface IndexedFinding {
  finding: NitpickFinding;
  diagnostic: vscode.Diagnostic;
}

export function mapSeverity(sev: Severity): vscode.DiagnosticSeverity {
  switch (sev) {
    case "critical":
    case "error":
      return vscode.DiagnosticSeverity.Error;
    case "warning":
      return vscode.DiagnosticSeverity.Warning;
    case "info":
      return vscode.DiagnosticSeverity.Information;
    case "nit":
      return vscode.DiagnosticSeverity.Hint;
  }
}

export class FindingsStore {
  private readonly byUri = new Map<string, IndexedFinding[]>();
  private allFindings: { uri: vscode.Uri; finding: NitpickFinding }[] = [];

  constructor(private readonly collection: vscode.DiagnosticCollection) {}

  clear(): void {
    this.byUri.clear();
    this.allFindings = [];
    this.collection.clear();
  }

  replaceAll(repoRoot: string, findings: NitpickFinding[]): void {
    this.clear();
    const grouped = new Map<string, { uri: vscode.Uri; entries: IndexedFinding[] }>();

    for (const finding of findings) {
      const absPath = path.isAbsolute(finding.path)
        ? finding.path
        : path.join(repoRoot, finding.path);
      const uri = vscode.Uri.file(absPath);
      const key = uri.toString();

      const startLine = Math.max(0, finding.line - 1);
      const endLine = finding.endLine && finding.endLine >= finding.line
        ? finding.endLine - 1
        : startLine;
      const range = new vscode.Range(startLine, 0, endLine, Number.MAX_SAFE_INTEGER);

      const message = finding.rationale && finding.rationale !== finding.title
        ? `${finding.title}\n${finding.rationale}`
        : finding.title;
      const diagnostic = new vscode.Diagnostic(range, message, mapSeverity(finding.severity));
      diagnostic.source = finding.source ? `nitpick (${finding.source})` : "nitpick";
      diagnostic.code = finding.class;

      let bucket = grouped.get(key);
      if (!bucket) {
        bucket = { uri, entries: [] };
        grouped.set(key, bucket);
      }
      bucket.entries.push({ finding, diagnostic });
      this.allFindings.push({ uri, finding });
    }

    for (const [key, bucket] of grouped) {
      this.byUri.set(key, bucket.entries);
      this.collection.set(
        bucket.uri,
        bucket.entries.map((entry) => entry.diagnostic),
      );
    }
  }

  replaceForFile(repoRoot: string, targetUri: vscode.Uri, findings: NitpickFinding[]): void {
    const targetKey = targetUri.toString();
    const entries: IndexedFinding[] = [];
    const retained = this.allFindings.filter((item) => item.uri.toString() !== targetKey);

    for (const finding of findings) {
      const absPath = path.isAbsolute(finding.path)
        ? finding.path
        : path.join(repoRoot, finding.path);
      const uri = vscode.Uri.file(absPath);
      if (uri.toString() !== targetKey) {
        continue;
      }
      const startLine = Math.max(0, finding.line - 1);
      const endLine = finding.endLine && finding.endLine >= finding.line
        ? finding.endLine - 1
        : startLine;
      const range = new vscode.Range(startLine, 0, endLine, Number.MAX_SAFE_INTEGER);
      const message = finding.rationale && finding.rationale !== finding.title
        ? `${finding.title}\n${finding.rationale}`
        : finding.title;
      const diagnostic = new vscode.Diagnostic(range, message, mapSeverity(finding.severity));
      diagnostic.source = finding.source ? `nitpick (${finding.source})` : "nitpick";
      diagnostic.code = finding.class;
      entries.push({ finding, diagnostic });
      retained.push({ uri: targetUri, finding });
    }

    this.allFindings = retained;
    if (entries.length === 0) {
      this.byUri.delete(targetKey);
      this.collection.delete(targetUri);
      return;
    }
    this.byUri.set(targetKey, entries);
    this.collection.set(
      targetUri,
      entries.map((entry) => entry.diagnostic),
    );
  }

  forDocument(uri: vscode.Uri): IndexedFinding[] {
    return this.byUri.get(uri.toString()) ?? [];
  }

  entries(): readonly { uri: vscode.Uri; finding: NitpickFinding }[] {
    return this.allFindings;
  }
}
