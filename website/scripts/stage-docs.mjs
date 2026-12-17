#!/usr/bin/env node
/**
 * Stage repository documentation (`docs/` and `SECURITY.md`) and static assets
 * (`install.sh`, `install.ps1`, `assets/`) into the Astro Starlight source tree.
 *
 * Keeps `docs/` as the canonical Markdown source readable on GitHub while giving
 * Starlight proper frontmatter, exact GitHub edit URLs, native asides, and
 * validated internal links.
 */
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const websiteDir = path.resolve(__dirname, '..');
const repoRoot = path.resolve(websiteDir, '..');
const srcDocsDir = path.join(repoRoot, 'docs');
const stagedDocsDir = path.join(websiteDir, 'src', 'content', 'docs', 'docs');
const publicDir = path.join(websiteDir, 'public');

const REPO_BLOB_BASE = 'https://github.com/nitpick-oss/nitpick/blob/main/';
const SITE_BASE = '/nitpick';

// Large generated / archival pages get a shallow right-hand TOC so the outline stays scannable.
const SHALLOW_TOC_FILES = new Set([
  'configuration-reference.md',
  'findings.md',
]);

function walkMarkdown(dir, base = dir) {
  const out = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      out.push(...walkMarkdown(full, base));
    } else if (entry.isFile() && entry.name.endsWith('.md')) {
      out.push(path.relative(base, full).replaceAll(path.sep, '/'));
    }
  }
  return out.sort();
}

function yamlEscape(str) {
  return JSON.stringify(str);
}

function cleanInlineMarkdown(text) {
  return text
    .replace(/`([^`]+)`/g, '$1')
    .replace(/\[([^\]]+)\]\([^)]+\)/g, '$1')
    .replace(/\*\*([^*]+)\*\*/g, '$1')
    .replace(/\*([^*]+)\*/g, '$1')
    .replace(/_([^_]+)_/g, '$1')
    .replace(/\s+/g, ' ')
    .trim();
}

function extractTitleAndStripH1(content, fallbackTitle) {
  const lines = content.split('\n');
  let title = fallbackTitle;
  let stripped = false;
  const out = [];
  let inFence = false;

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (/^```/.test(line.trim())) {
      inFence = !inFence;
    }
    if (!inFence && !stripped && /^#\s+(.+)$/.test(line)) {
      title = cleanInlineMarkdown(line.replace(/^#\s+/, ''));
      stripped = true;
      // Drop a single blank line directly following the H1.
      if (i + 1 < lines.length && lines[i + 1].trim() === '') {
        i++;
      }
      continue;
    }
    out.push(line);
  }
  return { title, body: out.join('\n') };
}

