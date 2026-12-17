#!/usr/bin/env python3
"""Verify the built documentation site in public/.

Checks:
1. Every built page carries an Edit page link pointing to an existing repository file.
2. Required published static assets (install.sh, install.ps1, review SVG badges,
   favicon, OpenGraph social image) exist in public/.
3. Every internal /nitpick/ link and #fragment across built HTML resolves to a
   real page and heading id.
"""
import re
import sys
from pathlib import Path
from urllib.parse import unquote

root = Path(__file__).resolve().parent.parent
site = root / 'public'

# Starlight's Edit page footer link, e.g.
# <a href="https://github.com/nitpick-oss/nitpick/blob/main/docs/ci.md" ...>...Edit page</a>
# Negative lookahead forbids crossing a closing </a> so an earlier prose link
# cannot swallow intervening markup up to the footer link.
edit_link = re.compile(
    r'<a\s+href="(https://github\.com/nitpick-oss/nitpick/blob/main/([^"#?]*))"[^>]*>(?:(?!</a>).)*?Edit page</a>',
    re.S,
)
href_re = re.compile(r'href="(/nitpick/[^"]*)"')
id_re = re.compile(r'\bid="([^"]+)"')

required_assets = [
    'install.sh',
    'install.ps1',
    'assets/favicon.svg',
    'assets/social.png',
    'assets/review/v1/banner.svg',
    'assets/fonts/Geist-OFL.txt',
    'assets/fonts/GeistMono-OFL.txt',
]

errors = []
for rel in required_assets:
    if not (site / rel).is_file():
        errors.append(f'missing required published asset: public/{rel}')

pages = sorted(site.rglob('index.html'))
if not pages:
    sys.exit('no built pages found under public/')

page_ids = {}
page_html = {}
for page in pages:
    html = page.read_text(encoding='utf-8')
    rel_dir = page.parent.relative_to(site).as_posix()
    route = '/nitpick/' if rel_dir == '.' else f'/nitpick/{rel_dir}/'
    page_html[route] = (page, html)
    page_ids[route] = set(id_re.findall(html))

checked = 0
for route, (page, html) in page_html.items():
    matches = list(edit_link.finditer(html))
    if not matches:
        errors.append(f'{page.relative_to(root)}: missing Edit page link')
    for match in matches:
        checked += 1
        target = match.group(2)
        if not (root / target).is_file():
            errors.append(
                f'{page.relative_to(root)}: Edit page -> {target} (not in the repository)'
            )

    for href in href_re.findall(html):
        path_part, _, frag = href.partition('#')
        path_part = unquote(path_part)
        # Skip static assets (scripts, CSS, images, pagefind)
        if not path_part.endswith('/'):
            asset_rel = path_part.removeprefix('/nitpick/')
            if not (site / asset_rel).exists():
                errors.append(f'{page.relative_to(root)}: broken asset link {href}')
            continue
        if path_part not in page_ids:
            errors.append(f'{page.relative_to(root)}: broken internal page link {href}')
            continue
        if frag and unquote(frag) not in page_ids[path_part]:
            errors.append(
                f'{page.relative_to(root)}: broken anchor {href} (id "{frag}" not found)'
            )

if not checked:
    errors.append('no Edit page links found; Starlight editLink configuration changed')
elif checked < len(pages):
    errors.append(
        f'{checked} Edit page links over {len(pages)} pages; every built page should carry one'
    )

if errors:
    sys.exit('\n'.join(errors))

print(
    f'Site verified: {checked} Edit page links, {len(required_assets)} static assets, '
    f'and all internal links/anchors resolve across {len(pages)} pages'
)
