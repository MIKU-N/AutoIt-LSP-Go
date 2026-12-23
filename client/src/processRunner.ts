import * as cp from 'node:child_process';
import * as fs from 'node:fs';
import * as path from 'node:path';
import * as iconv from 'iconv-lite';
import * as vscode from 'vscode';
import { getCachedWindowsCodePage } from './config';
import type { ResolvedAutoItConfig } from './config';

export interface RunToolOptions {
  executable: string;
  args: string[];
  cwd?: string;
  scriptPath?: string;
  label: string;
}

export interface ManagedProcess {
  id: number;
  pid: number | undefined;
  child: cp.ChildProcess;
  scriptPath: string;
  label: string;
  startTime: number;
  channel: vscode.OutputChannel;
  running: boolean;
}

const OUTPUT_LANGUAGE_ID = 'vscode-autoit-output';

/**
 * Resolves the effective iconv-lite encoding name for decoding child process output.
 */
export function resolveOutputEncoding(configuredCodePage: string): string {
  const trimmed = (configuredCodePage || 'auto').trim().toLowerCase();
  if (!trimmed || trimmed === 'auto') {
    const detected = getCachedWindowsCodePage();
    return iconv.encodingExists(detected) ? detected : 'utf8';
  }
  if (trimmed === '65001' || trimmed === 'cp65001' || trimmed === 'utf-8' || trimmed === 'utf8') {
    return 'utf8';
  }
  if (/^\d+$/.test(trimmed)) {
    const candidate = `cp${trimmed}`;
    return iconv.encodingExists(candidate) ? candidate : 'utf8';
  }
  return iconv.encodingExists(trimmed) ? trimmed : 'utf8';
}

/**
 * Decodes a child process output chunk using iconv-lite, respecting UTF-8 BOM
 * when `auto` code page detection is active.
 */
export function decodeProcessOutput(chunk: Buffer, configuredCodePage: string): string {
  if (chunk.length === 0) {
    return '';
  }

  const trimmed = (configuredCodePage || 'auto').trim().toLowerCase();
  const hasUtf8Bom =
    chunk.length >= 3 && chunk[0] === 0xef && chunk[1] === 0xbb && chunk[2] === 0xbf;

  if (hasUtf8Bom && (!trimmed || trimmed === 'auto' || trimmed === 'utf8' || trimmed === 'utf-8')) {
    return chunk.toString('utf8', 3);
  }

  const encoding = resolveOutputEncoding(configuredCodePage);
  try {
    return iconv.decode(chunk, encoding);
  } catch {
    return chunk.toString('utf8');
  }
}

function normalizeScriptKey(scriptPath: string): string {
  const normalized = path.normalize(scriptPath);
  return process.platform === 'win32' ? normalized.toLowerCase() : normalized;
}

function validateExecutable(executable: string): string | null {
  if (!executable || executable.includes('\0')) {
    return vscode.l10n.t('Executable path is empty or invalid.');
  }
  try {
    const stat = fs.statSync(executable);
    if (!stat.isFile()) {
      return vscode.l10n.t('Executable path is not a file: "{0}"', executable);
    }
  } catch {
    return vscode.l10n.t('Executable not found: "{0}"', executable);
  }
  return null;
}

function formatArgsForDisplay(args: string[]): string {
  return args
    .map(arg => (/\s/.test(arg) ? `"${arg}"` : arg))
    .join(' ');
}

export function terminateProcessTree(child: cp.ChildProcess): Promise<void> {
  return new Promise(resolve => {
    const pid = child.pid;
    if (process.platform === 'win32' && pid !== undefined) {
      cp.execFile(
        'taskkill',
        ['/PID', String(pid), '/T', '/F'],
        { windowsHide: true, timeout: 5000 },
        err => {
          if (err && !child.killed) {
            try {
              child.kill();
            } catch {
              // Process already exited.
            }
          }
          resolve();
        },
      );
      return;
    }

    try {
      child.kill('SIGTERM');
    } catch {
      // Process already exited.
    }
    resolve();
  });
}

/**
 * Manages spawning, output decoding, OutputChannel routing, and termination of
 * Windows AutoIt3 tools (`AutoIt3.exe`, `AutoIt3Wrapper.au3`, `AU3Check.exe`, etc.).
 */
export class AutoItProcessRunner implements vscode.Disposable {
  private config: ResolvedAutoItConfig;
  private nextRunId = 0;
  private sharedChannel: vscode.OutputChannel | undefined;
  private readonly scriptChannels = new Map<string, vscode.OutputChannel>();
  private readonly processes = new Map<number, ManagedProcess>();

  constructor(config: ResolvedAutoItConfig) {
    this.config = config;
    void this.syncRunningContext();
  }

  public updateConfig(config: ResolvedAutoItConfig): void {
    this.config = config;
  }

  public getRunningCount(): number {
    let count = 0;
    for (const proc of this.processes.values()) {
      if (proc.running) {
        count += 1;
      }
    }
    return count;
  }

  private getOutputChannel(scriptPath?: string): vscode.OutputChannel {
    if (this.config.multiOutput && scriptPath) {
      const key = normalizeScriptKey(scriptPath);
      let channel = this.scriptChannels.get(key);
      if (!channel) {
        channel = vscode.window.createOutputChannel(
          `AutoIt: ${path.basename(scriptPath)}`,
          OUTPUT_LANGUAGE_ID,
        );
        this.scriptChannels.set(key, channel);
      }
      return channel;
    }

    if (!this.sharedChannel) {
      this.sharedChannel = vscode.window.createOutputChannel('AutoIt', OUTPUT_LANGUAGE_ID);
    }
    return this.sharedChannel;
  }

