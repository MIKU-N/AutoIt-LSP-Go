import * as os from 'node:os';
import * as path from 'node:path';
import * as vscode from 'vscode';
import { isAnyAbsolutePath, isExistingFile } from './config';
import type { ResolvedAutoItConfig } from './config';
import type { AutoItProcessRunner } from './processRunner';

const STATUS_TIMEOUT_MS = 2000;
const PARAMETER_PAD_LENGTH = 21;

function requireWindows(actionName: string): boolean {
  if (process.platform !== 'win32') {
    void vscode.window.showWarningMessage(
      vscode.l10n.t(
        'AutoIt: "{0}" requires Windows and a local AutoIt3 installation.',
        actionName,
      ),
    );
    return false;
  }
  return true;
}

function parseConsoleParams(raw: string): string[] {
  const result: string[] = [];
  if (!raw || !raw.trim()) {
    return result;
  }

  let current = '';
  let quoteChar: '"' | "'" | null = null;

  for (let i = 0; i < raw.length; i += 1) {
    const ch = raw[i];
    if (quoteChar !== null) {
      if (ch === quoteChar) {
        quoteChar = null;
      } else {
        current += ch;
      }
    } else if (ch === '"' || ch === "'") {
      quoteChar = ch;
    } else if (/\s/.test(ch)) {
      if (current.length > 0) {
        result.push(current);
        current = '';
      }
    } else {
      current += ch;
    }
  }

  if (current.length > 0) {
    result.push(current);
  }
  return result;
}

async function prepareSavedScript(
  actionName: string,
  requireCleanSave: boolean,
): Promise<{ document: vscode.TextDocument; filePath: string } | undefined> {
  const editor = vscode.window.activeTextEditor;
  if (!editor) {
    void vscode.window.showErrorMessage(
      vscode.l10n.t('AutoIt ({0}): No active editor found.', actionName),
    );
    return undefined;
  }

  const { document } = editor;
  if (document.isUntitled) {
    void vscode.window.showErrorMessage(
      vscode.l10n.t(
        'AutoIt ({0}): Please save "{1}" before running this command.',
        actionName,
        document.fileName,
      ),
    );
    return undefined;
  }

  const filePath = document.uri.fsPath;
  if (document.uri.scheme !== 'file' || !filePath || filePath.includes('\0')) {
    void vscode.window.showErrorMessage(
      vscode.l10n.t('AutoIt ({0}): Invalid file path.', actionName),
    );
    return undefined;
  }

  const saved = await document.save();
  if (!saved && document.isDirty) {
    if (requireCleanSave) {
      void vscode.window.showErrorMessage(
        vscode.l10n.t('AutoIt ({0}): Failed to save "{1}". Aborting.', actionName, filePath),
      );
      return undefined;
    }
    void vscode.window.showWarningMessage(
      vscode.l10n.t(
        'AutoIt ({0}): File failed to save; using last saved contents of "{1}".',
        actionName,
        path.basename(filePath),
      ),
    );
  }

  return { document, filePath };
}

function resolveIncludeTarget(
  rawTarget: string,
  isLibrary: boolean,
  documentPath: string,
  config: ResolvedAutoItConfig,
): string | undefined {
  const trimmed = rawTarget.trim();
  if (!trimmed) {
    return undefined;
  }

  const normalizedTarget =
    process.platform === 'win32' ? trimmed : trimmed.replaceAll('\\', path.sep);

  if (isAnyAbsolutePath(normalizedTarget) && isExistingFile(normalizedTarget)) {
    return normalizedTarget;
  }

  const docDir = documentPath ? path.dirname(documentPath) : '';
  const searchDirs: string[] = [];

  if (isLibrary) {
    if (config.standardIncludeDir) {
      searchDirs.push(config.standardIncludeDir);
    }
    searchDirs.push(...config.userIncludePaths);
    searchDirs.push(...config.includePaths);
    if (docDir) {
      searchDirs.push(docDir);
    }
  } else {
    if (docDir) {
      searchDirs.push(docDir);
    }
    searchDirs.push(...config.userIncludePaths);
    if (config.standardIncludeDir) {
      searchDirs.push(config.standardIncludeDir);
    }
    searchDirs.push(...config.includePaths);
  }

  const seen = new Set<string>();
  for (const dir of searchDirs) {
    if (!dir) {
      continue;
    }
    const key = process.platform === 'win32' ? dir.toLowerCase() : dir;
    if (seen.has(key)) {
      continue;
    }
    seen.add(key);

    const candidate = path.resolve(dir, normalizedTarget);
    if (isExistingFile(candidate)) {
      return candidate;
    }
  }

  return undefined;
}

