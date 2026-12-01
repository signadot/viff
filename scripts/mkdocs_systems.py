"""Render the systems facts from docs/_data/systems.json — the file generated from
pkg/systems/documents/*.tony (the same documents viff serves at `mirror.systems.<name>`).

Two readers, one source:

* every page is given `systems` and `system_counts` as Jinja globals, so a template
  (the landing, docs/overrides/home.html) iterates them instead of hand-listing anything;
* a page that contains the marker `<!-- gen:systems-table -->` has it replaced with a
  generated System | Verbs table (docs/systems/README.md uses this).

So the systems/verbs the docs and the landing show cannot drift from what viff honours:
change a verb in the code, run `make generate`, and both update. `make check-generate`
fails CI if docs/_data/systems.json is stale.
"""

import json
import os

_MARKER = "<!-- gen:systems-table -->"
_cache = {}


def _data(config):
    path = os.path.join(config["docs_dir"], "_data", "systems.json")
    mtime = os.path.getmtime(path)
    if _cache.get("path") != path or _cache.get("mtime") != mtime:
        with open(path, encoding="utf-8") as f:
            _cache.update(path=path, mtime=mtime, data=json.load(f))
    return _cache["data"]


# Systems with no page of their own are documented on inside.md. This maps the
# rendering target only; it carries no facts (names and verbs come from the source).
_PAGE_ALIAS = {
    "agent": "inside.md",
    "commands": "inside.md",
    "files": "inside.md",
    "network": "inside.md#the-network",
}


def _link(name, sys_dir):
    if os.path.exists(os.path.join(sys_dir, f"{name}.md")):
        return f"[`{name}`]({name}.md)"
    if name in _PAGE_ALIAS:
        return f"[`{name}`]({_PAGE_ALIAS[name]})"
    return f"`{name}`"


def _table(data, docs_dir):
    sys_dir = os.path.join(docs_dir, "systems")
    rows = ["| System | Verbs |", "|---|---|"]
    for s in data["systems"]:
        verbs = ", ".join(f"`{v['name']}`" for v in s["verbs"]) or "—"
        rows.append(f"| {_link(s['name'], sys_dir)} | {verbs} |")
    return "\n".join(rows)


def on_env(env, config, files, **kwargs):
    data = _data(config)
    env.globals["systems"] = data["systems"]
    env.globals["system_counts"] = data["counts"]
    return env


def on_page_markdown(markdown, page, config, files, **kwargs):
    if _MARKER in markdown:
        markdown = markdown.replace(_MARKER, _table(_data(config), config["docs_dir"]))
    return markdown