  private async syncRunningContext(): Promise<void> {
    try {
      await vscode.commands.executeCommand(
        'setContext',
        'autoit.hasRunningScript',
        this.getRunningCount() > 0,
      );
    } catch {
      // Ignore context update errors during shutdown.
    }
  }

  /**
   * Spawns an AutoIt tool process, streams decoded stdout/stderr to the appropriate
   * OutputChannel, and tracks the child process until exit.
   */
  public runTool(options: RunToolOptions): ManagedProcess | undefined {
    const execError = validateExecutable(options.executable);
    if (execError) {
      void vscode.window.showErrorMessage(
        vscode.l10n.t('AutoIt ({0}): {1}', options.label, execError),
      );
      return undefined;
    }

    const id = ++this.nextRunId;
    const channel = this.getOutputChannel(options.scriptPath);
    if (this.config.clearOutput) {
      channel.clear();
    }
    channel.show(true);

    const cwd =
      options.cwd ||
      (options.scriptPath ? path.dirname(options.scriptPath) : undefined) ||
      vscode.workspace.workspaceFolders?.[0]?.uri.fsPath;

    const child = cp.spawn(options.executable, options.args, {
      cwd,
      stdio: ['pipe', 'pipe', 'pipe'],
      windowsHide: false,
    });

    const managed: ManagedProcess = {
      id,
      pid: child.pid,
      child,
      scriptPath: options.scriptPath ?? '',
      label: options.label,
      startTime: Date.now(),
      channel,
      running: true,
    };

    this.processes.set(id, managed);
    void this.syncRunningContext();

    const formattedArgs = formatArgsForDisplay(options.args);
    channel.appendLine(
      `Starting process #${id}\r\n"${options.executable}" ${formattedArgs} [PID ${child.pid ?? 'n/a'}]`,
    );

    const handleChunk = (chunk: Buffer): void => {
      const text = decodeProcessOutput(chunk, this.config.outputCodePage);
      if (text) {
        channel.append(text);
      }
    };

    child.stdout?.on('data', handleChunk);
    child.stderr?.on('data', handleChunk);

    let finalized = false;
    const finalize = (code: number, extraNote?: string): void => {
      if (finalized) {
        return;
      }
      finalized = true;
      managed.running = false;
      this.processes.delete(id);
      void this.syncRunningContext();

      const elapsedSec = ((Date.now() - managed.startTime) / 1000).toFixed(3);
      const note = extraNote ? ` (${extraNote})` : '';
      channel.appendLine('');
      channel.appendLine(`>Exit code ${code}${note} Time: ${elapsedSec}s`);
    };

    child.on('error', err => {
      channel.appendLine(`! Process error: ${err.message}`);
      finalize(-1, err.message);
    });

    child.on('close', (code, signal) => {
      if (signal) {
        finalize(-1, `terminated by ${signal}`);
      } else {
        finalize(code ?? 0);
      }
    });

    return managed;
  }

  /**
   * Launches a standalone GUI tool (AutoIt3Help, Au3Info, Koda) detached from the extension host.
   */
  public launchDetached(
    executable: string,
    args: string[] = [],
    cwd?: string,
    label = vscode.l10n.t('Tool'),
  ): boolean {
    const execError = validateExecutable(executable);
    if (execError) {
      void vscode.window.showErrorMessage(vscode.l10n.t('AutoIt ({0}): {1}', label, execError));
      return false;
    }

    try {
      const child = cp.spawn(executable, args, {
        cwd,
        detached: true,
        stdio: 'ignore',
        windowsHide: false,
      });

      child.on('error', err => {
        void vscode.window.showErrorMessage(
          vscode.l10n.t('AutoIt ({0}): Failed to launch: {1}', label, err.message),
        );
      });

      child.unref();
      return true;
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      void vscode.window.showErrorMessage(
        vscode.l10n.t('AutoIt ({0}): Failed to launch: {1}', label, message),
      );
      return false;
    }
  }

  /**
   * Finds the most recent running process, preferring one associated with `preferredScriptPath`.
   */
  private findRunningProcess(preferredScriptPath?: string): ManagedProcess | undefined {
    const running = [...this.processes.values()].filter(proc => proc.running).reverse();
    if (running.length === 0) {
      return undefined;
    }
    if (preferredScriptPath) {
      const targetKey = normalizeScriptKey(preferredScriptPath);
      const exact = running.find(
        proc => proc.scriptPath && normalizeScriptKey(proc.scriptPath) === targetKey,
      );
      if (exact) {
        return exact;
      }
    }
    return running[0];
  }

  /**
   * Terminates a running AutoIt process (and its Windows child process tree).
   */
  public async killScript(preferredScriptPath?: string): Promise<boolean> {
    const proc = this.findRunningProcess(preferredScriptPath);
    if (!proc) {
      return false;
    }

    proc.channel.appendLine(`! Stopping process #${proc.id} [PID ${proc.pid ?? 'n/a'}]...`);
    await terminateProcessTree(proc.child);
    return true;
  }

  /**
   * Terminates all active child processes spawned by this runner.
   */
  public killAll(): void {
    for (const proc of this.processes.values()) {
      if (!proc.running) {
        continue;
      }
      proc.running = false;
      void terminateProcessTree(proc.child);
    }
    this.processes.clear();
    void this.syncRunningContext();
  }

  public dispose(): void {
    this.killAll();
    this.sharedChannel?.dispose();
    this.sharedChannel = undefined;
    for (const channel of this.scriptChannels.values()) {
      channel.dispose();
    }
    this.scriptChannels.clear();
  }
}
