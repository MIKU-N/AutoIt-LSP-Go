#!/usr/bin/env node
/**
 * Exports static AutoIt3 built-in signatures, hover docs, and completion items
 * from the AutoIt-VSCode reference repository into a deterministic gzipped JSON
 * dataset embedded by the Go LSP server (`server/internal/builtins/data/builtins.json.gz`).
 *
 * Usage:
 *   node scripts/export-builtins.mjs [--source /opt/AutoIt-VSCode/src] [--out server/internal/builtins/data/builtins.json.gz]
 */

import fs from 'node:fs';
import path from 'node:path';
import zlib from 'node:zlib';
import { registerHooks } from 'node:module';
import { fileURLToPath, pathToFileURL } from 'node:url';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const REPO_ROOT = path.resolve(__dirname, '..');

function parseArgs(argv) {
  let sourceDir = '/opt/AutoIt-VSCode/src';
  let outFile = path.join(REPO_ROOT, 'server', 'internal', 'builtins', 'data', 'builtins.json.gz');

  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === '--source' && argv[i + 1]) {
      sourceDir = path.resolve(argv[++i]);
    } else if (arg === '--out' && argv[i + 1]) {
      outFile = path.resolve(argv[++i]);
    } else if (arg === '--help' || arg === '-h') {
      console.log('Usage: node scripts/export-builtins.mjs [--source <srcDir>] [--out <out.json.gz>]');
      process.exit(0);
    }
  }
  return { sourceDir, outFile };
}

const { sourceDir, outFile } = parseArgs(process.argv.slice(2));

if (!fs.existsSync(sourceDir)) {
  console.error(`Source directory does not exist: ${sourceDir}`);
  process.exit(1);
}

// Known upstream include filename typos normalized to actual AutoIt3 Include/*.au3 filenames.
const INCLUDE_FIXUPS = new Map([
  ['ButtonConstant.au3', 'ButtonConstants.au3'],
  ['WinAPITHeme.au3', 'WinAPITheme.au3'],
]);

function normalizeInclude(inc) {
  if (!inc || typeof inc !== 'string') return '';
  const trimmed = inc.trim();
  return INCLUDE_FIXUPS.get(trimmed) ?? trimmed;
}

function normalizeDetail(detail) {
  if (!detail || typeof detail !== 'string') return '';
  let result = detail.trim();
  for (const [bad, good] of INCLUDE_FIXUPS.entries()) {
    if (result.includes(bad)) {
      result = result.replaceAll(bad, good);
    }
  }
  return result;
}

function normalizeDoc(doc) {
  if (!doc) return '';
  let text = typeof doc === 'string' ? doc : typeof doc.value === 'string' ? doc.value : String(doc);
  text = text.replace(/\r\n/g, '\n').replace(/\r/g, '\n').trim();
  for (const [bad, good] of INCLUDE_FIXUPS.entries()) {
    if (text.includes(bad)) {
      text = text.replaceAll(bad, good);
    }
  }
  return text;
}

