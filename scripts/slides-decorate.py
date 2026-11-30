#!/usr/bin/env python3
"""Dress the slide deck's diagrams in the look of the landing page's picture.

The diagrams in docs/guide/slides/diagrams/ are drawn by svggod, whose themes
set colours, one font and line widths and nothing else. This script adds the
rest of the visual language of docs/guide/memors-idea.svg to the copies in the
built site: white panels with soft outlines and serif headings for groups, wash
cards inside panels, a green-outlined box for the thing a slide is about, tool
and command names in green monospace, clay notes, and the same dark colours.

It only adds a stylesheet and a few class names; no box moves. It runs on the
BUILT pictures (make docs passes site/slides/diagrams), so the checked-in files
stay exactly what svggod wrote and `svggod docs --check` keeps working.

Usage: slides-decorate.py DIR [DIR...]     (rewrites DIR/*.svg in place; safe to run twice)
"""
import glob
import os
import re
import sys
import xml.etree.ElementTree as ET

SVG = "http://www.w3.org/2000/svg"
ET.register_namespace("", SVG)

TOOLS = {"ingest", "search", "read", "remember", "forget", "promote", "explore",
         "compact", "submit", "status", "supersedes", "redact", "explain"}
CODE = re.compile(r"memors-mcp|memo://|--\w|\w_\w|\.db\b|^serve\b|\$[A-Z_]+|~/")

SERIF = '"Source Serif 4",Georgia,"Times New Roman",serif'
MONO = '"JetBrains Mono",ui-monospace,"SF Mono",Menlo,Consolas,monospace'

# Selectors lean on what svggod writes: <g id="group-…|node-…|edge-…|note-…">
# and its colour classes (f-nf node fill, f-af accent fill, f-at accent text,
# f-tx text, f-mu muted text, s-ns node stroke, s-mu muted stroke, s-ed edge).
LIGHT = {
    "bg": "#faf8f4", "panel": "#ffffff", "card": "#f3f0ea", "line": "#cfc9bd",
    "ink": "#171a1f", "ink2": "#4a4f57", "green": "#1f5c4f", "greenink": "#184a3f",
    "hero": "#eef5f2", "clay": "#a85a2c", "clayink": "#7d401c", "claywash": "#fbf1ea",
    "onbadge": "#ffffff",
}
DARK = {
    "bg": "#0f1214", "panel": "#161a1d", "card": "#1f2529", "line": "#3a4245",
    "ink": "#eceeec", "ink2": "#b4bab7", "green": "#78c4ae", "greenink": "#a3dccb",
    "hero": "#142420", "clay": "#e8a77f", "clayink": "#e8a77f", "claywash": "#2a1c14",
    "onbadge": "#0f1214",
}

RULES = """
.f-bg{{fill:{bg}}}
g[id^="group-"]>rect{{fill:{panel};stroke:{line}}}
g[id^="group-"]>text{{fill:{ink}}}
g[id^="node-"] .f-nf{{fill:{panel}}}
g[id^="node-"].mi-in .f-nf{{fill:{card}}}
g[id^="node-"] .s-ns{{stroke:{line}}}
g[id^="node-"] .s-mu{{stroke:{line}}}
g[id^="node-"] text.f-tx{{fill:{ink}}}
g[id^="node-"] text.mi-small{{fill:{ink2}}}
g[id^="node-"].mi-hero .f-af{{fill:{hero}}}
g[id^="node-"].mi-hero .s-ns{{stroke:{green}}}
g[id^="node-"] text.f-at{{fill:{greenink}}}
g[id^="node-"] circle.f-ns{{fill:{green}}}
g[id^="node-"] circle.f-bg{{fill:{bg};stroke:{green}}}
circle.f-af,g[id^="node-"].mi-hero circle.f-af{{fill:{green}}}
circle.f-af+text.f-at{{fill:{onbadge}}}
g[id^="edge-"] text{{fill:{ink2}}}
g[id^="edge-"] text.mi-code{{fill:{green}}}
g[id^="note-"]>rect{{fill:{claywash};stroke:{clay}}}
g[id^="note-"]>line{{stroke:{clay}}}
g[id^="note-"]>text{{fill:{clayink}}}
g[id^="steps"] text.f-tx{{fill:{ink2}}}
"""

SHAPE = f"""
g[id^="group-"]>rect{{stroke-width:1.2}}
g[id^="group-"]>text{{font-family:{SERIF};font-weight:600;font-size:15.5px;letter-spacing:-.01em}}
g[id^="group-"]>text.mi-tight{{font-family:inherit;font-size:13px;letter-spacing:0}}
g[id^="node-"] .s-ns{{stroke-width:1.2}}
g[id^="node-"].mi-hero .s-ns{{stroke-width:1.6}}
g[id^="node-"] text[font-size="16"]{{font-weight:600}}
g[id^="node-"] text.mi-code{{font-family:{MONO};font-size:14px;font-weight:500}}
g[id^="edge-"] text.mi-code{{font-family:{MONO};font-size:12.5px;font-weight:600}}
circle.f-af+text.f-at{{font-weight:600}}
"""

