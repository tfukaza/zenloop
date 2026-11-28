import json
from html.parser import HTMLParser
from pathlib import Path
from urllib.parse import unquote, urljoin, urlsplit


class Page(HTMLParser):
    def __init__(self, path):
        super().__init__()
        self.links = []
        self.anchors = set()
        self.has_code_block = False
        self.feed(path.read_text())

    def handle_starttag(self, tag, attrs):
        attributes = dict(attrs)
        if tag == "pre":
            self.has_code_block = True
        if attributes.get("id"):
            self.anchors.add(attributes["id"])
        if tag == "a" and attributes.get("href"):
            self.links.append(attributes["href"])


def routes(items):
    for item in items:
        if "children" in item:
            yield from routes(item["children"])
        else:
            yield item["slug"]
            yield from item.get("aliases", [])


website = Path(__file__).resolve().parents[1]
root = website / "dist"
pages = {path: Page(path) for path in sorted(root.rglob("*.html"))}
if not pages:
    raise SystemExit("No built pages found. Run npm run build first.")

errors = []
catalog = json.loads((website.parent / "docs" / "navigation.json").read_text())
for section in catalog["sections"].values():
    architecture = next((item for item in section["items"] if item.get("label") == "Architecture"), None)
    if architecture is None:
        errors.append(f'{section["title"]} (missing Architecture folder)')
        continue
    for slug in routes(architecture["children"]):
        path = root / "docs" / slug / "index.html"
        if path not in pages:
            errors.append(f"/docs/{slug}/ (missing architecture page)")
        elif pages[path].has_code_block:
            errors.append(f"/docs/{slug}/ (Architecture contains a code block)")

for path, page in pages.items():
    url = "/" + path.relative_to(root).as_posix().removesuffix("index.html")
    for link in page.links:
        target = urlsplit(urljoin(url, link))
        if target.scheme or target.netloc:
            continue
        destination = root / unquote(target.path).lstrip("/")
        if destination.is_dir():
            destination /= "index.html"
        if not destination.is_file():
            errors.append(f"{url} → {link} (missing target)")
        elif destination in pages and target.fragment:
            if unquote(target.fragment) not in pages[destination].anchors:
                errors.append(f"{url} → {link} (missing anchor)")

if errors:
    raise SystemExit("\n".join(errors))
print(f"Checked links across {len(pages)} pages and verified architecture has no code blocks")