// Mock 'vscode' ESM module using standard LSP 3.17 CompletionItemKind values (1..25).
const MOCK_VSCODE_SOURCE = `
export const CompletionItemKind = Object.freeze({
  Text: 1,
  Method: 2,
  Function: 3,
  Constructor: 4,
  Field: 5,
  Variable: 6,
  Class: 7,
  Interface: 8,
  Module: 9,
  Property: 10,
  Unit: 11,
  Value: 12,
  Enum: 13,
  Keyword: 14,
  Snippet: 15,
  Color: 16,
  File: 17,
  Reference: 18,
  Folder: 19,
  EnumMember: 20,
  Constant: 21,
  Struct: 22,
  Event: 23,
  Operator: 24,
  TypeParameter: 25,
});

export class SnippetString {
  constructor(value = '') {
    this.value = String(value);
    this._tabstop = 1;
    this.__isSnippetString = true;
  }
  static _escape(value) {
    return String(value).replace(/\\$|}|\\\\/g, '\\\\$&');
  }
  appendText(string) {
    this.value += SnippetString._escape(string);
    return this;
  }
  appendTabstop(number = this._tabstop++) {
    this.value += '\$' + number;
    return this;
  }
  appendPlaceholder(value, number = this._tabstop++) {
    if (typeof value === 'function') {
      const nested = new SnippetString();
      nested._tabstop = this._tabstop;
      value(nested);
      this._tabstop = nested._tabstop;
      this.value += '\${' + number + ':' + nested.value + '}';
    } else {
      this.value += '\${' + number + ':' + SnippetString._escape(value) + '}';
    }
    return this;
  }
  appendChoice(values, number = this._tabstop++) {
    const escaped = values.map(v => String(v).replace(/[,|\\\\]/g, '\\\\$&')).join(',');
    this.value += '\${' + number + '|' + escaped + '|}';
    return this;
  }
  appendVariable(name, defaultValue) {
    if (defaultValue === undefined) {
      this.value += '\$' + name;
    } else {
      this.value += '\${' + name + ':' + SnippetString._escape(defaultValue) + '}';
    }
    return this;
  }
}

export class MarkdownString {
  constructor(value = '') {
    this.value = String(value);
    this.__isMarkdownString = true;
  }
  appendText(value) {
    this.value += String(value);
    return this;
  }
  appendMarkdown(value) {
    this.value += String(value);
    return this;
  }
  appendCodeblock(value, language = '') {
    const prefix = this.value.length > 0 && !this.value.endsWith('\\n') ? '\\n\\n' : '';
    this.value += prefix + '\`\`\`' + language + '\\n' + value + '\\n\`\`\`';
    return this;
  }
}

export const workspace = {
  getConfiguration() {
    return {
      get(_key, defaultValue) {
        return defaultValue ?? false;
      },
    };
  },
  onDidChangeConfiguration() {
    return { dispose() {} };
  },
};

export const window = {
  showErrorMessage() {},
};
`;

const normalizedSourceDir = path.resolve(sourceDir) + path.sep;
const loadedFiles = new Set();

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === 'vscode') {
      return { url: 'virtual:vscode', shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL && context.parentURL.startsWith('file:')) {
      const parentPath = fileURLToPath(context.parentURL);
      const basePath = path.resolve(path.dirname(parentPath), specifier);
      const candidates = [basePath, `${basePath}.js`, path.join(basePath, 'index.js')];
      for (const candidate of candidates) {
        if (fs.existsSync(candidate) && fs.statSync(candidate).isFile()) {
          return { url: pathToFileURL(candidate).href, shortCircuit: true };
        }
      }
    }
    return nextResolve(specifier, context);
  },
  load(url, context, nextLoad) {
    if (url === 'virtual:vscode') {
      return { format: 'module', source: MOCK_VSCODE_SOURCE, shortCircuit: true };
    }
    if (url.startsWith('file:')) {
      const filePath = fileURLToPath(url);
      if (filePath.startsWith(normalizedSourceDir) && filePath.endsWith('.js')) {
        loadedFiles.add(filePath);
        const source = fs.readFileSync(filePath, 'utf8');
        return { format: 'module', source, shortCircuit: true };
      }
    }
    return nextLoad(url, context);
  },
});

function walkJsFiles(dir) {
  const results = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      results.push(...walkJsFiles(full));
    } else if (entry.isFile() && entry.name.endsWith('.js') && entry.name !== 'index.js') {
      results.push(full);
    }
  }
  return results.sort();
}

