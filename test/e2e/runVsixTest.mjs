import { spawnSync } from 'node:child_process';
import * as fs from 'node:fs';
import * as os from 'node:os';
import * as path from 'node:path';
import { fileURLToPath } from 'node:url';
import testElectron from '@vscode/test-electron';

const {
  downloadAndUnzipVSCode,
  resolveCliArgsFromVSCodeExecutablePath,
  runTests,
} = testElectron;

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const repoRoot = path.resolve(__dirname, '..', '..');

function parseVsixArg(argv) {
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--vsix' && i + 1 < argv.length) {
      return path.resolve(argv[i + 1]);
    }
    if (arg.startsWith('--vsix=')) {
      return path.resolve(arg.slice('--vsix='.length));
    }
  }
  if (process.env.VSIX_PATH) {
    return path.resolve(process.env.VSIX_PATH);
  }
  return null;
}

function findDefaultVsix() {
  const searchDirs = [repoRoot, path.join(repoRoot, 'vsix-artifact')];
  for (const dir of searchDirs) {
    if (!fs.existsSync(dir)) {
      continue;
    }
    const matches = fs
      .readdirSync(dir)
      .filter(name => /^autoit-lsp-go-.*\.vsix$/i.test(name))
      .sort()
      .reverse();
    if (matches.length > 0) {
      return path.join(dir, matches[0]);
    }
  }
  return null;
}

function quoteForCmd(arg) {
  return `"${String(arg).replace(/"/g, '""')}"`;
}

function runVsCodeCli(cliPath, args) {
  if (process.platform === 'win32' && /\.(cmd|bat)$/i.test(cliPath)) {
    const comspec = process.env.ComSpec || 'cmd.exe';
    const cmdLine = `"${[cliPath, ...args].map(quoteForCmd).join(' ')}"`;
    return spawnSync(comspec, ['/d', '/s', '/c', cmdLine], {
      encoding: 'utf8',
      stdio: 'pipe',
      windowsVerbatimArguments: true,
    });
  }
  return spawnSync(cliPath, args, {
    encoding: 'utf8',
    stdio: 'pipe',
  });
}

function createTestWorkspace(workspaceDir) {
  const eol = process.platform === 'win32' ? '\r\n' : '\n';
  const libDir = path.join(workspaceDir, 'lib');
  fs.mkdirSync(libDir, { recursive: true });

  const mathContent = [
    '#include-once',
    '',
    '; #FUNCTION# ============================================================',
    '; Name ..........: _AddNumbers',
    '; Description ...: 计算两个数字之和（包含中文注释测试 UTF-16）',
    '; =======================================================================',
    'Func _AddNumbers($iFirst, $iSecond = 10)',
    '    Local $iSum = $iFirst + $iSecond',
    '    Return $iSum',
    'EndFunc',
    '',
    'Global Const $g_iMathBase = 42',
    '',
  ].join(eol);

  const siblingContent = [
    '#include-once',
    '',
    '; 兄弟模块：不直接 #include math.au3，通过 main.au3 共享入口解析 _AddNumbers',
    'Func _SiblingCompute($iVal)',
    '    Local $iOut = _AddNumbers($iVal, $g_iMathBase)',
    '    Return $iOut',
    'EndFunc',
    '',
  ].join(eol);

  const mainContent = [
    '; 主入口脚本 — 中文注释测试 UTF-16 偏移',
    '#include "lib\\math.au3"',
    '#include "lib\\sibling.au3"',
    '',
    '#Region 主逻辑区域',
    '#cs',
    '嵌套块注释测试',
    '#cs',
    '内层注释',
    '#ce',
    '#ce',
    '',
    'Global $g_mConfig[]',
    '$g_mConfig.host = "127.0.0.1"',
    '$g_mConfig["port"] = 8080',
    '',
    'Func _LocalHelper($iA, $iB)',
    '    Local $iRes = _AddNumbers($iA, _ ; 续行测试',
    '        $iB)',
    '    Return $iRes',
    'EndFunc',
    '',
    'Func _DemoMain()',
    '    Local $iVal = _LocalHelper(1, 2)',
    '    Local $iSib = _SiblingCompute($iVal)',
    '    Local $sHost = $g_mConfig.host',
    '    MsgBox(0, "标题", $sHost & ":" & $iSib)',
    '    ',
    '    Return $iSib',
    'EndFunc',
    '#EndRegion',
    '',
  ].join(eol);

  fs.writeFileSync(path.join(libDir, 'math.au3'), mathContent, 'utf8');
  fs.writeFileSync(path.join(libDir, 'sibling.au3'), siblingContent, 'utf8');
  fs.writeFileSync(path.join(workspaceDir, 'main.au3'), mainContent, 'utf8');
}