function stripInlineComment(line: string): string {
  let quote: '"' | "'" | null = null;
  for (let i = 0; i < line.length; i += 1) {
    const ch = line[i];
    if (quote !== null) {
      if (ch === quote) {
        if (line[i + 1] === quote) {
          i += 1;
        } else {
          quote = null;
        }
      }
    } else if (ch === '"' || ch === "'") {
      quote = ch;
    } else if (ch === ';') {
      return line.slice(0, i);
    }
  }
  return line;
}

function readLogicalLine(document: vscode.TextDocument, startLine: number): string {
  let combined = '';
  let lineIndex = startLine;
  while (lineIndex < document.lineCount) {
    const codePart = stripInlineComment(document.lineAt(lineIndex).text).trimEnd();
    if (/(?:^|\s)_$/.test(codePart)) {
      combined += codePart.slice(0, -1).trimEnd() + ' ';
      lineIndex += 1;
    } else {
      combined += codePart;
      break;
    }
  }
  return combined;
}

function splitParameterList(rawParams: string): string[] {
  const params: string[] = [];
  let current = '';
  let quote: '"' | "'" | null = null;
  let parenDepth = 0;
  let bracketDepth = 0;

  for (let i = 0; i < rawParams.length; i += 1) {
    const ch = rawParams[i];
    if (quote !== null) {
      current += ch;
      if (ch === quote) {
        if (rawParams[i + 1] === quote) {
          current += rawParams[i + 1];
          i += 1;
        } else {
          quote = null;
        }
      }
    } else if (ch === '"' || ch === "'") {
      quote = ch;
      current += ch;
    } else if (ch === '(') {
      parenDepth += 1;
      current += ch;
    } else if (ch === ')' && parenDepth > 0) {
      parenDepth -= 1;
      current += ch;
    } else if (ch === '[') {
      bracketDepth += 1;
      current += ch;
    } else if (ch === ']' && bracketDepth > 0) {
      bracketDepth -= 1;
      current += ch;
    } else if (ch === ',' && parenDepth === 0 && bracketDepth === 0) {
      const trimmed = current.trim();
      if (trimmed) {
        params.push(trimmed);
      }
      current = '';
    } else {
      current += ch;
    }
  }

  const trimmed = current.trim();
  if (trimmed) {
    params.push(trimmed);
  }
  return params;
}

function findTopLevelEquals(param: string): number {
  let quote: '"' | "'" | null = null;
  let parenDepth = 0;
  let bracketDepth = 0;
  for (let i = 0; i < param.length; i += 1) {
    const ch = param[i];
    if (quote !== null) {
      if (ch === quote) {
        if (param[i + 1] === quote) {
          i += 1;
        } else {
          quote = null;
        }
      }
    } else if (ch === '"' || ch === "'") {
      quote = ch;
    } else if (ch === '(') {
      parenDepth += 1;
    } else if (ch === ')' && parenDepth > 0) {
      parenDepth -= 1;
    } else if (ch === '[') {
      bracketDepth += 1;
    } else if (ch === ']' && bracketDepth > 0) {
      bracketDepth -= 1;
    } else if (ch === '=' && parenDepth === 0 && bracketDepth === 0) {
      return i;
    }
  }
  return -1;
}

