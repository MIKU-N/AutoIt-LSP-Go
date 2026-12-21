import * as cp from 'node:child_process';
import * as fs from 'node:fs';
import * as os from 'node:os';
import * as path from 'node:path';
import * as vscode from 'vscode';

export type LspLogLevel = 'error' | 'warn' | 'info' | 'debug';

export interface LspDiagnosticsConfig {
  onType: boolean;
  debounceMs: number;
  maxConcurrent: number;
}

export interface LspWorkspaceConfig {
  enableBackgroundIndex: boolean;
  maxFiles: number;
  exclude: string[];
}

export interface LspDefinitionConfig {
  fallbackToWorkspace: boolean;
}

export interface LspCompletionConfig {
  autoInsertInclude: boolean;
}

export interface LspLoggingConfig {
  logLevel: LspLogLevel;
}

/**
 * Configuration payload sent to the Go AutoIt LSP server via
 * `initializationOptions.autoit` and `workspace/didChangeConfiguration` (`settings.autoit`).
 */
export interface LspAutoItSettings {
  aiPath: string;
  wrapperPath: string;
  checkPath: string;
  helpPath: string;
  infoPath: string;
  kodaPath: string;
  includePaths: string[];
  entryPoints: string[];
  enableDiagnostics: boolean;
  diagnostics: LspDiagnosticsConfig;
  workspace: LspWorkspaceConfig;
  definition: LspDefinitionConfig;
  completion: LspCompletionConfig;
  lsp: LspLoggingConfig;
  outputCodePage: string;
}

export interface LspInitializationOptions {
  autoit: LspAutoItSettings;
}

export interface ResolvedAutoItConfig extends LspAutoItSettings {
  installDir: string;
  standardIncludeDir: string;
  userIncludePaths: string[];
  lspPath: string;
  multiOutput: boolean;
  clearOutput: boolean;
  consoleParams: string;
  udfCreator: string;
  syncIncludePathsToRegistry: boolean;
}

const DEFAULT_AI_PATH = 'C:\\Program Files (x86)\\AutoIt3\\AutoIt3.exe';
const DEFAULT_WORKSPACE_EXCLUDE: readonly string[] = [
  '**/node_modules/**',
  '**/.git/**',
  '**/BackUp/**',
  '**/_old*.au3',
  '**/dist/**',
  '**/build/**',
];

const VALID_LOG_LEVELS: ReadonlySet<string> = new Set(['error', 'warn', 'info', 'debug']);

let cachedAutoItDirs: string[] | null = null;
let autoItDirsPromise: Promise<string[]> | null = null;

let cachedRegistryIncludePaths: string[] | null = null;
let registryIncludePromise: Promise<string[]> | null = null;

let cachedWindowsCodePage: string | null = null;
let windowsCodePagePromise: Promise<string> | null = null;

export function isWindowsAbsolutePath(p: string): boolean {
  return /^[a-zA-Z]:[\\/]/.test(p) || p.startsWith('\\\\');
}

export function isAnyAbsolutePath(p: string): boolean {
  return isWindowsAbsolutePath(p) || path.isAbsolute(p);
}

function getPathOps(samplePath: string): typeof path.win32 | typeof path.posix {
  if (process.platform === 'win32' || isWindowsAbsolutePath(samplePath)) {
    return path.win32;
  }
  return path.posix;
}

function getWorkspaceFolderContext(): { fsPath: string; name: string } {
  const activeUri = vscode.window.activeTextEditor?.document.uri;
  if (activeUri) {
    const activeFolder = vscode.workspace.getWorkspaceFolder(activeUri);
    if (activeFolder) {
      return { fsPath: activeFolder.uri.fsPath, name: activeFolder.name };
    }
  }
  const firstFolder = vscode.workspace.workspaceFolders?.[0];
  if (firstFolder) {
    return { fsPath: firstFolder.uri.fsPath, name: firstFolder.name };
  }
  return { fsPath: '', name: '' };
}

/**
 * Expands VS Code and environment variables inside a path string.
 * Supports `${workspaceFolder}`, `${workspaceFolderBasename}`, `${home}`, `${cwd}`, and `${env:VAR}`.
 */