function extractDescription(body) {
  const lines = body.split('\n');
  let inFence = false;
  let inAdmonition = false;
  const paragraph = [];

  for (const raw of lines) {
    const line = raw.trim();
    if (/^```/.test(line)) {
      inFence = !inFence;
      continue;
    }
    if (inFence) continue;
    if (/^:::[a-z]+/.test(line)) {
      inAdmonition = true;
      continue;
    }
    if (inAdmonition) {
      if (line === ':::') inAdmonition = false;
      continue;
    }
    if (
      line === '' ||
      line.startsWith('#') ||
      line.startsWith('|') ||
      line.startsWith('>') ||
      line.startsWith('!!!') ||
      line.startsWith('- ') ||
      line.startsWith('* ') ||
      /^\d+\.\s/.test(line)
    ) {
      if (paragraph.length > 0) break;
      continue;
    }
    paragraph.push(line);
  }

  const desc = cleanInlineMarkdown(paragraph.join(' '));
  if (!desc) return '';
  if (desc.length <= 160) return desc;
  const clipped = desc.slice(0, 157);
  const lastSpace = clipped.lastIndexOf(' ');
  return (lastSpace > 80 ? clipped.slice(0, lastSpace) : clipped) + '...';
}

/**
 * Convert MkDocs admonitions (`!!! note "Title"` + 4-space indented body)
 * into Starlight `:::note[Title]` blocks.
 */
function convertAdmonitions(content) {
  const lines = content.split('\n');
  const out = [];
  let inFence = false;

  const typeMap = {
    note: 'note',
    info: 'note',
    tip: 'tip',
    hint: 'tip',
    warning: 'caution',
    caution: 'caution',
    danger: 'danger',
    important: 'caution',
  };

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (/^```/.test(line.trim())) {
      inFence = !inFence;
      out.push(line);
      continue;
    }
    if (inFence) {
      out.push(line);
      continue;
    }

    const match = line.match(/^!!!\s+(\w+)(?:\s+"([^"]*)")?\s*$/);
    if (!match) {
      out.push(line);
      continue;
    }

    const kind = typeMap[match[1].toLowerCase()] || 'note';
    const heading = match[2] ? `[${match[2]}]` : '';
    out.push(`:::${kind}${heading}`);

    i++;
    while (i < lines.length) {
      const next = lines[i];
      if (next.startsWith('    ')) {
        out.push(next.slice(4));
        i++;
      } else if (next.startsWith('\t')) {
        out.push(next.slice(1));
        i++;
      } else if (next.trim() === '') {
        // Peek ahead: keep blank line inside aside if the following line is indented.
        if (i + 1 < lines.length && (lines[i + 1].startsWith('    ') || lines[i + 1].startsWith('\t'))) {
          out.push('');
          i++;
        } else {
          break;
        }
      } else {
        break;
      }
    }
    out.push(':::');
    i--; // Re-evaluate the line that ended the admonition.
  }

  return out.join('\n');
}

/**
 * Rewrite relative markdown links outside code fences to Starlight URLs or GitHub blob URLs,
 * and collect internal doc targets for link verification.
 */