function safeOsUsername(): string {
  try {
    return os.userInfo().username || '';
  } catch {
    return '';
  }
}

function buildFunctionHeader(funcName: string, rawParams: string, author: string): string {
  const hdrType = funcName.startsWith('__')
    ? '#INTERNAL_USE_ONLY# '
    : '#FUNCTION# =========';

  const paramList = splitParameterList(rawParams);
  let syntaxBegin = `${funcName}(`;
  let syntaxEnd = ')';
  let paramsOut = 'None';

  if (paramList.length > 0) {
    const formattedLines = paramList.map((rawParam, index) => {
      let working = rawParam.trim();
      let isByRef = false;
      let isConst = false;

      // Consume leading Const / ByRef qualifiers in any order.
      let matchedModifier = true;
      while (matchedModifier) {
        matchedModifier = false;
        const byRefMatch = /^byref\s+/i.exec(working);
        if (byRefMatch) {
          isByRef = true;
          working = working.slice(byRefMatch[0].length).trim();
          matchedModifier = true;
          continue;
        }
        const constMatch = /^const\s+/i.exec(working);
        if (constMatch) {
          isConst = true;
          working = working.slice(constMatch[0].length).trim();
          matchedModifier = true;
        }
      }

      const eqIndex = findTopLevelEquals(working);
      let varName = working;
      let defaultVal: string | undefined;
      if (eqIndex !== -1) {
        varName = working.slice(0, eqIndex).trim();
        defaultVal = working.slice(eqIndex + 1).trim();
      }

      const qualifiers: string[] = [];
      if (isConst) {
        qualifiers.push('Const');
      }
      if (isByRef) {
        qualifiers.push('ByRef');
      }
      const qualifierPrefix = qualifiers.length > 0 ? `${qualifiers.join(' ')} ` : '';

      const sep = index > 0 ? ', ' : '';
      if (defaultVal !== undefined) {
        syntaxBegin += `${index > 0 ? ' [' : '['}${sep}${qualifierPrefix}${varName} = ${defaultVal}`;
        syntaxEnd = `]${syntaxEnd}`;
      } else {
        syntaxBegin += `${sep}${qualifierPrefix}${varName}`;
      }

      const tags: string[] = [];
      if (isByRef) {
        tags.push(isConst ? '[in/out const]' : '[in/out]');
      } else if (isConst) {
        tags.push('[const]');
      }
      if (defaultVal !== undefined) {
        tags.push(`[optional] Default is ${defaultVal}.`);
      }

      const desc = tags.length > 0 ? `- ${tags.join(' ')}` : '- ';
      return `${varName.padEnd(PARAMETER_PAD_LENGTH)}${desc}`;
    });

    paramsOut = formattedLines.join('\n;                  ');
  }

  const syntaxOut = `${syntaxBegin}${syntaxEnd}`;
  const creator = author.trim() || safeOsUsername() || 'Your Name';

  return (
    `; ${hdrType}===========================================================================================================\n` +
    `; Name ..........: ${funcName}\n` +
    `; Description ...:\n` +
    `; Syntax ........: ${syntaxOut}\n` +
    `; Parameters ....: ${paramsOut}\n` +
    `; Return values .: None\n` +
    `; Author ........: ${creator}\n` +
    `; Modified ......:\n` +
    `; Remarks .......:\n` +
    `; Related .......:\n` +
    `; Link ..........:\n` +
    `; Example .......: No\n` +
    `; ===============================================================================================================================\n`
  );
}

/**
 * Registers all AutoIt3 workflow commands (Windows tool runners + cross-platform editor helpers).
 */