export function resolveVariables(inputPath: string, workspaceFolderOverride?: string): string {
  if (!inputPath || typeof inputPath !== 'string') {
    return '';
  }

  let result = inputPath;
  const ws = workspaceFolderOverride
    ? { fsPath: workspaceFolderOverride, name: path.basename(workspaceFolderOverride) }
    : getWorkspaceFolderContext();

  if (result.includes('${workspaceFolder}')) {
    result = result.replaceAll('${workspaceFolder}', () => ws.fsPath);
  }
  if (result.includes('${workspaceFolderBasename}')) {
    result = result.replaceAll('${workspaceFolderBasename}', () => ws.name);
  }
  if (result.includes('${home}')) {
    const homeDir = os.homedir() || process.env.USERPROFILE || process.env.HOME || '';
    result = result.replaceAll('${home}', () => homeDir);
  }
  if (result.includes('${cwd}')) {
    result = result.replaceAll('${cwd}', () => process.cwd());
  }
  if (result.includes('${env:')) {
    result = result.replace(/\$\{env:([^}]+)\}/g, (_match, varName: string) => {
      return process.env[varName] ?? '';
    });
  }

  return result;
}

function execFileText(file: string, args: string[], timeoutMs = 3000): Promise<string | null> {
  return new Promise(resolve => {
    cp.execFile(
      file,
      args,
      {
        encoding: 'utf8',
        timeout: timeoutMs,
        windowsHide: true,
      },
      (err, stdout) => {
        if (err || !stdout) {
          resolve(null);
          return;
        }
        resolve(stdout);
      },
    );
  });
}

async function queryWindowsRegistryString(keyPath: string, valueName: string): Promise<string | null> {
  if (process.platform !== 'win32') {
    return null;
  }
  const stdout = await execFileText('reg', ['query', keyPath, '/v', valueName]);
  if (!stdout) {
    return null;
  }
  const escapedName = valueName.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const match = stdout.match(new RegExp(`${escapedName}\\s+REG_(?:EXPAND_)?SZ\\s+(.+)`, 'i'));
  return match?.[1] ? match[1].trim() : null;
}

async function fileExistsAsync(targetPath: string): Promise<boolean> {
  try {
    const stat = await fs.promises.stat(targetPath);
    return stat.isFile();
  } catch {
    return false;
  }
}

async function dirExistsAsync(targetPath: string): Promise<boolean> {
  try {
    const stat = await fs.promises.stat(targetPath);
    return stat.isDirectory();
  } catch {
    return false;
  }
}

function safeIsDirectorySync(targetPath: string): boolean {
  try {
    return fs.statSync(targetPath).isDirectory();
  } catch {
    return false;
  }
}

export function isExistingFile(filePath: string): boolean {
  if (!filePath) {
    return false;
  }
  try {
    return fs.statSync(filePath).isFile();
  } catch {
    return false;
  }
}

/**
 * Asynchronously detects AutoIt3 installation directories on Windows and caches the result.
 * Never blocks the VS Code Extension Host with synchronous registry queries.
 */
export async function detectAutoItInstallDirs(forceRefresh = false): Promise<string[]> {
  if (process.platform !== 'win32') {
    return [];
  }
  if (!forceRefresh && cachedAutoItDirs !== null) {
    return cachedAutoItDirs;
  }
  if (!forceRefresh && autoItDirsPromise) {
    return autoItDirsPromise;
  }

  autoItDirsPromise = (async () => {
    const candidates: string[] = [];

    const reg64 = await queryWindowsRegistryString('HKLM\\SOFTWARE\\AutoIt v3\\AutoIt', 'InstallDir');
    if (reg64) {
      candidates.push(reg64);
    }
    const reg32 = await queryWindowsRegistryString(
      'HKLM\\SOFTWARE\\WOW6432Node\\AutoIt v3\\AutoIt',
      'InstallDir',
    );
    if (reg32) {
      candidates.push(reg32);
    }

    candidates.push(
      'C:\\Program Files (x86)\\AutoIt3',
      'C:\\Program Files\\AutoIt3',
      'C:\\AutoIt3',
    );
    if (process.env.PROGRAMFILES) {
      candidates.push(path.win32.join(process.env.PROGRAMFILES, 'AutoIt3'));
    }
    if (process.env['PROGRAMFILES(X86)']) {
      candidates.push(path.win32.join(process.env['PROGRAMFILES(X86)'], 'AutoIt3'));
    }

    const seen = new Set<string>();
    const validDirs: string[] = [];
    for (const rawDir of candidates) {
      const normalized = path.win32.normalize(rawDir).replace(/[\\/]+$/, '');
      const key = normalized.toLowerCase();
      if (!normalized || seen.has(key)) {
        continue;
      }
      seen.add(key);
      if (await fileExistsAsync(path.win32.join(normalized, 'AutoIt3.exe'))) {
        validDirs.push(normalized);
      }
    }

    cachedAutoItDirs = validDirs;
    autoItDirsPromise = null;
    return validDirs;
  })();

  return autoItDirsPromise;
}

