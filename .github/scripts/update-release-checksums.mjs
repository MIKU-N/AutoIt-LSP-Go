#!/usr/bin/env node
/**
 * Safely updates a single platform's SHA-256 checksum block inside a GitHub
 * Release description (or a local Markdown file with --file), preserving all
 * surrounding release notes and every other platform's checksum block.
 *
 * Zero external dependencies — pure Node.js built-ins only.
 *
 * Usage:
 *   # Local file mode (e.g. initializing release-body.md or unit testing)
 *   node .github/scripts/update-release-checksums.mjs \
 *     --file release-body.md \
 *     --init-markers \
 *     --platform vsix \
 *     --asset release-artifacts/autoit-lsp-go-0.2.0.vsix
 *
 *   # GitHub Release mode (compare-and-retry via gh CLI)
 *   node .github/scripts/update-release-checksums.mjs \
 *     --repo owner/repo \
 *     --tag v0.2.0 \
 *     --platform windows \
 *     --asset server-bins/autoit-lsp-0.2.0-windows-amd64.exe \
 *     --asset server-bins/autoit-lsp-0.2.0-windows-arm64.exe
 */

import { execFileSync } from 'node:child_process';
import { createHash, randomInt } from 'node:crypto';
import { mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { basename, join, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

export const CHECKSUMS_HEADING = '## Checksums (SHA-256)';

export const PLATFORM_ORDER = ['vsix', 'windows', 'linux', 'macos'];

export const PLATFORM_TITLES = {
  vsix: '### VS Code Extension (VSIX)',
  windows: '### Standalone Server (Windows)',
  linux: '### Standalone Server (Linux)',
  macos: '### Standalone Server (macOS)',
};

const PLATFORM_STAGGER_MS = {
  vsix: 0,
  windows: 0,
  linux: 400,
  macos: 800,
};

const SHA256_RE = /^[0-9a-f]{64}$/i;
const INVALID_NAME_RE = /[`|\r\n]/;

export function markerStart(platform) {
  return `<!-- sha256:${platform} -->`;
}

export function markerEnd(platform) {
  return `<!-- /sha256:${platform} -->`;
}

export function emptyMarkerBlock(platform) {
  return `${markerStart(platform)}\n${markerEnd(platform)}`;
}

export function normalizeNewlines(text) {
  return String(text ?? '').replace(/\r\n/g, '\n');
}

export function computeFileSha256(filePath) {
  const buf = readFileSync(filePath);
  return createHash('sha256').update(buf).digest('hex');
}

export function validateEntries(platform, entries) {
  if (!Object.prototype.hasOwnProperty.call(PLATFORM_TITLES, platform)) {
    throw new Error(
      `Unsupported platform '${platform}'. Expected one of: ${PLATFORM_ORDER.join(', ')}`
    );
  }
  if (!Array.isArray(entries) || entries.length === 0) {
    throw new Error('At least one --asset or --entry must be provided.');
  }
  return entries.map((entry) => {
    const name = String(entry.name ?? '').trim();
    const sha256 = String(entry.sha256 ?? '').trim().toLowerCase();
    if (!name || INVALID_NAME_RE.test(name)) {
      throw new Error(`Invalid asset filename: '${name}'`);
    }
    if (!SHA256_RE.test(sha256)) {
      throw new Error(`Invalid SHA-256 digest for '${name}': '${sha256}'`);
    }
    return { name, sha256 };
  });
}

export function renderPlatformBlock(platform, entries) {
  const valid = validateEntries(platform, entries);
  const title = PLATFORM_TITLES[platform];
  const rows = valid.map(({ name, sha256 }) => `| \`${name}\` | \`${sha256}\` |`);
  return [
    markerStart(platform),
    title,
    '',
    '| File | SHA-256 |',
    '| --- | --- |',
    ...rows,
    markerEnd(platform),
  ].join('\n');
}

export function extractPlatformBlock(body, platform) {
  const normalized = normalizeNewlines(body);
  const startToken = markerStart(platform);
  const endToken = markerEnd(platform);
  const startIdx = normalized.indexOf(startToken);
  if (startIdx === -1) {
    return null;
  }
  const endIdx = normalized.indexOf(endToken, startIdx + startToken.length);
  if (endIdx === -1) {
    throw new Error(
      `Malformed checksum marker in body: found '${startToken}' without matching '${endToken}'.`
    );
  }
  return {
    startIdx,
    endIdx: endIdx + endToken.length,
    content: normalized.slice(startIdx, endIdx + endToken.length),
  };
}

export function hasExactPlatformBlock(body, platform, expectedBlock) {
  const found = extractPlatformBlock(body, platform);
  return found !== null && found.content === expectedBlock;
}

function renderMissingScaffold(targetPlatform, renderedBlock, initMarkers) {
  const platformsToRender = initMarkers ? PLATFORM_ORDER : [targetPlatform];
  return platformsToRender
    .map((p) => (p === targetPlatform ? renderedBlock : emptyMarkerBlock(p)))
    .join('\n\n');
}

/**
 * Returns an updated copy of `body` where ONLY `platform`'s marker block is
 * created or replaced with `renderedBlock`. Surrounding release notes and all
 * other platform marker blocks remain byte-for-byte intact.
 */
export function spliceChecksumBlock(body, platform, entries, options = {}) {
  const { initMarkers = false } = options;
  const normalized = normalizeNewlines(body);
  const renderedBlock = renderPlatformBlock(platform, entries);

  // Snapshot all other existing platform blocks before splicing so we can
  // assert none of them are ever accidentally altered or dropped.
  const otherBlocksBefore = new Map();
  for (const other of PLATFORM_ORDER) {
    if (other === platform) {
      continue;
    }
    const found = extractPlatformBlock(normalized, other);
    if (found !== null) {
      otherBlocksBefore.set(other, found.content);
    }
  }

  let nextBody;
  const existing = extractPlatformBlock(normalized, platform);

  if (existing !== null) {
    nextBody =
      normalized.slice(0, existing.startIdx) +
      renderedBlock +
      normalized.slice(existing.endIdx);
  } else {
    const headingMatch = /^## Checksums \(SHA-256\)[ \t]*$/m.exec(normalized);
    if (headingMatch !== null) {
      // Find the end of the last existing checksum marker block after the heading,
      // or insert immediately beneath the heading if none exist yet.
      let insertPos = headingMatch.index + headingMatch[0].length;
      for (const other of PLATFORM_ORDER) {
        const found = extractPlatformBlock(normalized, other);
        if (found !== null && found.endIdx > insertPos) {
          insertPos = found.endIdx;
        }
      }
      const before = normalized.slice(0, insertPos).replace(/[ \t]*\n*$/, '');
      const after = normalized.slice(insertPos).replace(/^\n*/, '');
      const inserted = initMarkers
        ? PLATFORM_ORDER.filter((p) => p === platform || !otherBlocksBefore.has(p))
            .map((p) => (p === platform ? renderedBlock : emptyMarkerBlock(p)))
            .join('\n\n')
        : renderedBlock;
      nextBody = after
        ? `${before}\n\n${inserted}\n\n${after}`
        : `${before}\n\n${inserted}\n`;
    } else {
      const trimmedEnd = normalized.replace(/\n+$/, '');
      const section = `${CHECKSUMS_HEADING}\n\n${renderMissingScaffold(
        platform,
        renderedBlock,
        initMarkers
      )}\n`;
      nextBody = trimmedEnd ? `${trimmedEnd}\n\n${section}` : section;
    }
  }

  // If --init-markers was requested and the target block already existed, ensure
  // any missing sibling markers are also appended cleanly under the last block.
  if (initMarkers) {
    const missingOthers = PLATFORM_ORDER.filter(
      (p) => p !== platform && extractPlatformBlock(nextBody, p) === null
    );
    if (missingOthers.length > 0) {
      let lastEnd = -1;
      for (const p of PLATFORM_ORDER) {
        const found = extractPlatformBlock(nextBody, p);
        if (found !== null && found.endIdx > lastEnd) {
          lastEnd = found.endIdx;
        }
      }
      if (lastEnd !== -1) {
        const additions = missingOthers.map((p) => emptyMarkerBlock(p)).join('\n\n');
        const before = nextBody.slice(0, lastEnd);
        const after = nextBody.slice(lastEnd).replace(/^\n*/, '');
        nextBody = after
          ? `${before}\n\n${additions}\n\n${after}`
          : `${before}\n\n${additions}\n`;
      }
    }
  }

  // Safety invariant: every previously existing sibling block must remain verbatim.
  for (const [other, originalContent] of otherBlocksBefore.entries()) {
    const afterOther = extractPlatformBlock(nextBody, other);
    if (afterOther === null || afterOther.content !== originalContent) {
      throw new Error(
        `Safety check failed: splicing '${platform}' unexpectedly altered '${other}' block.`
      );
    }
  }

  if (!hasExactPlatformBlock(nextBody, platform, renderedBlock)) {
    throw new Error(`Safety check failed: spliced body is missing '${platform}' block.`);
  }

  return nextBody;
}

function sleep(ms) {
  return new Promise((resolvePromise) => {
    setTimeout(resolvePromise, ms);
  });
}

function readReleaseBodyViaGh(repo, tag) {
  const args = ['release', 'view', tag, '--json', 'body'];
  if (repo) {
    args.push('--repo', repo);
  }
  const stdout = execFileSync('gh', args, {
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  const parsed = JSON.parse(stdout);
  return normalizeNewlines(parsed.body ?? '');
}

function writeReleaseBodyViaGh(repo, tag, body) {
  const tmpDir = mkdtempSync(join(tmpdir(), 'release-checksums-'));
  const notesPath = join(tmpDir, 'release-body.md');
  try {
    writeFileSync(notesPath, body, 'utf8');
    const args = ['release', 'edit', tag, '--notes-file', notesPath];
    if (repo) {
      args.push('--repo', repo);
    }
    execFileSync('gh', args, {
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'pipe'],
    });
  } finally {
    rmSync(tmpDir, { recursive: true, force: true });
  }
}

export async function updateReleaseChecksums(options) {
  const {
    repo,
    tag,
    platform,
    entries,
    initMarkers = false,
    maxAttempts = 8,
    retryDelayMs = 750,
    settleDelayMs = 1500,
    readBody = () => readReleaseBodyViaGh(repo, tag),
    writeBody = (nextBody) => writeReleaseBodyViaGh(repo, tag, nextBody),
  } = options;

  const validEntries = validateEntries(platform, entries);
  const expectedBlock = renderPlatformBlock(platform, validEntries);

  const initialStagger = PLATFORM_STAGGER_MS[platform] ?? 0;
  if (initialStagger > 0 && settleDelayMs > 0) {
    await sleep(initialStagger);
  }

  let lastError = null;
  for (let attempt = 1; attempt <= maxAttempts; attempt += 1) {
    try {
      const currentBody = normalizeNewlines(await readBody());
      if (hasExactPlatformBlock(currentBody, platform, expectedBlock) && !initMarkers) {
        console.log(
          `[${platform}] Release '${tag}' already has up-to-date SHA-256 checksums (attempt ${attempt}/${maxAttempts}).`
        );
        return { updated: false, attempts: attempt };
      }

      const nextBody = spliceChecksumBlock(currentBody, platform, validEntries, {
        initMarkers,
      });

      if (nextBody === currentBody) {
        console.log(
          `[${platform}] Release '${tag}' body unchanged (attempt ${attempt}/${maxAttempts}).`
        );
        return { updated: false, attempts: attempt };
      }

      await writeBody(nextBody);

      // Brief settle window with jitter so any concurrent platform edit that
      // started from a stale body lands before our confirmation read.
      if (settleDelayMs > 0) {
        const jitter = randomInt(0, Math.max(1, retryDelayMs));
        await sleep(settleDelayMs + jitter);
      }

      const verifiedBody = normalizeNewlines(await readBody());
      if (hasExactPlatformBlock(verifiedBody, platform, expectedBlock)) {
        console.log(
          `[${platform}] Verified SHA-256 checksums in Release '${tag}' (attempt ${attempt}/${maxAttempts}).`
        );
        return { updated: true, attempts: attempt };
      }

      lastError = new Error(
        `[${platform}] Concurrent release body update overwrote '${platform}' block on attempt ${attempt}/${maxAttempts}.`
      );
      console.warn(lastError.message);
    } catch (err) {
      lastError = err;
      const stderr = err?.stderr ? String(err.stderr).trim() : '';
      const detail = stderr ? `${err.message} (${stderr})` : err.message;
      console.warn(
        `[${platform}] Release checksum update attempt ${attempt}/${maxAttempts} failed: ${detail}`
      );
    }

    if (attempt < maxAttempts) {
      const backoff = retryDelayMs * attempt + randomInt(0, Math.max(1, retryDelayMs));
      await sleep(backoff);
    }
  }

  throw new Error(
    `Failed to update '${platform}' checksums on Release '${tag}' after ${maxAttempts} attempts: ${
      lastError ? lastError.message : 'unknown error'
    }`
  );
}

function parseArgs(argv) {
  const opts = {
    repo: process.env.GITHUB_REPOSITORY || '',
    tag: '',
    file: '',
    platform: '',
    assets: [],
    entries: [],
    initMarkers: false,
    maxAttempts: 8,
    retryDelayMs: 750,
  };

  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    const nextValue = () => {
      if (i + 1 >= argv.length) {
        throw new Error(`Missing value for option '${arg}'`);
      }
      i += 1;
      return argv[i];
    };

    switch (arg) {
      case '--repo':
        opts.repo = nextValue();
        break;
      case '--tag':
        opts.tag = nextValue();
        break;
      case '--file':
        opts.file = nextValue();
        break;
      case '--platform':
        opts.platform = nextValue();
        break;
      case '--asset':
        opts.assets.push(nextValue());
        break;
      case '--entry': {
        const raw = nextValue();
        const eqIdx = raw.lastIndexOf('=');
        if (eqIdx <= 0 || eqIdx === raw.length - 1) {
          throw new Error(`Invalid --entry '${raw}'. Expected '<filename>=<sha256>'.`);
        }
        opts.entries.push({
          name: raw.slice(0, eqIdx),
          sha256: raw.slice(eqIdx + 1),
        });
        break;
      }
      case '--init-markers':
        opts.initMarkers = true;
        break;
      case '--max-attempts': {
        const parsed = Number.parseInt(nextValue(), 10);
        if (!Number.isInteger(parsed) || parsed < 1) {
          throw new Error('--max-attempts must be a positive integer.');
        }
        opts.maxAttempts = parsed;
        break;
      }
      case '--retry-delay-ms': {
        const parsed = Number.parseInt(nextValue(), 10);
        if (!Number.isInteger(parsed) || parsed < 0) {
          throw new Error('--retry-delay-ms must be a non-negative integer.');
        }
        opts.retryDelayMs = parsed;
        break;
      }
      case '--help':
      case '-h':
        printUsage();
        process.exit(0);
        break;
      default:
        throw new Error(`Unknown argument: '${arg}'`);
    }
  }

  return opts;
}

function printUsage() {
  console.log(
    [
      'Usage:',
      '  node .github/scripts/update-release-checksums.mjs --platform <vsix|windows|linux|macos> \\',
      '    (--file <path> | --tag <tag> [--repo <owner/repo>]) \\',
      '    (--asset <path> | --entry <name>=<sha256>)... [--init-markers]',
    ].join('\n')
  );
}

async function main() {
  const opts = parseArgs(process.argv.slice(2));

  if (!opts.platform) {
    throw new Error('--platform is required.');
  }
  if (Boolean(opts.file) === Boolean(opts.tag)) {
    throw new Error('Specify exactly one of --file <path> or --tag <tag>.');
  }

  const allEntries = [...opts.entries];
  for (const assetPath of opts.assets) {
    const resolved = resolve(assetPath);
    const sha256 = computeFileSha256(resolved);
    allEntries.push({ name: basename(resolved), sha256 });
  }

  const validEntries = validateEntries(opts.platform, allEntries);

  if (opts.file) {
    let currentBody = '';
    try {
      currentBody = readFileSync(opts.file, 'utf8');
    } catch (err) {
      if (err?.code !== 'ENOENT') {
        throw err;
      }
    }
    const nextBody = spliceChecksumBlock(currentBody, opts.platform, validEntries, {
      initMarkers: opts.initMarkers,
    });
    writeFileSync(opts.file, nextBody, 'utf8');
    console.log(
      `[${opts.platform}] Updated SHA-256 checksums in '${opts.file}' (${validEntries.length} entry/entries).`
    );
    return;
  }

  await updateReleaseChecksums({
    repo: opts.repo,
    tag: opts.tag,
    platform: opts.platform,
    entries: validEntries,
    initMarkers: opts.initMarkers,
    maxAttempts: opts.maxAttempts,
    retryDelayMs: opts.retryDelayMs,
  });
}

const isEntrypoint = (() => {
  if (!process.argv[1]) {
    return false;
  }
  try {
    return import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href;
  } catch {
    return import.meta.url === pathToFileURL(resolve(process.argv[1])).href;
  }
})();

if (isEntrypoint) {
  main().catch((err) => {
    console.error(`ERROR: ${err.message}`);
    process.exit(1);
  });
}
