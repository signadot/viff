import sys
from pygments import highlight
from pygments.lexers import get_lexer_by_name
from pygments.formatters import HtmlFormatter
from pygments.util import ClassNotFound

lang = sys.argv[1] if len(sys.argv) > 1 else "text"
code = sys.stdin.read()
try:
    lexer = get_lexer_by_name(lang)
except ClassNotFound:
    lexer = get_lexer_by_name("text")
# anchor_linenums off, css_class matches mkdocs config (codehilite)
fmt = HtmlFormatter(cssclass="codehilite", nowrap=False)
sys.stdout.write(highlight(code, lexer, fmt))