/**
 * Reads user-defined include folders configured in the Windows AutoIt3 registry key
 * (`HKCU\Software\AutoIt v3\AutoIt\Include`). Cached asynchronously.
 */
export async function detectRegistryIncludePaths(forceRefresh = false): Promise<string[]> {
  if (process.platform !== 'win32') {
    return [];
  }
  if (!forceRefresh && cachedRegistryIncludePaths !== null) {
    return cachedRegistryIncludePaths;
  }
  if (!forceRefresh && registryIncludePromise) {
    return registryIncludePromise;
  }

  registryIncludePromise = (async () => {
    const raw = await queryWindowsRegistryString('HKCU\\Software\\AutoIt v3\\AutoIt', 'Include');
    if (!raw) {
      cachedRegistryIncludePaths = [];
      registryIncludePromise = null;
      return [];
    }

    const dirs: string[] = [];
    const seen = new Set<string>();
    for (const segment of raw.split(';')) {
      const trimmed = segment.trim();
      if (!trimmed) {
        continue;
      }
      const normalized = path.win32.normalize(trimmed);
      const key = normalized.toLowerCase();
      if (seen.has(key)) {
        continue;
      }
      seen.add(key);
      if (await dirExistsAsync(normalized)) {
        dirs.push(normalized);
      }
    }

    cachedRegistryIncludePaths = dirs;
    registryIncludePromise = null;
    return dirs;
  })();

  return registryIncludePromise;
}

/**
 * Detects the active Windows console code page once asynchronously (e.g. `cp936`, `cp1252`, `utf8`).
 */
export async function detectWindowsCodePage(): Promise<string> {
  if (process.platform !== 'win32') {
    return 'utf8';
  }
  if (cachedWindowsCodePage !== null) {
    return cachedWindowsCodePage;
  }
  if (windowsCodePagePromise) {
    return windowsCodePagePromise;
  }

  windowsCodePagePromise = (async () => {
    const stdout = await execFileText('chcp.com', [], 2000);
    let encoding = 'utf8';
    if (stdout) {
      const match = stdout.match(/(\d+)\s*$/m);
      if (match?.[1]) {
        const cpNum = Number.parseInt(match[1], 10);
        if (cpNum === 65001) {
          encoding = 'utf8';
        } else if (Number.isFinite(cpNum) && cpNum > 0) {
          encoding = `cp${cpNum}`;
        }
      }
    }
    cachedWindowsCodePage = encoding;
    windowsCodePagePromise = null;
    return encoding;
  })();

  return windowsCodePagePromise;
}

export function getCachedWindowsCodePage(): string {
  return cachedWindowsCodePage ?? 'utf8';
}

/**
 * Synchronizes resolved AutoIt include paths to the Windows HKCU registry key.
 * Only called on Windows when the user explicitly opts in via `autoit.syncIncludePathsToRegistry`.
 */
export async function syncIncludePathsToRegistry(resolvedIncludePaths: string[]): Promise<void> {
  if (process.platform !== 'win32') {
    return;
  }
  const value = resolvedIncludePaths.filter(Boolean).join(';');
  await new Promise<void>(resolve => {
    cp.execFile(
      'reg',
      [
        'add',
        'HKCU\\Software\\AutoIt v3\\AutoIt',
        '/v',
        'Include',
        '/t',
        'REG_SZ',
        '/d',
        value,
        '/f',
      ],
      { encoding: 'utf8', windowsHide: true, timeout: 5000 },
      (error, _stdout, stderr) => {
        if (error) {
          void vscode.window.showWarningMessage(
            vscode.l10n.t(
              'AutoIt: Failed to sync include paths to Windows registry: {0}',
              error.message,
            ),
          );
        } else if (stderr && stderr.trim().length > 0) {
          void vscode.window.showWarningMessage(
            vscode.l10n.t('AutoIt: Registry sync warning: {0}', stderr.trim()),
          );
        }
        resolve();
      },
    );
  });
}