async function main() {
  const sigDir = path.join(sourceDir, 'signatures');
  const compDir = path.join(sourceDir, 'completions');
  const expectedSigFiles = walkJsFiles(sigDir);
  const expectedCompFiles = walkJsFiles(compDir);

  const signaturesIndexMod = await import(pathToFileURL(path.join(sigDir, 'index.js')).href);
  const udfRegistryMod = await import(pathToFileURL(path.join(sourceDir, 'udfRegistry.js')).href);
  const keywordsMod = await import(pathToFileURL(path.join(sigDir, 'keywords.js')).href);
  const macrosMod = await import(pathToFileURL(path.join(sigDir, 'macros.js')).href);

  // Verify every signature & completion module on disk was actually loaded.
  const missingSig = expectedSigFiles.filter(f => !loadedFiles.has(f));
  const missingComp = expectedCompFiles.filter(f => !loadedFiles.has(f));
  if (missingSig.length > 0 || missingComp.length > 0) {
    console.error('Unloaded source modules detected:', { missingSig, missingComp });
    process.exit(1);
  }

  const rawSignatures = signaturesIndexMod.default ?? {};
  const rawCompletions = udfRegistryMod.completions ?? [];
  const rawHovers = udfRegistryMod.hovers ?? {};

  const keywordSet = new Set(Object.keys(keywordsMod.default ?? {}).map(k => k.toLowerCase()));
  const macroSet = new Set(Object.keys(macrosMod.default ?? {}).map(k => k.toLowerCase()));

  // Index completion metadata by lowercase label so we can enrich signatures & hovers
  // (especially `requiredInclude`, `detail`, `kind`, and `insertText`).
  const completionMetaByLower = new Map();
  for (const item of rawCompletions) {
    if (!item || typeof item.label !== 'string') continue;
    const key = item.label.toLowerCase();
    const existing = completionMetaByLower.get(key);
    const reqInc = normalizeInclude(item.requiredInclude);
    if (!existing || (!existing.requiredInclude && reqInc)) {
      completionMetaByLower.set(key, {
        label: item.label,
        kind: typeof item.kind === 'number' ? item.kind : 1,
        detail: normalizeDetail(item.detail),
        documentation: normalizeDoc(item.documentation),
        requiredInclude: reqInc,
      });
    }
  }

  // Build deduplicated CompletionEntry list (preserving deterministic ordering & merging insertText from keywords).
  const rawSignatureInsertText = new Map();
  for (const [name, sig] of Object.entries(rawSignatures)) {
    if (sig && sig.insertText) {
      rawSignatureInsertText.set(name.toLowerCase(), sig.insertText);
    }
  }

  const completionsMap = new Map();
  for (const item of rawCompletions) {
    if (!item || typeof item.label !== 'string' || !item.label.trim()) continue;
    const key = item.label.toLowerCase();
    const kind = typeof item.kind === 'number' && item.kind >= 1 && item.kind <= 25 ? item.kind : 1;
    const detail = normalizeDetail(item.detail);
    const documentation = normalizeDoc(item.documentation);
    const requiredInclude = normalizeInclude(item.requiredInclude);

    // Handle upstream typo `inserText` in send_keys.js and missing snippet forwarding in keywords.js.
    const rawInsert = item.insertText ?? item.inserText ?? rawSignatureInsertText.get(key);
    let insertText = '';
    let isSnippet = false;
    if (rawInsert) {
      if (typeof rawInsert === 'object' && rawInsert.__isSnippetString) {
        insertText = rawInsert.value;
        isSnippet = true;
      } else if (typeof rawInsert === 'string' && rawInsert !== item.label) {
        insertText = rawInsert;
      }
    }

    const entry = {
      label: item.label,
      kind,
    };
    if (detail) entry.detail = detail;
    if (documentation) entry.documentation = documentation;
    if (insertText) entry.insertText = insertText;
    if (isSnippet) entry.isSnippet = true;
    if (requiredInclude) entry.requiredInclude = requiredInclude;

    // Deduplicate case-insensitively while preferring richer entries (with docs/include/snippet).
    const prev = completionsMap.get(key);
    if (!prev) {
      completionsMap.set(key, entry);
    } else {
      const prevScore =
        (prev.documentation ? 2 : 0) + (prev.requiredInclude ? 2 : 0) + (prev.isSnippet ? 1 : 0);
      const currScore =
        (entry.documentation ? 2 : 0) + (entry.requiredInclude ? 2 : 0) + (entry.isSnippet ? 1 : 0);
      if (currScore > prevScore) {
        completionsMap.set(key, entry);
      }
    }
  }

  const completions = Array.from(completionsMap.values()).sort((a, b) =>
    a.label.toLowerCase().localeCompare(b.label.toLowerCase()),
  );

  // Build callable function SignatureEntry list (excludes keywords and macros, which have no call signatures).
  const signatures = [];
  for (const [name, sig] of Object.entries(rawSignatures)) {
    if (!sig || typeof sig !== 'object') continue;
    const lower = name.toLowerCase();
    if (keywordSet.has(lower) || macroSet.has(lower)) {
      continue;
    }
    const meta = completionMetaByLower.get(lower);
    const label = typeof sig.label === 'string' && sig.label.trim() ? sig.label.trim() : `${name}()`;
    const documentation = normalizeDoc(sig.documentation);
    const params = Array.isArray(sig.params)
      ? sig.params
          .filter(p => p && typeof p.label === 'string')
          .map(p => {
            const paramObj = { label: p.label.trim() };
            const pDoc = normalizeDoc(p.documentation);
            if (pDoc) paramObj.documentation = pDoc;
            return paramObj;
          })
      : [];

    const entry = {
      name,
      label,
    };
    if (documentation) entry.documentation = documentation;
    if (params.length > 0) entry.params = params;
    if (meta?.detail) entry.detail = meta.detail;
    if (meta?.requiredInclude) entry.requiredInclude = meta.requiredInclude;

    signatures.push(entry);
  }
  signatures.sort((a, b) => a.name.toLowerCase().localeCompare(b.name.toLowerCase()));

  // Build unified HoverEntry list covering functions, UDFs, WinAPIEx, macros, keywords, constants, directives.
  const hoversMap = new Map();

  // First seed from signatures (functions + UDFs + WinAPIEx) so they carry canonical signature strings.
  for (const sig of signatures) {
    const lower = sig.name.toLowerCase();
    const entry = {
      name: sig.name,
      kind: 3, // LSP CompletionItemKind.Function
      signature: sig.label,
    };
    if (sig.documentation) entry.documentation = sig.documentation;
    if (sig.detail) entry.detail = sig.detail;
    if (sig.requiredInclude) entry.requiredInclude = sig.requiredInclude;
    hoversMap.set(lower, entry);
  }

  // Next add all hover items from udfRegistry.hovers (macros, keywords, constants, directives, etc.).
  for (const [name, hoverVal] of Object.entries(rawHovers)) {
    const lower = name.toLowerCase();
    if (hoversMap.has(lower)) continue;

    const meta = completionMetaByLower.get(lower);
    let documentation = '';
    let signature = '';

    if (Array.isArray(hoverVal)) {
      documentation = normalizeDoc(hoverVal[0]);
      // Extract signature label from ```\r<label>\r``` when different from plain symbol name
      if (typeof hoverVal[1] === 'string') {
        const cleaned = hoverVal[1]
          .replace(/^```[a-zA-Z0-9_-]*\s*/, '')
          .replace(/\s*```$/, '')
          .trim();
        if (cleaned && cleaned.toLowerCase() !== lower) {
          signature = cleaned;
        }
      }
    } else {
      documentation = normalizeDoc(hoverVal);
    }

    const entry = {
      name: meta?.label || name,
      kind: meta?.kind || (name.startsWith('@') ? 6 : name.startsWith('$') ? 21 : 14),
    };
    if (signature) entry.signature = signature;
    if (documentation) entry.documentation = documentation;
    if (meta?.detail) entry.detail = meta.detail;
    if (meta?.requiredInclude) entry.requiredInclude = meta.requiredInclude;

    hoversMap.set(lower, entry);
  }

  const hovers = Array.from(hoversMap.values()).sort((a, b) =>
    a.name.toLowerCase().localeCompare(b.name.toLowerCase()),
  );

  const dataset = {
    version: 1,
    sourceModules: {
      signatureModules: expectedSigFiles.length,
      completionModules: expectedCompFiles.length,
    },
    signatures,
    hovers,
    completions,
  };

  const jsonBytes = Buffer.from(JSON.stringify(dataset), 'utf8');
  const gzBytes = zlib.gzipSync(jsonBytes, { level: 9 });

  fs.mkdirSync(path.dirname(outFile), { recursive: true });
  fs.writeFileSync(outFile, gzBytes);

  // Summary diagnostics & sanity checks
  const sigsWithInclude = signatures.filter(s => Boolean(s.requiredInclude)).length;
  const compsWithInclude = completions.filter(c => Boolean(c.requiredInclude)).length;
  const sigsWithDoc = signatures.filter(s => Boolean(s.documentation)).length;
  const compsWithDoc = completions.filter(c => Boolean(c.documentation)).length;
  const snippetCount = completions.filter(c => c.isSnippet).length;

  console.log(
    JSON.stringify(
      {
        outFile,
        signatureModules: expectedSigFiles.length,
        completionModules: expectedCompFiles.length,
        signatures: signatures.length,
        signaturesWithDoc: sigsWithDoc,
        signaturesWithRequiredInclude: sigsWithInclude,
        hovers: hovers.length,
        completions: completions.length,
        completionsWithDoc: compsWithDoc,
        completionsWithRequiredInclude: compsWithInclude,
        snippets: snippetCount,
        rawJsonBytes: jsonBytes.length,
        gzipBytes: gzBytes.length,
      },
      null,
      2,
    ),
  );
}

main().catch(err => {
  console.error(err);
  process.exit(1);
});
