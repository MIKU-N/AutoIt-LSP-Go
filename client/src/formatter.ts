import * as cp from 'node:child_process';
import * as fs from 'node:fs/promises';
import * as os from 'node:os';
import * as path from 'node:path';
import * as vscode from 'vscode';
import { isExistingFile } from './config';
import type { ResolvedAutoItConfig } from './config';
import { decodeProcessOutput, terminateProcessTree } from './processRunner';

const TIDY_TIMEOUT_MS = 15_000;
const MAX_TIDY_OUTPUT_BYTES = 1024 * 1024;

export function canEnableTidyFormatter(config: ResolvedAutoItConfig): boolean {
  if (process.platform !== 'win32') {
    return false;
  }
  return isExistingFile(config.aiPath) && isExistingFile(config.wrapperPath);
}

function getFullDocumentRange(document: vscode.TextDocument): vscode.Range {
  const lastLineIndex = Math.max(0, document.lineCount - 1);
  const lastLine = document.lineAt(lastLineIndex);
  return new vscode.Range(
    new vscode.Position(0, 0),
    new vscode.Position(lastLineIndex, lastLine.text.length),
  );
}

function runTidyOnTempFile(
  aiPath: string,
  wrapperPath: string,
  tempFilePath: string,
  tempDir: string,
  outputCodePage: string,
  token: vscode.CancellationToken,
): Promise<void> {
  return new Promise((resolve, reject) => {
    if (token.isCancellationRequested) {
      reject(new Error('Formatting cancelled.'));
      return;
    }

    const args = [wrapperPath, '/Tidy', '/in', tempFilePath];
    const child = cp.spawn(aiPath, args, {
      stdio: 'pipe',
      cwd: tempDir,
      windowsHide: true,
    });

    const stdoutChunks: Buffer[] = [];
    const stderrChunks: Buffer[] = [];
    let stdoutBytes = 0;
    let stderrBytes = 0;
    let settled = false;
    let stopping = false;
    let timeoutHandle: NodeJS.Timeout | undefined;
    let cancelSubscription: vscode.Disposable | undefined;

    const cleanup = (): void => {
      if (timeoutHandle !== undefined) {
        clearTimeout(timeoutHandle);
        timeoutHandle = undefined;
      }
      cancelSubscription?.dispose();
      cancelSubscription = undefined;
    };

    const finishError = (err: Error): void => {
      if (settled) {
        return;
      }
      settled = true;
      cleanup();
      reject(err);
    };

    const fail = (err: Error): void => {
      if (settled || stopping) {
        return;
      }
      finishError(err);
    };

    const abortAndFail = (err: Error): void => {
      if (settled || stopping) {
        return;
      }
      stopping = true;
      cleanup();
      if (!child.killed) {
        void terminateProcessTree(child).finally(() => {
          finishError(err);
        });
      } else {
        finishError(err);
      }
    };

    const succeed = (): void => {
      if (settled || stopping) {
        return;
      }
      settled = true;
      cleanup();
      resolve();
    };

    cancelSubscription = token.onCancellationRequested(() => {
      abortAndFail(new Error('Formatting cancelled.'));
    });

    timeoutHandle = setTimeout(() => {
      abortAndFail(new Error(vscode.l10n.t('AutoIt Tidy timed out after {0}ms.', TIDY_TIMEOUT_MS)));
    }, TIDY_TIMEOUT_MS);

    child.stdout?.on('data', (chunk: Buffer) => {
      if (stdoutBytes < MAX_TIDY_OUTPUT_BYTES) {
        const remaining = MAX_TIDY_OUTPUT_BYTES - stdoutBytes;
        const slice = chunk.length > remaining ? chunk.subarray(0, remaining) : chunk;
        stdoutChunks.push(slice);
        stdoutBytes += slice.length;
      }
    });
    child.stderr?.on('data', (chunk: Buffer) => {
      if (stderrBytes < MAX_TIDY_OUTPUT_BYTES) {
        const remaining = MAX_TIDY_OUTPUT_BYTES - stderrBytes;
        const slice = chunk.length > remaining ? chunk.subarray(0, remaining) : chunk;
        stderrChunks.push(slice);
        stderrBytes += slice.length;
      }
    });

    child.on('error', err => {
      fail(new Error(vscode.l10n.t('Failed to start AutoIt Tidy: {0}', err.message)));
    });

    child.on('close', code => {
      if (code === 0) {
        succeed();
        return;
      }
      const stderrText = decodeProcessOutput(Buffer.concat(stderrChunks), outputCodePage).trim();
      const stdoutText = decodeProcessOutput(Buffer.concat(stdoutChunks), outputCodePage).trim();
      const details =
        stderrText ||
        stdoutText ||
        (code !== null
          ? vscode.l10n.t('Tidy exited with code {0}.', code)
          : vscode.l10n.t('Tidy exited with an unknown exit code.'));
      fail(new Error(details));
    });
  });
}