function resolveAiPathAndInstallDir(
  rawConfiguredAiPath: string,
  detectedDirs: string[],
  wsFolder: string,
): { aiPath: string; installDir: string } {
  let candidate = resolveVariables(rawConfiguredAiPath.trim(), wsFolder).trim();

  if (!candidate) {
    if (detectedDirs.length > 0) {
      candidate = path.win32.join(detectedDirs[0], 'AutoIt3.exe');
    } else {
      candidate = DEFAULT_AI_PATH;
    }
  } else if (
    process.platform === 'win32' &&
    detectedDirs.length > 0 &&
    candidate.toLowerCase() === DEFAULT_AI_PATH.toLowerCase() &&
    !isExistingFile(candidate)
  ) {
    candidate = path.win32.join(detectedDirs[0], 'AutoIt3.exe');
  }

  const ops = getPathOps(candidate);
  const endsWithSeparator = /[\\/]$/.test(candidate);
  const looksLikeDir = endsWithSeparator || (process.platform === 'win32' && safeIsDirectorySync(candidate));

  if (looksLikeDir) {
    const installDir = ops.normalize(candidate).replace(/[\\/]+$/, '');
    return {
      installDir,
      aiPath: ops.join(installDir, 'AutoIt3.exe'),
    };
  }

  const normalized = ops.normalize(candidate);
  return {
    aiPath: normalized,
    installDir: ops.dirname(normalized),
  };
}

function resolveToolPath(
  rawValue: string,
  installDir: string,
  defaultRelSubdir: string,
  defaultFileName: string,
  wsFolder: string,
): string {
  const expanded = resolveVariables(rawValue.trim(), wsFolder).trim();
  const baseSample = expanded || installDir || DEFAULT_AI_PATH;
  const ops = getPathOps(baseSample);

  if (!expanded) {
    if (!installDir) {
      return '';
    }
    return defaultRelSubdir
      ? ops.join(installDir, defaultRelSubdir, defaultFileName)
      : ops.join(installDir, defaultFileName);
  }

  let resolved: string;
  if (isAnyAbsolutePath(expanded)) {
    resolved = ops.normalize(expanded);
  } else if ((expanded.startsWith('./') || expanded.startsWith('../') || expanded.startsWith('.\\') || expanded.startsWith('..\\')) && wsFolder) {
    resolved = ops.resolve(wsFolder, expanded);
  } else if (installDir) {
    resolved = ops.resolve(installDir, expanded);
  } else if (wsFolder) {
    resolved = ops.resolve(wsFolder, expanded);
  } else {
    resolved = ops.normalize(expanded);
  }

  const endsWithSeparator = /[\\/]$/.test(expanded);
  if (endsWithSeparator || (process.platform === 'win32' && safeIsDirectorySync(resolved))) {
    return ops.join(resolved, defaultFileName);
  }
  return resolved;
}

function deduplicatePaths(paths: string[]): string[] {
  const seen = new Set<string>();
  const result: string[] = [];
  const caseInsensitive = process.platform === 'win32';

  for (const item of paths) {
    const trimmed = item.trim();
    if (!trimmed) {
      continue;
    }
    const key = caseInsensitive ? trimmed.toLowerCase() : trimmed;
    if (seen.has(key)) {
      continue;
    }
    seen.add(key);
    result.push(trimmed);
  }
  return result;
}

