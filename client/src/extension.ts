import * as fs from 'fs';
import * as path from 'path';
import * as vscode from 'vscode';
import {
  DidChangeConfigurationNotification,
  LanguageClient,
  State,
  TransportKind,
} from 'vscode-languageclient/node';
import type {
  Executable,
  LanguageClientOptions,
  ServerOptions,
} from 'vscode-languageclient/node';
import { registerAutoItCommands } from './commands';
import {
  buildInitializationOptions,
  buildLspSettings,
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

let client: LanguageClient | undefined;
let processRunner: AutoItProcessRunner | undefined;
let formatterController: AutoItFormatterController | undefined;
let lspOutputChannel: vscode.OutputChannel | undefined;
let au3FileWatcher: vscode.FileSystemWatcher | undefined;
let currentConfig: ResolvedAutoItConfig | undefined;
let restartInFlight: Promise<void> | null = null;

function isExistingFile(filePath: string): boolean {
  if (!filePath) {
    return false;
  }
  try {
    return fs.statSync(filePath).isFile();
  } catch {
    return false;
  }
}

interface BinaryResolution {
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
function resolveServerBinary(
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

async function startLanguageClient(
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
      const msg = `AutoIt LSP (Go): Configured server binary not found at "${resolution.customOverrideMissing}" (autoit.lsp.path).`;
      lspOutputChannel.appendLine(`[client] ${msg}`);
      void vscode.window.showErrorMessage(msg);
    } else {
      const searched = resolution.searchedPaths.join(', ');
      const msg =
        `AutoIt LSP (Go): Language server binary not found. ` +
        `Set "autoit.lsp.path" to a valid autoit-lsp binary or reinstall the extension.`;
      lspOutputChannel.appendLine(`[client] ${msg}`);
      lspOutputChannel.appendLine(`[client] Searched paths: ${searched}`);
      void vscode.window.showWarningMessage(msg);
    }
    return false;
  }

  lspOutputChannel.appendLine(`[client] Starting Go LSP server: ${resolution.binaryPath}`);

  const executable: Executable = {
    command: resolution.binaryPath,
    args: [],
    transport: TransportKind.stdio,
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
    return true;
  } catch (err) {
    if (client === newClient) {
      client = undefined;
    }
    const message = err instanceof Error ? err.message : String(err);
    lspOutputChannel.appendLine(`[client] Failed to start AutoIt Go LSP server: ${message}`);
    void vscode.window.showErrorMessage(`AutoIt LSP (Go): Failed to start server: ${message}`);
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
        vscode.window.setStatusBarMessage('AutoIt Go LSP server restarted.', 3000);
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

  await startLanguageClient(context, currentConfig);
}

export async function deactivate(): Promise<void> {
  processRunner?.dispose();
  processRunner = undefined;

  formatterController?.dispose();
  formatterController = undefined;

  await stopLanguageClient();
  currentConfig = undefined;
}