STYLE = (SHAPE + RULES.format(**LIGHT)
         + "@media (prefers-color-scheme:dark){" + RULES.format(**DARK) + "}")


def q(tag):
    return "{%s}%s" % (SVG, tag)


def label(text_el):
    parts = [text_el.text or ""] + [t.text or "" for t in text_el.iter(q("tspan"))]
    return " ".join(p.strip() for p in parts if p.strip())


def is_code(s):
    if CODE.search(s):
        return True
    words = [w for w in re.split(r"[,\s]+", s) if w]
    return bool(words) and all(w in TOOLS for w in words)


def add_class(el, name):
    have = el.get("class", "").split()
    if name not in have:
        el.set("class", " ".join(have + [name]))


def centre(g):
    """Rough centre of a node: the mean of the numbers its first shape gives."""
    for el in g:
        t = el.tag.split("}")[1]
        if t == "rect":
            return (float(el.get("x")) + float(el.get("width")) / 2,
                    float(el.get("y")) + float(el.get("height")) / 2)
        if t == "circle":
            return float(el.get("cx")), float(el.get("cy"))
        if t in ("path", "polygon"):
            nums = [float(n) for n in re.findall(r"-?\d+(?:\.\d+)?", el.get("d") or el.get("points") or "")]
            if t == "path":  # drop arc radii and flags: keep it rough but inside the shape
                first = re.match(r"M\s*(-?[\d.]+)[ ,]+(-?[\d.]+)", el.get("d"))
                xs = [float(first.group(1))] if first else nums[0::2]
                ys = [float(first.group(2))] if first else nums[1::2]
                last = re.findall(r"L\s*(-?[\d.]+)[ ,]+(-?[\d.]+)", el.get("d"))
                xs += [float(a) for a, _ in last]
                ys += [float(b) for _, b in last]
            else:
                xs, ys = nums[0::2], nums[1::2]
            if xs and ys:
                return (min(xs) + max(xs)) / 2, (min(ys) + max(ys)) / 2
    return None


def decorate(path):
    tree = ET.parse(path)
    root = tree.getroot()
    if root.get("data-memors-decorated"):
        return False
    frames = []
    for g in root.findall(q("g")):
        if g.get("id", "").startswith("group-"):
            r = g.find(q("rect"))
            if r is not None:
                frames.append(tuple(float(r.get(k)) for k in ("x", "y", "width", "height")))
                r.set("rx", "12")
                # svggod sized the frame for its own 13px label. A serif heading
                # is wider (about 9 units a letter), so a long one keeps the
                # sans face rather than run past the frame.
                for t in g.findall(q("text")):
                    if 9.0 * len(label(t)) > frames[-1][2] - 24:
                        add_class(t, "mi-tight")
    for g in root.findall(q("g")):
        gid = g.get("id", "")
        if gid.startswith("node-"):
            c = centre(g)
            if c and any(x <= c[0] <= x + w and y <= c[1] <= y + h for x, y, w, h in frames):
                add_class(g, "mi-in")
            if any("f-af" in (e.get("class") or "") and e.tag != q("circle") for e in g.iter()):
                add_class(g, "mi-hero")
            for t in g.findall(q("text")):
                if t.get("font-size") != "16":
                    add_class(t, "mi-small")
                elif is_code(label(t)):
                    add_class(t, "mi-code")
        elif gid.startswith("edge-"):
            for t in g.findall(q("text")):
                if is_code(label(t)):
                    add_class(t, "mi-code")
    for r in root.findall(q("rect")):
        if "f-bg" in (r.get("class") or ""):
            r.set("rx", "14")
    style = ET.Element(q("style"))
    style.text = STYLE
    # After svggod's own <style>, so these rules win in both colour schemes.
    kids = list(root)
    at = max((i for i, k in enumerate(kids) if k.tag == q("style")), default=-1) + 1
    root.insert(at, style)
    root.set("data-memors-decorated", "1")
    tree.write(path, encoding="unicode", xml_declaration=False)
    return True


def main(dirs):
    if not dirs:
        sys.exit(__doc__)
    n = 0
    for d in dirs:
        files = sorted(glob.glob(os.path.join(d, "*.svg")))
        if not files:
            sys.exit("slides-decorate: no SVG files in %s" % d)
        for f in files:
            n += decorate(f)
    print("slides-decorate: %d diagram(s) restyled" % n)


if __name__ == "__main__":
    main(sys.argv[1:])