function resolveIncludePaths(
  rawPaths: string[],
  installDir: string,
  detectedDirs: string[],
  registryIncludes: string[],
  wsFolder: string,
): { userIncludePaths: string[]; standardIncludeDir: string; allIncludePaths: string[] } {
  const installOps = getPathOps(installDir || DEFAULT_AI_PATH);
  const standardIncludeDir = installDir ? installOps.join(installDir, 'Include') : '';

  const resolvedUser: string[] = [];
  for (const raw of rawPaths) {
    if (typeof raw !== 'string') {
      continue;
    }
    const expanded = resolveVariables(raw.trim(), wsFolder).trim();
    if (!expanded) {
      continue;
    }
    if (isAnyAbsolutePath(expanded)) {
      resolvedUser.push(getPathOps(expanded).normalize(expanded));
      continue;
    }
    if (wsFolder) {
      const wsCandidate = path.resolve(wsFolder, expanded);
      if (safeIsDirectorySync(wsCandidate) || !installDir) {
        resolvedUser.push(wsCandidate);
        continue;
      }
    }
    if (installDir) {
      resolvedUser.push(installOps.resolve(installDir, expanded));
    } else {
      resolvedUser.push(expanded);
    }
  }

  const userIncludePaths = deduplicatePaths([...resolvedUser, ...registryIncludes]);

  const stdCandidates: string[] = [];
  if (standardIncludeDir) {
    stdCandidates.push(standardIncludeDir);
  }
  for (const detectedDir of detectedDirs) {
    const inc = path.win32.join(detectedDir, 'Include');
    if (safeIsDirectorySync(inc)) {
      stdCandidates.push(inc);
    }
  }

  const allIncludePaths = deduplicatePaths([...userIncludePaths, ...stdCandidates]);
  return { userIncludePaths, standardIncludeDir, allIncludePaths };
}

function resolveEntryPoints(rawEntryPoints: string[], wsFolder: string): string[] {
  const resolved: string[] = [];
  for (const raw of rawEntryPoints) {
    if (typeof raw !== 'string') {
      continue;
    }
    const expanded = resolveVariables(raw.trim(), wsFolder).trim();
    if (!expanded) {
      continue;
    }
    if (isAnyAbsolutePath(expanded)) {
      resolved.push(getPathOps(expanded).normalize(expanded));
    } else if (wsFolder) {
      resolved.push(path.resolve(wsFolder, expanded));
    } else {
      resolved.push(expanded);
    }
  }
  return deduplicatePaths(resolved);
}

function clampInt(value: unknown, fallback: number, min: number, max?: number): number {
  const num = typeof value === 'number' && Number.isFinite(value) ? Math.floor(value) : fallback;
  const clampedLow = Math.max(min, num);
  return max !== undefined ? Math.min(max, clampedLow) : clampedLow;
}

function sanitizeStringArray(value: unknown, fallback: readonly string[]): string[] {
  if (!Array.isArray(value)) {
    return [...fallback];
  }
  return value.filter((item): item is string => typeof item === 'string');
}

function sanitizeLogLevel(value: unknown): LspLogLevel {
  if (typeof value === 'string' && VALID_LOG_LEVELS.has(value)) {
    return value as LspLogLevel;
  }
  return 'info';
}

/**
 * Loads and resolves all `autoit.*` settings asynchronously (including cached Windows
 * AutoIt3 installation auto-detection and code page discovery).
 */