async function main() {
  const vsixPath = parseVsixArg(process.argv.slice(2)) || findDefaultVsix();
  if (!vsixPath || !fs.existsSync(vsixPath)) {
    throw new Error(
      `VSIX file not found. Pass --vsix <path> or build autoit-lsp-go-*.vsix first (checked: ${vsixPath ?? 'repo root & vsix-artifact/'}).`,
    );
  }

  console.log(`[e2e-runner] Using VSIX: ${vsixPath}`);

  const tempRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'autoit-lsp-e2e-'));
  const userDataDir = path.join(tempRoot, 'user-data');
  const extensionsDir = path.join(tempRoot, 'extensions');
  const workspaceDir = path.join(tempRoot, 'workspace');

  fs.mkdirSync(path.join(userDataDir, 'User'), { recursive: true });
  fs.mkdirSync(extensionsDir, { recursive: true });
  fs.mkdirSync(workspaceDir, { recursive: true });

  // Pre-configure test VS Code profile so workspace trust never blocks activation
  // and on-type diagnostics debounce quickly.
  fs.writeFileSync(
    path.join(userDataDir, 'User', 'settings.json'),
    JSON.stringify(
      {
        'security.workspace.trust.enabled': false,
        'autoit.lsp.logLevel': 'debug',
        'autoit.diagnostics.debounceMs': 150,
        'autoit.diagnostics.onType': true,
        'autoit.enableDiagnostics': true,
        'autoit.workspace.enableBackgroundIndex': true,
        'autoit.definition.fallbackToWorkspace': true,
        'autoit.completion.autoInsertInclude': true,
      },
      null,
      2,
    ),
    'utf8',
  );

  createTestWorkspace(workspaceDir);

  try {
    console.log('[e2e-runner] Downloading/locating VS Code stable...');
    const vscodeExecutablePath = await downloadAndUnzipVSCode('stable');
    const [cliPath, ...cliBaseArgs] = resolveCliArgsFromVSCodeExecutablePath(vscodeExecutablePath);

    console.log(`[e2e-runner] Installing VSIX via VS Code CLI: ${cliPath}`);
    const installArgs = [
      ...cliBaseArgs,
      '--install-extension',
      vsixPath,
      '--force',
      '--user-data-dir',
      userDataDir,
      '--extensions-dir',
      extensionsDir,
    ];
    const installResult = runVsCodeCli(cliPath, installArgs);
    if (installResult.stdout) {
      process.stdout.write(installResult.stdout);
    }
    if (installResult.stderr) {
      process.stderr.write(installResult.stderr);
    }
    if (installResult.error) {
      throw new Error(`Failed to execute VS Code CLI: ${installResult.error.message}`);
    }
    if (installResult.status !== 0) {
      throw new Error(`VS Code CLI --install-extension failed with exit code ${installResult.status}`);
    }

    const installedEntries = fs.readdirSync(extensionsDir);
    const installedDirName = installedEntries.find(name => /^miku-n\.autoit-lsp-go-/i.test(name));
    if (!installedDirName) {
      throw new Error(
        `Expected MIKU-N.autoit-lsp-go inside ${extensionsDir}, found: [${installedEntries.join(', ')}]`,
      );
    }

    const installedExtDir = path.join(extensionsDir, installedDirName);
    const expectedDist = path.join(installedExtDir, 'dist', 'extension.js');
    if (!fs.existsSync(expectedDist)) {
      throw new Error(`Installed VSIX missing ${expectedDist}`);
    }
    if (process.platform === 'win32') {
      const expectedBin = path.join(installedExtDir, 'bin', 'autoit-lsp.exe');
      if (!fs.existsSync(expectedBin)) {
        throw new Error(`Installed VSIX missing Windows LSP binary ${expectedBin}`);
      }
    }
    console.log(`[e2e-runner] Verified installed extension at: ${installedExtDir}`);

    const launchArgs = [
      workspaceDir,
      '--user-data-dir',
      userDataDir,
      '--extensions-dir',
      extensionsDir,
      '--disable-gpu',
      '--skip-welcome',
      '--skip-release-notes',
      '--disable-workspace-trust',
    ];
    if (process.platform === 'linux') {
      launchArgs.push('--no-sandbox');
    }

    console.log('[e2e-runner] Launching real VS Code to run E2E suite...');
    await runTests({
      vscodeExecutablePath,
      extensionDevelopmentPath: path.join(__dirname, 'harness-ext'),
      extensionTestsPath: path.join(__dirname, 'suite.cjs'),
      extensionTestsEnv: {
        AUTOIT_E2E_EXTENSIONS_DIR: extensionsDir,
        AUTOIT_E2E_WORKSPACE_DIR: workspaceDir,
        AUTOIT_E2E_VSIX_PATH: vsixPath,
      },
      launchArgs,
    });

    console.log('[e2e-runner] All real VS Code VSIX E2E tests PASSED!');
  } finally {
    try {
      fs.rmSync(tempRoot, { recursive: true, force: true, maxRetries: 5, retryDelay: 200 });
    } catch (cleanupErr) {
      console.warn(`[e2e-runner] Warning: temp cleanup skipped (${cleanupErr.message})`);
    }
  }
}

main().catch(err => {
  console.error('[e2e-runner] FAILED:', err);
  process.exit(1);
});
