import * as path from 'node:path';
import * as vscode from 'vscode';
import { isAnyAbsolutePath, isExistingFile, resolveVariables } from './config';
import type { ResolvedAutoItConfig } from './config';
import type { BinaryResolution } from './extension';

const DEBUG_TYPE = 'autoit';
const HAS_BREAKPOINTS_CONTEXT = 'autoit.hasBreakpoints';
const ENABLE_CODELENS_SETTING = 'debug.enableCodeLens';
const ENABLE_CODELENS_FULL_SETTING = 'autoit.debug.enableCodeLens';

const BLOCK_COMMENT_START_RE = /^#(?:cs|comments-start)(?:$|[\s;])/i;
const BLOCK_COMMENT_END_RE = /^#(?:ce|comments-end)(?:$|[\s;])/i;
const FUNC_HEADER_START_RE = /^(?:volatile\s+)?func\b/i;
const FUNC_HEADER_RE =
  /^\s*(?:volatile\s+)?func\s+(?:volatile\s+)?([A-Za-z_]\w*)\s*\((.*)\)(?:\s+volatile)?\s*$/i;
const ENDFUNC_RE = /^endfunc$/i;
const NON_EXEC_KEYWORD_RE =
  /^(?:case|else|elseif|endif|endswitch|endselect|next|wend|endwith)(?:$|\s)/i;

/**
 * Parsed AutoIt `Func` parameter metadata used for CodeLens tooltips and `Debug Func` prompts.
 */
export interface AutoItFunctionParam {
  raw: string;
  name: string;
  defaultValue?: string;
}

/**
 * Parsed AutoIt `Func` declaration metadata used by the CodeLens provider and `autoit.debugFunction`.
 */
export interface AutoItFunctionInfo {
  name: string;
  /** 0-based line of the `Func` header. */
  declLine: number;
  /** 0-based final line of the `Func` header (handles `_` continuations). */
  signatureEndLine: number;
  /** 0-based line of the matching `EndFunc` (or last document line if unclosed). */
  endLine: number;
  /** 0-based line of the first executable statement inside the function body, if any. */
  firstExecLine?: number;
  rawParams: string;
  params: AutoItFunctionParam[];
  signature: string;
}

/**
 * Launch configuration arguments accepted by `autoit-lsp --dap`.
 * Must stay in sync with `LaunchRequestArguments` in `server/internal/dap/protocol.go`
 * and `contributes.debuggers[0].configurationAttributes.launch` in `package.json`.
 */
export interface AutoItDebugConfiguration extends vscode.DebugConfiguration {
  type: 'autoit';
  request: 'launch';
  name: string;
  program?: string;
  args?: string[];
  entryFunction?: string;
  entryArgs?: string;
  cwd?: string;
  aiPath?: string;
  useX64?: 'auto' | boolean;
  includePaths?: string[];
  stopOnEntry?: boolean;
  justMyCode?: boolean;
  runAsAdmin?: boolean;
  expectElevation?: boolean;
  followElevation?: boolean;
  elevationTimeoutMs?: number;
  outputCodePage?: string;
}

function normalizePathForCompare(filePath: string): string {
  const resolved = path.resolve(filePath);
  return process.platform === 'win32' ? resolved.toLowerCase() : resolved;
}

function sameUri(a: vscode.Uri, b: vscode.Uri): boolean {
  if (a.scheme === 'file' && b.scheme === 'file') {
    return normalizePathForCompare(a.fsPath) === normalizePathForCompare(b.fsPath);
  }
  return a.toString() === b.toString();
}