export async function loadResolvedConfig(forceRedetect = false): Promise<ResolvedAutoItConfig> {
  const cfg = vscode.workspace.getConfiguration('autoit');
  const ws = getWorkspaceFolderContext();

  const [detectedDirs, registryIncludes] = await Promise.all([
    detectAutoItInstallDirs(forceRedetect),
    detectRegistryIncludePaths(forceRedetect),
    detectWindowsCodePage(),
  ]);

  const { aiPath, installDir } = resolveAiPathAndInstallDir(
    cfg.get<string>('aiPath', DEFAULT_AI_PATH),
    detectedDirs,
    ws.fsPath,
  );

  const wrapperPath = resolveToolPath(
    cfg.get<string>('wrapperPath', ''),
    installDir,
    'SciTE\\AutoIt3Wrapper',
    'AutoIt3Wrapper.au3',
    ws.fsPath,
  );
  const checkPath = resolveToolPath(
    cfg.get<string>('checkPath', ''),
    installDir,
    '',
    'AU3Check.exe',
    ws.fsPath,
  );
  const helpPath = resolveToolPath(
    cfg.get<string>('helpPath', ''),
    installDir,
    '',
    'AutoIt3Help.exe',
    ws.fsPath,
  );
  const infoPath = resolveToolPath(
    cfg.get<string>('infoPath', ''),
    installDir,
    '',
    'Au3Info.exe',
    ws.fsPath,
  );
  const kodaPath = resolveToolPath(
    cfg.get<string>('kodaPath', ''),
    installDir,
    'SciTE\\Koda',
    'FD.exe',
    ws.fsPath,
  );

  const rawIncludePaths = sanitizeStringArray(cfg.get('includePaths'), []);
  const { userIncludePaths, standardIncludeDir, allIncludePaths } = resolveIncludePaths(
    rawIncludePaths,
    installDir,
    detectedDirs,
    registryIncludes,
    ws.fsPath,
  );

  const rawEntryPoints = sanitizeStringArray(cfg.get('entryPoints'), []);
  const entryPoints = resolveEntryPoints(rawEntryPoints, ws.fsPath);

  const rawLspPath = cfg.get<string>('lsp.path', '').trim();
  const lspPath = rawLspPath ? resolveVariables(rawLspPath, ws.fsPath).trim() : '';

  const rawCodePage = cfg.get<string>('outputCodePage', 'auto').trim();
  const outputCodePage = rawCodePage || 'auto';

  const rawExclude = sanitizeStringArray(cfg.get('workspace.exclude'), DEFAULT_WORKSPACE_EXCLUDE);

  return {
    aiPath,
    installDir,
    standardIncludeDir,
    wrapperPath,
    checkPath,
    helpPath,
    infoPath,
    kodaPath,
    includePaths: allIncludePaths,
    userIncludePaths,
    entryPoints,
    enableDiagnostics: cfg.get<boolean>('enableDiagnostics', true),
    diagnostics: {
      onType: cfg.get<boolean>('diagnostics.onType', true),
      debounceMs: clampInt(cfg.get('diagnostics.debounceMs'), 400, 100),
      maxConcurrent: clampInt(cfg.get('diagnostics.maxConcurrent'), 2, 1, 8),
    },
    workspace: {
      enableBackgroundIndex: cfg.get<boolean>('workspace.enableBackgroundIndex', true),
      maxFiles: clampInt(cfg.get('workspace.maxFiles'), 2000, 0),
      exclude: rawExclude,
    },
    definition: {
      fallbackToWorkspace: cfg.get<boolean>('definition.fallbackToWorkspace', true),
    },
    completion: {
      autoInsertInclude: cfg.get<boolean>('completion.autoInsertInclude', true),
    },
    lsp: {
      logLevel: sanitizeLogLevel(cfg.get('lsp.logLevel')),
    },
    outputCodePage,
    lspPath,
    multiOutput: cfg.get<boolean>('multiOutput', true),
    clearOutput: cfg.get<boolean>('clearOutput', true),
    consoleParams: cfg.get<string>('consoleParams', ''),
    udfCreator: cfg.get<string>('UDFCreator', 'Your Name'),
    syncIncludePathsToRegistry: cfg.get<boolean>('syncIncludePathsToRegistry', false),
  };
}

/**
 * Extracts the clean JSON settings object expected by the Go LSP server.
 */
export function buildLspSettings(config: ResolvedAutoItConfig): LspAutoItSettings {
  return {
    aiPath: config.aiPath,
    wrapperPath: config.wrapperPath,
    checkPath: config.checkPath,
    helpPath: config.helpPath,
    infoPath: config.infoPath,
    kodaPath: config.kodaPath,
    includePaths: [...config.includePaths],
    entryPoints: [...config.entryPoints],
    enableDiagnostics: config.enableDiagnostics,
    diagnostics: {
      onType: config.diagnostics.onType,
      debounceMs: config.diagnostics.debounceMs,
      maxConcurrent: config.diagnostics.maxConcurrent,
    },
    workspace: {
      enableBackgroundIndex: config.workspace.enableBackgroundIndex,
      maxFiles: config.workspace.maxFiles,
      exclude: [...config.workspace.exclude],
    },
    definition: {
      fallbackToWorkspace: config.definition.fallbackToWorkspace,
    },
    completion: {
      autoInsertInclude: config.completion.autoInsertInclude,
    },
    lsp: {
      logLevel: config.lsp.logLevel,
    },
    outputCodePage: config.outputCodePage,
  };
}

/**
 * Builds the LSP `initializationOptions` / `workspace/didChangeConfiguration` payload.
 */
export function buildInitializationOptions(config: ResolvedAutoItConfig): LspInitializationOptions {
  return {
    autoit: buildLspSettings(config),
  };
}