function rewriteLinks(content, relDocPath, knownDocs, brokenLinks) {
  const lines = content.split('\n');
  const out = [];
  let inFence = false;
  const docDir = path.posix.dirname(relDocPath);

  const linkRegex = /(!?\[[^\]]*\]\()([^)\s]+)(\))/g;

  for (let idx = 0; idx < lines.length; idx++) {
    const line = lines[idx];
    if (/^```/.test(line.trim())) {
      inFence = !inFence;
      out.push(line);
      continue;
    }
    if (inFence) {
      out.push(line);
      continue;
    }

    const rewritten = line.replace(linkRegex, (full, prefix, rawTarget, suffix) => {
      if (
        prefix.startsWith('!') ||
        rawTarget.startsWith('http://') ||
        rawTarget.startsWith('https://') ||
        rawTarget.startsWith('mailto:') ||
        rawTarget.startsWith('#') ||
        rawTarget.startsWith('/')
      ) {
        return full;
      }

      // Repo-internal paths outside docs/ -> GitHub blob links.
      const repoMatch = rawTarget.match(/^(?:\.\.\/)+(internal|cmd|action|notes|\.github|scripts|deploy|ui)\/(.+)$/);
      if (repoMatch) {
        return `${prefix}${REPO_BLOB_BASE}${repoMatch[1]}/${repoMatch[2]}${suffix}`;
      }

      const [targetPath, hash] = rawTarget.split('#');
      if (!targetPath.endsWith('.md')) {
        return full;
      }

      const resolved = path.posix.normalize(
        docDir === '.' ? targetPath : path.posix.join(docDir, targetPath),
      );

      if (!knownDocs.has(resolved)) {
        brokenLinks.push(`${relDocPath}:${idx + 1}: broken link to ${rawTarget} (resolved: ${resolved})`);
        return full;
      }

      const slug = resolved.replace(/\.md$/, '');
      const url = `${SITE_BASE}/docs/${slug}/${hash ? `#${hash}` : ''}`;
      return `${prefix}${url}${suffix}`;
    });

    out.push(rewritten);
  }

  return out.join('\n');
}

function copyFilteredAssets(srcDir, dstDir) {
  const skipTopLevel = new Set([
    'logo-candidates',
    'logo.jpg',
    'extra.css',
    'navigation.js',
    'fonts',
  ]);
  fs.mkdirSync(dstDir, { recursive: true });
  for (const entry of fs.readdirSync(srcDir, { withFileTypes: true })) {
    if (skipTopLevel.has(entry.name)) continue;
    const src = path.join(srcDir, entry.name);
    const dst = path.join(dstDir, entry.name);
    if (entry.isDirectory()) {
      fs.cpSync(src, dst, { recursive: true });
    } else if (entry.isFile()) {
      fs.copyFileSync(src, dst);
    }
  }
}

function stage() {
  fs.rmSync(stagedDocsDir, { recursive: true, force: true });
  fs.mkdirSync(stagedDocsDir, { recursive: true });

  const docFiles = walkMarkdown(srcDocsDir);
  const knownDocs = new Set([...docFiles, 'security.md']);
  const brokenLinks = [];

  const entries = [
    ...docFiles.map((rel) => ({
      rel,
      repoPath: `docs/${rel}`,
      raw: fs.readFileSync(path.join(srcDocsDir, rel), 'utf8'),
    })),
    {
      rel: 'security.md',
      repoPath: 'SECURITY.md',
      raw: fs.readFileSync(path.join(repoRoot, 'SECURITY.md'), 'utf8').replaceAll('](docs/', ']('),
    },
  ];

  for (const item of entries) {
    const fallbackTitle = path.posix
      .basename(item.rel, '.md')
      .replace(/[-_]/g, ' ')
      .replace(/\b\w/g, (c) => c.toUpperCase());

    const { title, body: withoutH1 } = extractTitleAndStripH1(item.raw, fallbackTitle);
    const withAsides = convertAdmonitions(withoutH1);
    const withLinks = rewriteLinks(withAsides, item.rel, knownDocs, brokenLinks);
    const description = extractDescription(withLinks);

    const fmLines = [
      '---',
      `title: ${yamlEscape(title)}`,
    ];
    if (description) {
      fmLines.push(`description: ${yamlEscape(description)}`);
    }
    fmLines.push(`editUrl: ${yamlEscape(REPO_BLOB_BASE + item.repoPath)}`);
    if (SHALLOW_TOC_FILES.has(item.rel)) {
      fmLines.push('tableOfContents:');
      fmLines.push('  minHeadingLevel: 2');
      fmLines.push('  maxHeadingLevel: 2');
    }
    fmLines.push('---', '');

    const outPath = path.join(stagedDocsDir, item.rel);
    fs.mkdirSync(path.dirname(outPath), { recursive: true });
    fs.writeFileSync(outPath, fmLines.join('\n') + withLinks, 'utf8');
  }

  if (brokenLinks.length > 0) {
    console.error('stage-docs: broken internal documentation links found:');
    for (const err of brokenLinks) console.error('  ' + err);
    process.exit(1);
  }

  // Stage static files into website/public so Astro copies them to ../public.
  fs.rmSync(publicDir, { recursive: true, force: true });
  fs.mkdirSync(publicDir, { recursive: true });
  fs.copyFileSync(path.join(websiteDir, 'install.sh'), path.join(publicDir, 'install.sh'));
  fs.copyFileSync(path.join(websiteDir, 'install.ps1'), path.join(publicDir, 'install.ps1'));
  copyFilteredAssets(path.join(websiteDir, 'assets'), path.join(publicDir, 'assets'));

  // Ship SIL OFL 1.1 license texts beside the bundled Fontsource variable fonts.
  const fontsLicenseDir = path.join(publicDir, 'assets', 'fonts');
  fs.mkdirSync(fontsLicenseDir, { recursive: true });
  fs.copyFileSync(
    path.join(websiteDir, 'node_modules', '@fontsource-variable', 'geist', 'LICENSE'),
    path.join(fontsLicenseDir, 'Geist-OFL.txt'),
  );
  fs.copyFileSync(
    path.join(websiteDir, 'node_modules', '@fontsource-variable', 'geist-mono', 'LICENSE'),
    path.join(fontsLicenseDir, 'GeistMono-OFL.txt'),
  );

  console.log(`stage-docs: staged ${entries.length} docs and static assets cleanly.`);
}

stage();