/**
 * Manages Windows-only AutoIt3Wrapper Tidy `DocumentFormattingEditProvider` registration.
 * Dynamically registers/unregisters as `autoit.aiPath` / `autoit.wrapperPath` change.
 */
export class AutoItFormatterController implements vscode.Disposable {
  private config: ResolvedAutoItConfig;
  private registration: vscode.Disposable | undefined;

  constructor(config: ResolvedAutoItConfig) {
    this.config = config;
    this.refreshRegistration();
  }

  public updateConfig(config: ResolvedAutoItConfig): void {
    this.config = config;
    this.refreshRegistration();
  }

  private refreshRegistration(): void {
    const shouldRegister = canEnableTidyFormatter(this.config);
    if (shouldRegister && !this.registration) {
      this.registration = vscode.languages.registerDocumentFormattingEditProvider(
        [
          { scheme: 'file', language: 'autoit' },
          { scheme: 'untitled', language: 'autoit' },
        ],
        {
          provideDocumentFormattingEdits: (document, _options, token) =>
            this.formatDocument(document, token),
        },
      );
    } else if (!shouldRegister && this.registration) {
      this.registration.dispose();
      this.registration = undefined;
    }
  }

  private async formatDocument(
    document: vscode.TextDocument,
    token: vscode.CancellationToken,
  ): Promise<vscode.TextEdit[]> {
    const originalText = document.getText();
    if (originalText.trim().length === 0) {
      return [];
    }

    if (!canEnableTidyFormatter(this.config)) {
      void vscode.window.showErrorMessage(
        vscode.l10n.t(
          'AutoIt Formatter requires Windows with valid autoit.aiPath and autoit.wrapperPath.',
        ),
      );
      return [];
    }

    let tempDir = '';
    try {
      tempDir = await fs.mkdtemp(path.join(os.tmpdir(), 'autoit-tidy-'));
      const tempFile = path.join(tempDir, 'format.au3');
      await fs.writeFile(tempFile, originalText, 'utf8');

      await runTidyOnTempFile(
        this.config.aiPath,
        this.config.wrapperPath,
        tempFile,
        tempDir,
        this.config.outputCodePage,
        token,
      );

      if (token.isCancellationRequested) {
        return [];
      }

      const formattedText = await fs.readFile(tempFile, 'utf8');
      if (!formattedText || formattedText.trim().length === 0) {
        throw new Error(vscode.l10n.t('Tidy produced empty output.'));
      }

      if (formattedText === originalText) {
        return [];
      }

      return [vscode.TextEdit.replace(getFullDocumentRange(document), formattedText)];
    } catch (err) {
      if (!token.isCancellationRequested) {
        const message = err instanceof Error ? err.message : String(err);
        void vscode.window.showErrorMessage(vscode.l10n.t('AutoIt Formatting Error: {0}', message));
      }
      return [];
    } finally {
      if (tempDir) {
        await fs.rm(tempDir, { recursive: true, force: true }).catch(() => {
          // Best-effort cleanup of temp directory.
        });
      }
    }
  }

  public dispose(): void {
    this.registration?.dispose();
    this.registration = undefined;
  }
}
