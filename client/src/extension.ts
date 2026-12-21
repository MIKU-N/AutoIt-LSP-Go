import * as path from 'path';
import * as vscode from 'vscode';
import {
  DidChangeConfigurationNotification,
  LanguageClient,
  State,
} from 'vscode-languageclient/node';
import type {
  Executable,
  LanguageClientOptions,
  ServerOptions,
} from 'vscode-languageclient/node';
import { registerAutoItCommands } from './commands';
import { registerAutoItDebugger } from './debug';
import {
  buildInitializationOptions,
  buildLspSettings,
  isExistingFile,
  loadResolvedConfig,
  syncIncludePathsToRegistry,
} from './config';
import type { ResolvedAutoItConfig } from './config';
import { AutoItFormatterController } from './formatter';
import { AutoItProcessRunner } from './processRunner';

const LANGUAGE_CONFIG: vscode.LanguageConfiguration = {
  indentationRules: {
    increaseIndentPattern: /^\s*(For|Func|If|ElseIf|Else|Select|While|Case|Switch|With)\b/i,
    decreaseIndentPattern:
      /^\s*(Next|EndFunc|EndIf|ElseIf|Else|EndSelect|EndSwitch|WEnd|EndWith)\b/i,
    unIndentedLinePattern: /^\s*((;|#include).*)?$/,
  },
};

const VIRTUAL_DOC_SCHEME = 'autoit-builtin';
const VIRTUAL_DOC_REQUEST = 'autoit/virtualDocument';

interface VirtualDocumentParams {
  uri: string;
}

interface VirtualDocumentResult {
  content?: string;
}

let client: LanguageClient | undefined;
let processRunner: AutoItProcessRunner | undefined;
let formatterController: AutoItFormatterController | undefined;
let lspOutputChannel: vscode.OutputChannel | undefined;
let au3FileWatcher: vscode.FileSystemWatcher | undefined;
let virtualDocChangeEmitter: vscode.EventEmitter<vscode.Uri> | undefined;
let currentConfig: ResolvedAutoItConfig | undefined;
let startInFlight: Promise<boolean> | null = null;
let restartInFlight: Promise<void> | null = null;

export interface BinaryResolution {
  binaryPath?: string;
  searchedPaths: string[];
  customOverrideMissing?: string;
}

/**
 * Resolves the Go AutoIt LSP server binary path:
 * 1. `autoit.lsp.path` override (if configured)
 * 2. Windows: `bin/autoit-lsp-${process.arch}.exe` -> `bin/autoit-lsp.exe`
 * 3. Non-Windows dev fallback: `bin/autoit-lsp-${process.platform}-${process.arch}` -> `bin/autoit-lsp-${process.arch}` -> `bin/autoit-lsp`
 */
export function resolveServerBinary(
  context: vscode.ExtensionContext,
  config: ResolvedAutoItConfig,
): BinaryResolution {
  if (config.lspPath) {
    if (isExistingFile(config.lspPath)) {
      return { binaryPath: config.lspPath, searchedPaths: [config.lspPath] };
    }
    return {
      searchedPaths: [config.lspPath],
      customOverrideMissing: config.lspPath,
    };
  }

  const binDir = path.join(context.extensionPath, 'bin');
  const candidates =
    process.platform === 'win32'
      ? [
          path.join(binDir, `autoit-lsp-${process.arch}.exe`),
          path.join(binDir, 'autoit-lsp.exe'),
        ]
      : [
          path.join(binDir, `autoit-lsp-${process.platform}-${process.arch}`),
          path.join(binDir, `autoit-lsp-${process.arch}`),
          path.join(binDir, 'autoit-lsp'),
        ];

  for (const candidate of candidates) {
    if (isExistingFile(candidate)) {
      return { binaryPath: candidate, searchedPaths: candidates };
    }
  }

  return { searchedPaths: candidates };
}

async function stopLanguageClient(): Promise<void> {
  const existing = client;
  client = undefined;
  if (!existing) {
    return;
  }

  try {
    if (existing.state !== State.Stopped) {
      await existing.stop();
    }
  } catch (err) {
    const message = err instanceof Error ? err.message : String(err);
    lspOutputChannel?.appendLine(`[client] Error while stopping AutoIt Go LSP server: ${message}`);
  }
}

function raceWithCancellation<T>(
  promise: Promise<T>,
  token: vscode.CancellationToken,
): Promise<void> {
  if (token.isCancellationRequested) {
    return Promise.resolve();
  }
  return new Promise<void>(resolve => {
    let settled = false;
    let cancelSub: vscode.Disposable | undefined;
    const done = (): void => {
      if (settled) {
        return;
      }
      settled = true;
      cancelSub?.dispose();
      resolve();
    };
    cancelSub = token.onCancellationRequested(done);
    void promise.then(done, done);
  });
}

function refreshOpenVirtualDocuments(): void {
  if (!virtualDocChangeEmitter) {
    return;
  }
  for (const doc of vscode.workspace.textDocuments) {
    if (doc.uri.scheme === VIRTUAL_DOC_SCHEME) {
      virtualDocChangeEmitter.fire(doc.uri);
    }
  }
}

function createBuiltinContentProvider(): vscode.TextDocumentContentProvider {
  return {
    get onDidChange(): vscode.Event<vscode.Uri> | undefined {
      return virtualDocChangeEmitter?.event;
    },
    async provideTextDocumentContent(
      uri: vscode.Uri,
      token: vscode.CancellationToken,
    ): Promise<string> {
      if (token.isCancellationRequested) {
        return '';
      }

      if (restartInFlight) {
        await raceWithCancellation(restartInFlight, token);
      }
      if (!token.isCancellationRequested && startInFlight) {
        await raceWithCancellation(startInFlight, token);
      }
      if (token.isCancellationRequested) {
        return '';
      }

      const activeClient = client;
      if (!activeClient || activeClient.state !== State.Running) {
        lspOutputChannel?.appendLine(
          `[client] Virtual document requested while LSP server is not running: ${uri.toString()}`,
        );
        return `; ${vscode.l10n.t(
          'AutoIt LSP (Go) server is not running. Start or restart the server to view built-in AutoIt3 declarations.',
        )}\n`;
      }

      try {
        const params: VirtualDocumentParams = { uri: uri.toString() };
        const result = await activeClient.sendRequest<VirtualDocumentResult | null | undefined>(
          VIRTUAL_DOC_REQUEST,
          params,
          token,
        );
        if (token.isCancellationRequested) {
          return '';
        }
        return typeof result?.content === 'string' ? result.content : '';
      } catch (err) {
        if (token.isCancellationRequested) {
          return '';
        }
        const message = err instanceof Error ? err.message : String(err);
        lspOutputChannel?.appendLine(
          `[client] Failed to load virtual document "${uri.toString()}": ${message}`,
        );
        return `; ${vscode.l10n.t('Failed to load built-in AutoIt3 declarations: {0}', message)}\n`;
      }
    },
  };
}

async function startLanguageClient(
  context: vscode.ExtensionContext,
  config: ResolvedAutoItConfig,
): Promise<boolean> {
  const startPromise = startLanguageClientInternal(context, config);
  startInFlight = startPromise;
  try {
    return await startPromise;
  } finally {
    if (startInFlight === startPromise) {
      startInFlight = null;
    }
  }
}

async function startLanguageClientInternal(
  context: vscode.ExtensionContext,
  config: ResolvedAutoItConfig,
): Promise<boolean> {
  if (!lspOutputChannel) {
    lspOutputChannel = vscode.window.createOutputChannel('AutoIt LSP (Go)');
    context.subscriptions.push(lspOutputChannel);
  }
  if (!au3FileWatcher) {
    // Strictly watch .au3 source files only (never .a3x compiled binaries).
    au3FileWatcher = vscode.workspace.createFileSystemWatcher('**/*.au3');
    context.subscriptions.push(au3FileWatcher);
  }

  const resolution = resolveServerBinary(context, config);
  if (!resolution.binaryPath) {
    if (resolution.customOverrideMissing) {
      lspOutputChannel.appendLine(
        `[client] Configured server binary not found at "${resolution.customOverrideMissing}" (autoit.lsp.path).`,
      );
      void vscode.window.showErrorMessage(
        vscode.l10n.t(
          'AutoIt LSP (Go): Configured server binary not found at "{0}" (autoit.lsp.path).',
          resolution.customOverrideMissing,
        ),
      );
    } else {
      const searched = resolution.searchedPaths.join(', ');
      lspOutputChannel.appendLine(
        '[client] Language server binary not found. Set "autoit.lsp.path" to a valid autoit-lsp binary or reinstall the extension.',
      );
      lspOutputChannel.appendLine(`[client] Searched paths: ${searched}`);
      void vscode.window.showWarningMessage(
        vscode.l10n.t(
          'AutoIt LSP (Go): Language server binary not found. Set "autoit.lsp.path" to a valid autoit-lsp binary or reinstall the extension.',
        ),
      );
    }
    return false;
  }

  lspOutputChannel.appendLine(`[client] Starting Go LSP server: ${resolution.binaryPath}`);

  const executable: Executable = {
    command: resolution.binaryPath,
    args: [],
    options: {
      env: { ...process.env },
    },
  };

  const serverOptions: ServerOptions = {
    run: executable,
    debug: executable,
  };

  const clientOptions: LanguageClientOptions = {
    documentSelector: [
      { scheme: 'file', language: 'autoit' },
      { scheme: 'untitled', language: 'autoit' },
    ],
    synchronize: {
      fileEvents: au3FileWatcher,
    },
    initializationOptions: buildInitializationOptions(config),
    outputChannel: lspOutputChannel,
    middleware: {
      workspace: {
        configuration: async (params, token, next) => {
          const result = await next(params, token);
          if (!Array.isArray(result)) {
            return result;
          }
          const latest = currentConfig ? buildLspSettings(currentConfig) : buildLspSettings(config);
          return params.items.map((item, index) =>
            item.section === 'autoit' ? latest : result[index],
          );
        },
      },
    },
  };

  const newClient = new LanguageClient(
    'autoit-lsp-go',
    'AutoIt LSP (Go)',
    serverOptions,
    clientOptions,
  );
  client = newClient;

  try {
    await newClient.start();
    lspOutputChannel.appendLine('[client] AutoIt Go LSP server is running.');
    refreshOpenVirtualDocuments();
    return true;
  } catch (err) {
    if (client === newClient) {
      client = undefined;
    }
    const message = err instanceof Error ? err.message : String(err);
    lspOutputChannel.appendLine(`[client] Failed to start AutoIt Go LSP server: ${message}`);
    void vscode.window.showErrorMessage(
      vscode.l10n.t('AutoIt LSP (Go): Failed to start server: {0}', message),
    );
    return false;
  }
}

async function restartLanguageClient(
  context: vscode.ExtensionContext,
  notifyUser: boolean,
): Promise<void> {
  if (restartInFlight) {
    return restartInFlight;
  }

  restartInFlight = (async () => {
    try {
      await stopLanguageClient();
      currentConfig = await loadResolvedConfig(true);
      processRunner?.updateConfig(currentConfig);
      formatterController?.updateConfig(currentConfig);

      const started = await startLanguageClient(context, currentConfig);
      if (started && notifyUser) {
        vscode.window.setStatusBarMessage(vscode.l10n.t('AutoIt Go LSP server restarted.'), 3000);
      }
    } finally {
      restartInFlight = null;
    }
  })();

  return restartInFlight;
}

async function pushConfigToServer(config: ResolvedAutoItConfig): Promise<void> {
  if (!client || client.state !== State.Running) {
    return;
  }
  try {
    await client.sendNotification(DidChangeConfigurationNotification.type, {
      settings: buildInitializationOptions(config),
    });
  } catch (err) {
    const message = err instanceof Error ? err.message : String(err);
    lspOutputChannel?.appendLine(`[client] Failed to send configuration update: ${message}`);
  }
}

export async function activate(context: vscode.ExtensionContext): Promise<void> {
  currentConfig = await loadResolvedConfig();

  context.subscriptions.push(
    vscode.languages.setLanguageConfiguration('autoit', LANGUAGE_CONFIG),
  );

  processRunner = new AutoItProcessRunner(currentConfig);
  context.subscriptions.push(processRunner);

  formatterController = new AutoItFormatterController(currentConfig);
  context.subscriptions.push(formatterController);

  const getConfig = (): ResolvedAutoItConfig => {
    if (!currentConfig) {
      throw new Error('AutoIt configuration has not been initialized.');
    }
    return currentConfig;
  };

  context.subscriptions.push(...registerAutoItCommands(getConfig, processRunner));
  context.subscriptions.push(
    ...registerAutoItDebugger(getConfig, () => resolveServerBinary(context, getConfig())),
  );

  context.subscriptions.push(
    vscode.commands.registerCommand('autoit.restartServer', async () => {
      await restartLanguageClient(context, true);
    }),
  );

  context.subscriptions.push(
    vscode.workspace.onDidChangeConfiguration(async event => {
      if (!event.affectsConfiguration('autoit')) {
        return;
      }

      const lspBinaryChanged = event.affectsConfiguration('autoit.lsp.path');
      const includePathsChanged = event.affectsConfiguration('autoit.includePaths');

      currentConfig = await loadResolvedConfig(event.affectsConfiguration('autoit.aiPath'));
      processRunner?.updateConfig(currentConfig);
      formatterController?.updateConfig(currentConfig);

      if (includePathsChanged && currentConfig.syncIncludePathsToRegistry) {
        void syncIncludePathsToRegistry(currentConfig.userIncludePaths);
      }

      if (lspBinaryChanged) {
        await restartLanguageClient(context, true);
        return;
      }

      await pushConfigToServer(currentConfig);
    }),
  );

  context.subscriptions.push(
    vscode.workspace.onDidChangeWorkspaceFolders(async () => {
      currentConfig = await loadResolvedConfig();
      processRunner?.updateConfig(currentConfig);
      formatterController?.updateConfig(currentConfig);
      await pushConfigToServer(currentConfig);
    }),
  );

  virtualDocChangeEmitter = new vscode.EventEmitter<vscode.Uri>();
  context.subscriptions.push(
    virtualDocChangeEmitter,
    vscode.workspace.registerTextDocumentContentProvider(
      VIRTUAL_DOC_SCHEME,
      createBuiltinContentProvider(),
    ),
  );

  await startLanguageClient(context, currentConfig);
}

export async function deactivate(): Promise<void> {
  processRunner?.dispose();
  processRunner = undefined;

  formatterController?.dispose();
  formatterController = undefined;

  virtualDocChangeEmitter = undefined;

  await stopLanguageClient();
  currentConfig = undefined;
}
