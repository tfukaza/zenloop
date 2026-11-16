from pathlib import Path
from html.parser import HTMLParser
from urllib.parse import urlsplit,unquote
root=Path(__file__).resolve().parents[1]/'dist';errors=[]
class Check(HTMLParser):
 def handle_starttag(self,tag,attrs):
  for k,v in attrs:
   if k=='href' and v and v.startswith('/') and not v.startswith('//'):
    p=root/unquote(urlsplit(v).path).lstrip('/')
    if not p.exists() and not (p/'index.html').exists(): errors.append((str(current),v))
for current in root.rglob('*.html'):Check().feed(current.read_text())
print('Missing internal routes:',errors)
assert not errors
print('Checked',len(list(root.rglob('*.html'))),'pages')