function isDebugCodeLensEnabled(): boolean {
  return vscode.workspace.getConfiguration('autoit').get<boolean>(ENABLE_CODELENS_SETTING, true);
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

function readLogicalLineWithRange(
  document: vscode.TextDocument,
  startLine: number,
): { text: string; endLine: number } {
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
  return {
    text: combined,
    endLine: Math.min(lineIndex, Math.max(0, document.lineCount - 1)),
  };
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

function parseFunctionParams(rawParams: string): AutoItFunctionParam[] {
  return splitParameterList(rawParams).map(raw => {
    let working = raw.trim();
    let matchedModifier = true;
    while (matchedModifier) {
      matchedModifier = false;
      const modifierMatch = /^(?:byref|const)\s+/i.exec(working);
      if (modifierMatch) {
        working = working.slice(modifierMatch[0].length).trim();
        matchedModifier = true;
      }
    }

    const eqIndex = findTopLevelEquals(working);
    if (eqIndex !== -1) {
      return {
        raw,
        name: working.slice(0, eqIndex).trim(),
        defaultValue: working.slice(eqIndex + 1).trim(),
      };
    }

    return {
      raw,
      name: working,
    };
  });
}

/**
 * Parses `Func` declarations in an AutoIt document while skipping `;` comments
 * and nested `#cs`/`#comments-start` .. `#ce`/`#comments-end` block comments.
 */
export function parseAutoItFunctions(document: vscode.TextDocument): AutoItFunctionInfo[] {
  const functions: AutoItFunctionInfo[] = [];
  let blockCommentDepth = 0;
  let currentFunc: AutoItFunctionInfo | null = null;

  const finalizeCurrentFunc = (endLine: number): void => {
    if (!currentFunc) {
      return;
    }
    currentFunc.endLine = Math.max(currentFunc.signatureEndLine, endLine);
    functions.push(currentFunc);
    currentFunc = null;
  };

  for (let lineIndex = 0; lineIndex < document.lineCount; lineIndex += 1) {
    const rawLine = document.lineAt(lineIndex).text;
    const trimmedStart = rawLine.trimStart();

    if (BLOCK_COMMENT_START_RE.test(trimmedStart)) {
      blockCommentDepth += 1;
      continue;
    }
    if (blockCommentDepth > 0) {
      if (BLOCK_COMMENT_END_RE.test(trimmedStart)) {
        blockCommentDepth -= 1;
      }
      continue;
    }
    if (BLOCK_COMMENT_END_RE.test(trimmedStart)) {
      continue;
    }

    const code = stripInlineComment(rawLine).trim();
    if (!code) {
      continue;
    }

    if (currentFunc && ENDFUNC_RE.test(code)) {
      finalizeCurrentFunc(lineIndex);
      continue;
    }

    if (FUNC_HEADER_START_RE.test(code)) {
      const logical = readLogicalLineWithRange(document, lineIndex);
      const funcMatch = FUNC_HEADER_RE.exec(logical.text);
      if (funcMatch) {
        if (currentFunc) {
          finalizeCurrentFunc(Math.max(currentFunc.signatureEndLine, lineIndex - 1));
        }

        const name = funcMatch[1];
        const rawParams = (funcMatch[2] ?? '').trim();
        const params = parseFunctionParams(rawParams);
        const formattedParams = params.map(param => param.raw).join(', ');
        currentFunc = {
          name,
          declLine: lineIndex,
          signatureEndLine: logical.endLine,
          endLine: logical.endLine,
          rawParams,
          params,
          signature: `${name}(${formattedParams})`,
        };
        lineIndex = logical.endLine;
        continue;
      }
    }

    if (
      currentFunc &&
      currentFunc.firstExecLine === undefined &&
      !code.startsWith('#') &&
      !NON_EXEC_KEYWORD_RE.test(code)
    ) {
      currentFunc.firstExecLine = lineIndex;
    }
  }

  if (currentFunc) {
    finalizeCurrentFunc(Math.max(0, document.lineCount - 1));
  }

  return functions;
}

function findSourceBreakpointsAtLine(uri: vscode.Uri, line: number): vscode.SourceBreakpoint[] {
  return vscode.debug.breakpoints.filter((bp): bp is vscode.SourceBreakpoint => {
    if (!(bp instanceof vscode.SourceBreakpoint)) {
      return false;
    }
    return sameUri(bp.location.uri, uri) && bp.location.range.start.line === line;
  });
}

function toggleSourceBreakpointAtLine(uri: vscode.Uri, line: number): boolean {
  const existing = findSourceBreakpointsAtLine(uri, line);
  if (existing.length > 0) {
    vscode.debug.removeBreakpoints(existing);
    return false;
  }
  const location = new vscode.Location(uri, new vscode.Position(line, 0));
  vscode.debug.addBreakpoints([new vscode.SourceBreakpoint(location, true)]);
  return true;
}

function isAutoItFunctionInfo(value: unknown): value is AutoItFunctionInfo {
  if (!value || typeof value !== 'object') {
    return false;
  }
  const candidate = value as Partial<AutoItFunctionInfo>;
  return typeof candidate.name === 'string' && candidate.name.length > 0;
}

function requireActiveSavedAutoItEditorForBreakpoints(): vscode.TextEditor | undefined {
  const editor = vscode.window.activeTextEditor;
  if (!editor || editor.document.languageId !== 'autoit' || editor.document.uri.scheme !== 'file') {
    void vscode.window.showErrorMessage(
      vscode.l10n.t('AutoIt Debugger: Open a saved AutoIt (.au3) script to manage breakpoints.'),
    );
    return undefined;
  }
  return editor;
}

function requireWindowsForDebug(): boolean {
  if (process.platform !== 'win32') {
    void vscode.window.showWarningMessage(
      vscode.l10n.t(
        'AutoIt: Interactive debugging requires Windows and a local AutoIt3 installation.',
      ),
    );
    return false;
  }
  return true;
}

async function saveDocumentIfDirty(
  document: vscode.TextDocument,
  displayPath: string,
): Promise<boolean> {
  if (!document.isDirty) {
    return true;
  }
  const saved = await document.save();
  if (!saved && document.isDirty) {
    void vscode.window.showErrorMessage(
      vscode.l10n.t('AutoIt Debugger: Failed to save "{0}". Aborting debug session.', displayPath),
    );
    return false;
  }
  return true;
}

async function prepareAutoItDocument(
  targetUri?: vscode.Uri,
): Promise<{ document: vscode.TextDocument; filePath: string } | undefined> {
  let document: vscode.TextDocument | undefined;
  if (targetUri instanceof vscode.Uri) {
    if (targetUri.scheme !== 'file') {
      void vscode.window.showErrorMessage(
        vscode.l10n.t('AutoIt ({0}): Invalid file path.', vscode.l10n.t('Debug Script')),
      );
      return undefined;
    }
    const targetKey = normalizePathForCompare(targetUri.fsPath);
    document = vscode.workspace.textDocuments.find(
      doc => doc.uri.scheme === 'file' && normalizePathForCompare(doc.uri.fsPath) === targetKey,
    );
    if (!document) {
      try {
        document = await vscode.workspace.openTextDocument(targetUri);
      } catch {
        void vscode.window.showErrorMessage(
          vscode.l10n.t('AutoIt Debugger: Script file not found: "{0}".', targetUri.fsPath),
        );
        return undefined;
      }
    }
  } else {
    document = vscode.window.activeTextEditor?.document;
  }

  if (!document || document.languageId !== 'autoit') {
    void vscode.window.showErrorMessage(
      vscode.l10n.t('AutoIt Debugger: Open an AutoIt (.au3) script to start debugging.'),
    );
    return undefined;
  }

  if (document.isUntitled) {
    void vscode.window.showErrorMessage(
      vscode.l10n.t('AutoIt Debugger: Please save "{0}" before debugging.', document.fileName),
    );
    return undefined;
  }

  const filePath = document.uri.fsPath;
  if (document.uri.scheme !== 'file' || !filePath || filePath.includes('\0')) {
    void vscode.window.showErrorMessage(
      vscode.l10n.t('AutoIt ({0}): Invalid file path.', vscode.l10n.t('Debug Script')),
    );
    return undefined;
  }

  if (!(await saveDocumentIfDirty(document, filePath))) {
    return undefined;
  }

  return { document, filePath };
}

async function prepareActiveAutoItDocument(): Promise<
  { document: vscode.TextDocument; filePath: string } | undefined
> {
  return prepareAutoItDocument();
}

async function syncBreakpointContext(): Promise<void> {
  const hasAny = vscode.debug.breakpoints.length > 0;
  try {
    await vscode.commands.executeCommand('setContext', HAS_BREAKPOINTS_CONTEXT, hasAny);
  } catch {
    // Ignore context update errors during extension host shutdown.
  }
}

class AutoItDebugAdapterDescriptorFactory implements vscode.DebugAdapterDescriptorFactory {
  private readonly resolveBinary: () => BinaryResolution;

  constructor(resolveBinary: () => BinaryResolution) {
    this.resolveBinary = resolveBinary;
  }

  public createDebugAdapterDescriptor(
    _session: vscode.DebugSession,
    _executable: vscode.DebugAdapterExecutable | undefined,
  ): vscode.ProviderResult<vscode.DebugAdapterDescriptor> {
    const resolution = this.resolveBinary();
    if (!resolution.binaryPath) {
      if (resolution.customOverrideMissing) {
        void vscode.window.showErrorMessage(
          vscode.l10n.t(
            'AutoIt Debugger: Configured server binary not found at "{0}" (autoit.lsp.path).',
            resolution.customOverrideMissing,
          ),
        );
      } else {
        void vscode.window.showErrorMessage(
          vscode.l10n.t(
            'AutoIt Debugger: Server binary not found. Set "autoit.lsp.path" to a valid autoit-lsp binary or reinstall the extension.',
          ),
        );
      }
      return undefined;
    }

    return new vscode.DebugAdapterExecutable(resolution.binaryPath, ['--dap']);
  }
}

class AutoItDebugConfigurationProvider implements vscode.DebugConfigurationProvider {
  private readonly getConfig: () => ResolvedAutoItConfig;

  constructor(getConfig: () => ResolvedAutoItConfig) {
    this.getConfig = getConfig;
  }

  public provideDebugConfigurations(
    _folder: vscode.WorkspaceFolder | undefined,
    _token?: vscode.CancellationToken,
  ): vscode.ProviderResult<vscode.DebugConfiguration[]> {
    return [
      {
        type: DEBUG_TYPE,
        request: 'launch',
        name: vscode.l10n.t('AutoIt: Debug Current Script'),
        program: '${file}',
        cwd: '${fileDirname}',
        stopOnEntry: false,
        justMyCode: true,
      },
      {
        type: DEBUG_TYPE,
        request: 'launch',
        name: vscode.l10n.t('AutoIt: Debug Current Script (Administrator)'),
        program: '${file}',
        cwd: '${fileDirname}',
        runAsAdmin: true,
        stopOnEntry: false,
        justMyCode: true,
      },
    ];
  }

  public async resolveDebugConfiguration(
    _folder: vscode.WorkspaceFolder | undefined,
    rawConfig: vscode.DebugConfiguration,
    _token?: vscode.CancellationToken,
  ): Promise<vscode.DebugConfiguration | undefined> {
    if (!requireWindowsForDebug()) {
      return undefined;
    }

    const config = rawConfig as Partial<AutoItDebugConfiguration>;

    // Launched directly without a launch.json configuration (e.g., F5 with breakpoints).
    if (!config.type && !config.request && !config.name) {
      const prepared = await prepareActiveAutoItDocument();
      if (!prepared) {
        return undefined;
      }
      config.type = DEBUG_TYPE;
      config.request = 'launch';
      config.name = vscode.l10n.t('AutoIt: Debug Current Script');
      config.program = prepared.filePath;
    } else {
      if (!config.type) {
        config.type = DEBUG_TYPE;
      }
      if (!config.request) {
        config.request = 'launch';
      }
      if (config.request !== 'launch') {
        void vscode.window.showErrorMessage(
          vscode.l10n.t(
            'AutoIt Debugger: Unsupported debug request "{0}". Only "launch" is supported.',
            String(config.request),
          ),
        );
        return undefined;
      }

      const rawProgram = typeof config.program === 'string' ? config.program.trim() : '';
      if (!rawProgram || rawProgram === '${file}') {
        const prepared = await prepareActiveAutoItDocument();
        if (!prepared) {
          return undefined;
        }
        if (!rawProgram) {
          config.program = prepared.filePath;
        }
      } else {
        const activeDoc = vscode.window.activeTextEditor?.document;
        if (
          activeDoc &&
          activeDoc.languageId === 'autoit' &&
          activeDoc.uri.scheme === 'file' &&
          activeDoc.isDirty
        ) {
          if (!(await saveDocumentIfDirty(activeDoc, activeDoc.uri.fsPath))) {
            return undefined;
          }
        }
      }
    }

    // Auto-fill defaults from resolved extension settings when not explicitly set in launch.json.
    const extConfig = this.getConfig();
    if ((typeof config.aiPath !== 'string' || !config.aiPath.trim()) && extConfig.aiPath) {
      config.aiPath = extConfig.aiPath;
    }
    if (config.includePaths === undefined) {
      config.includePaths = [...extConfig.includePaths];
    }
    if (
      (typeof config.outputCodePage !== 'string' || !config.outputCodePage.trim()) &&
      extConfig.outputCodePage
    ) {
      config.outputCodePage = extConfig.outputCodePage;
    }

    return config as vscode.DebugConfiguration;
  }

  public async resolveDebugConfigurationWithSubstitutedVariables(
    folder: vscode.WorkspaceFolder | undefined,
    rawConfig: vscode.DebugConfiguration,
    _token?: vscode.CancellationToken,
  ): Promise<vscode.DebugConfiguration | undefined> {
    const config = rawConfig as Partial<AutoItDebugConfiguration>;
    const folderPath = folder?.uri.fsPath;

    let program = typeof config.program === 'string' ? config.program.trim() : '';
    if (program) {
      program = resolveVariables(program, folderPath).trim();
    }
    if (!program || program.includes('\0')) {
      void vscode.window.showErrorMessage(
        vscode.l10n.t('AutoIt Debugger: Missing or invalid "program" path in debug configuration.'),
      );
      return undefined;
    }

    if (!isAnyAbsolutePath(program) && folderPath) {
      program = path.resolve(folderPath, program);
    }
    config.program = program;

    // Ensure the target script is saved if it is open and dirty in the workspace.
    const targetKey = normalizePathForCompare(program);
    const openDoc = vscode.workspace.textDocuments.find(
      doc => doc.uri.scheme === 'file' && normalizePathForCompare(doc.uri.fsPath) === targetKey,
    );
    if (openDoc && !(await saveDocumentIfDirty(openDoc, program))) {
      return undefined;
    }

    if (!isExistingFile(program)) {
      void vscode.window.showErrorMessage(
        vscode.l10n.t('AutoIt Debugger: Script file not found: "{0}".', program),
      );
      return undefined;
    }

    // Default cwd to the entry script directory after variable substitution.
    if (typeof config.cwd !== 'string' || !config.cwd.trim()) {
      config.cwd = path.dirname(program);
    } else {
      config.cwd = resolveVariables(config.cwd.trim(), folderPath).trim() || path.dirname(program);
    }

    if (typeof config.aiPath === 'string' && config.aiPath.trim()) {
      config.aiPath = resolveVariables(config.aiPath.trim(), folderPath).trim();
    }

    if (Array.isArray(config.includePaths)) {
      config.includePaths = config.includePaths
        .filter((item): item is string => typeof item === 'string')
        .map(item => resolveVariables(item.trim(), folderPath).trim())
        .filter(Boolean);
    }

    if (typeof config.entryFunction === 'string') {
      const trimmedEntryFunction = config.entryFunction.trim();
      config.entryFunction = trimmedEntryFunction || undefined;
    }

    if (typeof config.entryArgs === 'string') {
      config.entryArgs = config.entryArgs.trim();
    }

    return config as vscode.DebugConfiguration;
  }
}

class AutoItDebugCodeLensProvider implements vscode.CodeLensProvider, vscode.Disposable {
  private readonly onDidChangeEmitter = new vscode.EventEmitter<void>();

  public readonly onDidChangeCodeLenses: vscode.Event<void> = this.onDidChangeEmitter.event;

  public refresh(): void {
    this.onDidChangeEmitter.fire();
  }

  public dispose(): void {
    this.onDidChangeEmitter.dispose();
  }

  public provideCodeLenses(
    document: vscode.TextDocument,
    token: vscode.CancellationToken,
  ): vscode.CodeLens[] {
    if (token.isCancellationRequested || !isDebugCodeLensEnabled()) {
      return [];
    }

    const functions = parseAutoItFunctions(document);
    const lenses: vscode.CodeLens[] = [];

    for (const fn of functions) {
      if (token.isCancellationRequested) {
        return [];
      }

      const range = new vscode.Range(fn.declLine, 0, fn.declLine, 0);
      lenses.push(
        new vscode.CodeLens(range, {
          title: `$(debug-alt) ${vscode.l10n.t('Debug Func')}`,
          tooltip: vscode.l10n.t('Debug function {0}', fn.signature),
          command: 'autoit.debugFunction',
          arguments: [document.uri, fn],
        }),
      );

      if (fn.firstExecLine !== undefined) {
        const hasBreakpoint = findSourceBreakpointsAtLine(document.uri, fn.firstExecLine).length > 0;
        const oneBasedLine = String(fn.firstExecLine + 1);
        lenses.push(
          new vscode.CodeLens(range, {
            title: hasBreakpoint
              ? `$(debug-breakpoint-disabled) ${vscode.l10n.t('Remove Breakpoint')}`
              : `$(debug-breakpoint) ${vscode.l10n.t('Breakpoint')}`,
            tooltip: hasBreakpoint
              ? vscode.l10n.t('Remove breakpoint at line {0}', oneBasedLine)
              : vscode.l10n.t('Add breakpoint at line {0}', oneBasedLine),
            command: 'autoit.toggleFunctionBreakpoint',
            arguments: [document.uri, fn.firstExecLine],
          }),
        );
      }
    }

    return lenses;
  }
}

async function resolveTargetFunctionForDebug(
  document: vscode.TextDocument,
  filePath: string,
  funcArg?: AutoItFunctionInfo | string,
): Promise<AutoItFunctionInfo | undefined> {
  const functions = parseAutoItFunctions(document);

  if (isAutoItFunctionInfo(funcArg)) {
    const exactMatch =
      functions.find(
        fn =>
          fn.declLine === funcArg.declLine &&
          fn.name.toLowerCase() === funcArg.name.toLowerCase(),
      ) ?? functions.find(fn => fn.name.toLowerCase() === funcArg.name.toLowerCase());
    return exactMatch ?? funcArg;
  }

  if (typeof funcArg === 'string' && funcArg.trim()) {
    const targetLower = funcArg.trim().toLowerCase();
    const byName = functions.find(fn => fn.name.toLowerCase() === targetLower);
    if (byName) {
      return byName;
    }
  }

  if (functions.length === 0) {
    void vscode.window.showErrorMessage(
      vscode.l10n.t('AutoIt Debugger: No Func definitions found in "{0}".', path.basename(filePath)),
    );
    return undefined;
  }

  const activeEditor = vscode.window.activeTextEditor;
  if (activeEditor && sameUri(activeEditor.document.uri, document.uri)) {
    const cursorLine = activeEditor.selection.active.line;
    const enclosing = functions.find(
      fn => cursorLine >= fn.declLine && cursorLine <= fn.endLine,
    );
    if (enclosing) {
      return enclosing;
    }
  }

  const items = functions.map(fn => ({
    label: `$(symbol-function) ${fn.signature}`,
    description: vscode.l10n.t('Line {0}', String(fn.declLine + 1)),
    fn,
  }));
  const picked = await vscode.window.showQuickPick(items, {
    title: vscode.l10n.t('AutoIt: Debug Function'),
    placeHolder: vscode.l10n.t('Select a function to debug'),
    matchOnDescription: true,
  });

  return picked?.fn;
}

/**
 * Registers the AutoIt3 DAP adapter factory, launch configuration provider,
 * function CodeLens provider, smart F5 `autoit.hasBreakpoints` context tracker,
 * and AutoIt debugging / quick breakpoint commands.
 */
export function registerAutoItDebugger(
  getConfig: () => ResolvedAutoItConfig,
  resolveBinary: () => BinaryResolution,
): vscode.Disposable[] {
  const disposables: vscode.Disposable[] = [];
  const codeLensProvider = new AutoItDebugCodeLensProvider();
  disposables.push(codeLensProvider);

  disposables.push(
    vscode.languages.registerCodeLensProvider(
      { scheme: 'file', language: 'autoit' },
      codeLensProvider,
    ),
  );

  disposables.push(
    vscode.workspace.onDidChangeConfiguration(event => {
      if (event.affectsConfiguration(ENABLE_CODELENS_FULL_SETTING)) {
        codeLensProvider.refresh();
      }
    }),
  );

  void syncBreakpointContext();
  disposables.push(
    vscode.debug.onDidChangeBreakpoints(() => {
      void syncBreakpointContext();
      codeLensProvider.refresh();
    }),
  );

  disposables.push(
    vscode.debug.registerDebugAdapterDescriptorFactory(
      DEBUG_TYPE,
      new AutoItDebugAdapterDescriptorFactory(resolveBinary),
    ),
  );

  disposables.push(
    vscode.debug.registerDebugConfigurationProvider(
      DEBUG_TYPE,
      new AutoItDebugConfigurationProvider(getConfig),
    ),
  );

  disposables.push(
    vscode.commands.registerCommand('autoit.debugScript', async () => {
      if (!requireWindowsForDebug()) {
        return;
      }
      const prepared = await prepareActiveAutoItDocument();
      if (!prepared) {
        return;
      }

      const folder = vscode.workspace.getWorkspaceFolder(prepared.document.uri);
      const debugConfig: AutoItDebugConfiguration = {
        type: DEBUG_TYPE,
        request: 'launch',
        name: vscode.l10n.t('AutoIt: Debug Current Script'),
        program: prepared.filePath,
        cwd: path.dirname(prepared.filePath),
      };

      await vscode.debug.startDebugging(folder, debugConfig);
    }),
  );

  disposables.push(
    vscode.commands.registerCommand(
      'autoit.debugFunction',
      async (uriArg?: vscode.Uri, funcArg?: AutoItFunctionInfo | string) => {
        if (!requireWindowsForDebug()) {
          return;
        }
        const prepared = await prepareAutoItDocument(
          uriArg instanceof vscode.Uri ? uriArg : undefined,
        );
        if (!prepared) {
          return;
        }

        const targetFunc = await resolveTargetFunctionForDebug(
          prepared.document,
          prepared.filePath,
          funcArg,
        );
        if (!targetFunc) {
          return;
        }

        let entryArgs: string | undefined;
        if (targetFunc.params.length > 0) {
          const allHaveDefaults = targetFunc.params.every(
            param => param.defaultValue !== undefined,
          );
          const defaultPrefill = allHaveDefaults
            ? targetFunc.params.map(param => param.defaultValue ?? '').join(', ')
            : '';
          const placeHolder = targetFunc.params
            .map(param => param.defaultValue ?? param.name)
            .join(', ');

          const rawArgs = await vscode.window.showInputBox({
            title: vscode.l10n.t('AutoIt: Debug Function'),
            prompt: vscode.l10n.t(
              'Enter AutoIt arguments for {0} (leave empty for defaults / no arguments)',
              targetFunc.signature,
            ),
            value: defaultPrefill,
            placeHolder,
          });
          if (rawArgs === undefined) {
            return;
          }
          const trimmedArgs = rawArgs.trim();
          if (trimmedArgs) {
            entryArgs = trimmedArgs;
          }
        }

        const folder = vscode.workspace.getWorkspaceFolder(prepared.document.uri);
        const debugConfig: AutoItDebugConfiguration = {
          type: DEBUG_TYPE,
          request: 'launch',
          name: vscode.l10n.t('AutoIt: Debug Function ({0})', targetFunc.name),
          program: prepared.filePath,
          cwd: path.dirname(prepared.filePath),
          entryFunction: targetFunc.name,
          ...(entryArgs !== undefined ? { entryArgs } : {}),
        };

        await vscode.debug.startDebugging(folder, debugConfig);
      },
    ),
  );

  disposables.push(
    vscode.commands.registerCommand(
      'autoit.toggleFunctionBreakpoint',
      (uri?: vscode.Uri, line?: number) => {
        if (
          !(uri instanceof vscode.Uri) ||
          typeof line !== 'number' ||
          !Number.isInteger(line) ||
          line < 0
        ) {
          return;
        }
        toggleSourceBreakpointAtLine(uri, line);
      },
    ),
  );

  disposables.push(
    vscode.commands.registerCommand('autoit.toggleBreakpoint', () => {
      const editor = requireActiveSavedAutoItEditorForBreakpoints();
      if (!editor) {
        return;
      }
      toggleSourceBreakpointAtLine(editor.document.uri, editor.selection.active.line);
    }),
  );

  disposables.push(
    vscode.commands.registerCommand('autoit.addConditionalBreakpoint', async () => {
      const editor = requireActiveSavedAutoItEditorForBreakpoints();
      if (!editor) {
        return;
      }

      const { uri } = editor.document;
      const line = editor.selection.active.line;
      const existing = findSourceBreakpointsAtLine(uri, line);
      const existingCondition =
        existing.find(bp => typeof bp.condition === 'string' && bp.condition.trim().length > 0)
          ?.condition ?? '';

      const rawCondition = await vscode.window.showInputBox({
        title: vscode.l10n.t('AutoIt: Add Conditional Breakpoint'),
        prompt: vscode.l10n.t(
          'Break at line {0} when this AutoIt expression evaluates to true',
          String(line + 1),
        ),
        placeHolder: vscode.l10n.t('e.g. $i > 10'),
        value: existingCondition,
      });
      if (rawCondition === undefined) {
        return;
      }

      if (existing.length > 0) {
        vscode.debug.removeBreakpoints(existing);
      }
      const trimmedCondition = rawCondition.trim();
      const location = new vscode.Location(uri, new vscode.Position(line, 0));
      vscode.debug.addBreakpoints([
        new vscode.SourceBreakpoint(location, true, trimmedCondition || undefined),
      ]);
    }),
  );

  return disposables;
}
