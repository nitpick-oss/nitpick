import * as vscode from "vscode";
import type { FindingsStore } from "./diagnostics";
import { extractSuggestionCode } from "./parser";

export class NitpickCodeActionProvider implements vscode.CodeActionProvider {
  static readonly providedCodeActionKinds = [vscode.CodeActionKind.QuickFix];

  constructor(private readonly store: FindingsStore) {}

  provideCodeActions(
    document: vscode.TextDocument,
    range: vscode.Range | vscode.Selection,
    context: vscode.CodeActionContext,
  ): vscode.CodeAction[] {
    const entries = this.store.forDocument(document.uri);
    if (entries.length === 0) {
      return [];
    }

    const actions: vscode.CodeAction[] = [];
    for (const { finding, diagnostic } of entries) {
      if (!finding.suggestion) {
        continue;
      }
      const overlaps =
        context.diagnostics.includes(diagnostic) ||
        diagnostic.range.intersection(range) !== undefined;
      if (!overlaps) {
        continue;
      }

      const startLine = Math.max(0, Math.min(finding.line - 1, document.lineCount - 1));
      const rawEnd = finding.endLine && finding.endLine >= finding.line
        ? finding.endLine - 1
        : startLine;
      const endLine = Math.max(startLine, Math.min(rawEnd, document.lineCount - 1));
      const replaceRange = new vscode.Range(
        startLine,
        0,
        endLine,
        document.lineAt(endLine).text.length,
      );

      const action = new vscode.CodeAction(
        `nitpick: Apply suggestion — ${finding.title}`,
        vscode.CodeActionKind.QuickFix,
      );
      action.diagnostics = [diagnostic];
      const edit = new vscode.WorkspaceEdit();
      edit.replace(document.uri, replaceRange, extractSuggestionCode(finding.suggestion));
      action.edit = edit;
      actions.push(action);
    }

    return actions;
  }
}