export function registerAutoItCommands(
  getConfig: () => ResolvedAutoItConfig,
  processRunner: AutoItProcessRunner,
): vscode.Disposable[] {
  const disposables: vscode.Disposable[] = [];

  // 1. Run Script (F5)
  disposables.push(
    vscode.commands.registerCommand('autoit.runScript', async () => {
      const actionName = vscode.l10n.t('Run Script');
      if (!requireWindows(actionName)) {
        return;
      }
      const prepared = await prepareSavedScript(actionName, false);
      if (!prepared) {
        return;
      }
      const config = getConfig();
      const userParams = parseConsoleParams(config.consoleParams);

      vscode.window.setStatusBarMessage(
        vscode.l10n.t('AutoIt: Running script...'),
        STATUS_TIMEOUT_MS,
      );

      if (isExistingFile(config.wrapperPath)) {
        const args = [config.wrapperPath, '/run', '/prod', '/ErrorStdOut', '/in', prepared.filePath];
        if (userParams.length > 0) {
          args.push('/UserParams', ...userParams);
        }
        processRunner.runTool({
          executable: config.aiPath,
          args,
          scriptPath: prepared.filePath,
          label: actionName,
        });
      } else {
        // Fallback for vanilla AutoIt3 installations without SciTE4AutoIt3 AutoIt3Wrapper.
        const args = ['/ErrorStdOut', prepared.filePath, ...userParams];
        processRunner.runTool({
          executable: config.aiPath,
          args,
          scriptPath: prepared.filePath,
          label: actionName,
        });
      }
    }),
  );

  // 2. Compile (Ctrl+F7)
  disposables.push(
    vscode.commands.registerCommand('autoit.compile', async () => {
      const actionName = vscode.l10n.t('Compile');
      if (!requireWindows(actionName)) {
        return;
      }
      const prepared = await prepareSavedScript(actionName, false);
      if (!prepared) {
        return;
      }
      const config = getConfig();
      if (!isExistingFile(config.wrapperPath)) {
        void vscode.window.showErrorMessage(
          vscode.l10n.t(
            'AutoIt ({0}): AutoIt3Wrapper.au3 not found at "{1}". Configure "autoit.wrapperPath" or install SciTE4AutoIt3.',
            actionName,
            config.wrapperPath,
          ),
        );
        return;
      }

      vscode.window.setStatusBarMessage(
        vscode.l10n.t('AutoIt: Compiling script...'),
        STATUS_TIMEOUT_MS,
      );
      processRunner.runTool({
        executable: config.aiPath,
        args: [config.wrapperPath, '/ShowGui', '/prod', '/in', prepared.filePath],
        scriptPath: prepared.filePath,
        label: actionName,
      });
    }),
  );

  // 3. Build (F7)
  disposables.push(
    vscode.commands.registerCommand('autoit.build', async () => {
      const actionName = vscode.l10n.t('Build');
      if (!requireWindows(actionName)) {
        return;
      }
      const prepared = await prepareSavedScript(actionName, false);
      if (!prepared) {
        return;
      }
      const config = getConfig();
      if (!isExistingFile(config.wrapperPath)) {
        void vscode.window.showErrorMessage(
          vscode.l10n.t(
            'AutoIt ({0}): AutoIt3Wrapper.au3 not found at "{1}". Configure "autoit.wrapperPath" or install SciTE4AutoIt3.',
            actionName,
            config.wrapperPath,
          ),
        );
        return;
      }

      vscode.window.setStatusBarMessage(
        vscode.l10n.t('AutoIt: Building script...'),
        STATUS_TIMEOUT_MS,
      );
      processRunner.runTool({
        executable: config.aiPath,
        args: [config.wrapperPath, '/NoStatus', '/prod', '/in', prepared.filePath],
        scriptPath: prepared.filePath,
        label: actionName,
      });
    }),
  );

  // 4. Check Syntax (Ctrl+F5)
  disposables.push(
    vscode.commands.registerCommand('autoit.check', async () => {
      const actionName = vscode.l10n.t('Check Syntax');
      if (!requireWindows(actionName)) {
        return;
      }
      const prepared = await prepareSavedScript(actionName, true);
      if (!prepared) {
        return;
      }
      const config = getConfig();
      vscode.window.setStatusBarMessage(
        vscode.l10n.t('AutoIt: Checking syntax...'),
        STATUS_TIMEOUT_MS,
      );

      if (isExistingFile(config.wrapperPath)) {
        processRunner.runTool({
          executable: config.aiPath,
          args: [config.wrapperPath, '/AU3check', '/prod', '/in', prepared.filePath],
          scriptPath: prepared.filePath,
          label: actionName,
        });
      } else if (isExistingFile(config.checkPath)) {
        const args: string[] = [];
        for (const inc of config.includePaths) {
          args.push('-I', inc);
        }
        args.push(prepared.filePath);
        processRunner.runTool({
          executable: config.checkPath,
          args,
          scriptPath: prepared.filePath,
          label: actionName,
        });
      } else {
        void vscode.window.showErrorMessage(
          vscode.l10n.t(
            'AutoIt ({0}): Neither AutoIt3Wrapper ("{1}") nor AU3Check ("{2}") was found.',
            actionName,
            config.wrapperPath,
            config.checkPath,
          ),
        );
      }
    }),
  );

  // 5. Tidy (Ctrl+T)
  disposables.push(
    vscode.commands.registerCommand('autoit.tidy', async () => {
      const actionName = vscode.l10n.t('Tidy');
      if (!requireWindows(actionName)) {
        return;
      }
      const prepared = await prepareSavedScript(actionName, true);
      if (!prepared) {
        return;
      }
      const config = getConfig();
      if (!isExistingFile(config.wrapperPath)) {
        void vscode.window.showErrorMessage(
          vscode.l10n.t(
            'AutoIt ({0}): AutoIt3Wrapper.au3 not found at "{1}". Configure "autoit.wrapperPath" or install SciTE4AutoIt3.',
            actionName,
            config.wrapperPath,
          ),
        );
        return;
      }

      vscode.window.setStatusBarMessage(vscode.l10n.t('AutoIt: Running Tidy...'), STATUS_TIMEOUT_MS);
      processRunner.runTool({
        executable: config.aiPath,
        args: [config.wrapperPath, '/Tidy', '/in', prepared.filePath],
        scriptPath: prepared.filePath,
        label: actionName,
      });
    }),
  );

  // 6. Help (F1)
  disposables.push(
    vscode.commands.registerCommand('autoit.help', () => {
      const actionName = vscode.l10n.t('Help');
      if (!requireWindows(actionName)) {
        return;
      }
      const config = getConfig();
      const editor = vscode.window.activeTextEditor;
      let query = '';
      if (editor) {
        const wordRange = editor.document.getWordRangeAtPosition(editor.selection.active);
        if (wordRange) {
          query = editor.document.getText(wordRange).trim();
        }
      }

      if (query) {
        vscode.window.setStatusBarMessage(
          vscode.l10n.t('AutoIt: Opening Help for "{0}"...', query),
          STATUS_TIMEOUT_MS,
        );
        processRunner.launchDetached(config.helpPath, [query], undefined, actionName);
      } else {
        processRunner.launchDetached(config.helpPath, [], undefined, actionName);
      }
    }),
  );

  // 7. Au3Info (Ctrl+F6)
  disposables.push(
    vscode.commands.registerCommand('autoit.au3Info', () => {
      const actionName = vscode.l10n.t('Au3Info');
      if (!requireWindows(actionName)) {
        return;
      }
      const config = getConfig();
      processRunner.launchDetached(config.infoPath, [], undefined, actionName);
    }),
  );

  // 8. Koda Form Designer (Alt+M)
  disposables.push(
    vscode.commands.registerCommand('autoit.koda', () => {
      const actionName = vscode.l10n.t('Koda Form Designer');
      if (!requireWindows(actionName)) {
        return;
      }
      const config = getConfig();
      const activeDoc = vscode.window.activeTextEditor?.document;
      const activeFile = activeDoc?.uri.scheme === 'file' ? activeDoc.uri.fsPath : undefined;
      const cwd =
        (activeFile ? path.dirname(activeFile) : undefined) ??
        vscode.workspace.workspaceFolders?.[0]?.uri.fsPath;
      processRunner.launchDetached(config.kodaPath, [], cwd, actionName);
    }),
  );

  // 9. Open Include File (Alt+I) — cross-platform
  disposables.push(
    vscode.commands.registerCommand('autoit.openInclude', async () => {
      const editor = vscode.window.activeTextEditor;
      if (!editor) {
        void vscode.window.showErrorMessage(vscode.l10n.t('AutoIt: No active editor found.'));
        return;
      }

      const lineText = editor.document.lineAt(editor.selection.active.line).text;
      const match = /^\s*#include\s+(?:<([^>\r\n]+)>|"([^"\r\n]+)"|'([^'\r\n]+)')/i.exec(lineText);
      if (!match) {
        void vscode.window.showErrorMessage(
          vscode.l10n.t('AutoIt: Cursor is not on an #include line.'),
        );
        return;
      }

      const isLibrary = match[1] !== undefined;
      const includeTarget = match[1] ?? match[2] ?? match[3] ?? '';
      const resolved = resolveIncludeTarget(
        includeTarget,
        isLibrary,
        editor.document.uri.fsPath,
        getConfig(),
      );

      if (!resolved) {
        void vscode.window.showErrorMessage(
          vscode.l10n.t('AutoIt: Unable to locate #include "{0}".', includeTarget),
        );
        return;
      }

      try {
        const doc = await vscode.workspace.openTextDocument(vscode.Uri.file(resolved));
        await vscode.window.showTextDocument(doc);
      } catch (err) {
        const message = err instanceof Error ? err.message : String(err);
        void vscode.window.showErrorMessage(
          vscode.l10n.t('AutoIt: Failed to open "{0}": {1}', resolved, message),
        );
      }
    }),
  );

  // 10. Insert Function Header (Ctrl+Alt+H) — cross-platform
  disposables.push(
    vscode.commands.registerCommand('autoit.insertHeader', async () => {
      const editor = vscode.window.activeTextEditor;
      if (!editor) {
        void vscode.window.showErrorMessage(vscode.l10n.t('AutoIt: No active editor found.'));
        return;
      }

      const currentLine = editor.selection.active.line;
      const logicalLine = readLogicalLine(editor.document, currentLine);
      const funcMatch =
        /^\s*(?:volatile\s+)?func\s+(?:volatile\s+)?([A-Za-z_]\w*)\s*\((.*)\)(?:\s+volatile)?\s*$/i.exec(
          logicalLine,
        );

      if (!funcMatch) {
        void vscode.window.showErrorMessage(
          vscode.l10n.t('AutoIt: Cursor is not on a Func definition line.'),
        );
        return;
      }

      const funcName = funcMatch[1];
      const rawParams = funcMatch[2] ?? '';
      const header = buildFunctionHeader(funcName, rawParams, getConfig().udfCreator);

      await editor.edit(editBuilder => {
        editBuilder.insert(new vscode.Position(currentLine, 0), header);
      });
    }),
  );

  // 11. Kill Running Script (Ctrl+Break)
  disposables.push(
    vscode.commands.registerCommand('autoit.killScript', async () => {
      const activeFile = vscode.window.activeTextEditor?.document.uri.fsPath;
      const stopped = await processRunner.killScript(activeFile);
      if (stopped) {
        vscode.window.setStatusBarMessage(
          vscode.l10n.t('AutoIt: Stopping script...'),
          STATUS_TIMEOUT_MS,
        );
      } else {
        void vscode.window.showInformationMessage(
          vscode.l10n.t('AutoIt: No script is currently running.'),
        );
      }
    }),
  );

  return disposables;
}
