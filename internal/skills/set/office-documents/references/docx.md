# Word documents

Build with `scripts/docx_builder.py` (python-docx underneath). Its module docstring is the full
example; the calls in order of a typical document:

| call | what it makes |
|---|---|
| `Report(preset="academic-ru", author="...", title="...")` | A4, margins, fonts, styles; `preset="plain"` for an ordinary report (Arial 11, no indent); any preset key can be overridden: `Report(margins_mm=(20, 10, 20, 30), size=12)` |
| `title_page(top, title, right, bottom)` | a title page without a page number |
| `contents()` | СОДЕРЖАНИЕ as a real TOC field; entries and page numbers are written at `save` |
| `heading(text, level=1..3, structural=False)` | real Heading 1-3 styles; numbering `1`, `1.1` added; `structural=True` for ВВЕДЕНИЕ, ЗАКЛЮЧЕНИЕ (centred, capitals, unnumbered); a level-1 heading opens a new page in the academic preset |
| `paragraph(text, align=, indent=, bold=, size=)` | body text with `**bold**`, `*italic*` and the placeholders below |
| `bullets(items)`, `numbered(items, style="1)")` | lists; the marker is text, so it never restarts wrongly |
| `table(rows, header, caption=, label=, widths_cm=, align=, decimals=)` | `Таблица N — caption` above, borders, header row repeated on each page, rows never split; numbers formatted with a decimal comma |
| `figure(png, caption, label=, width_cm=)` | the picture centred, `Рисунок N — caption` below |
| `formula([...], label=)` | Office Math, centred, `(N)` at the right margin; pieces `frac`, `sup`, `sub`, `sqrt`, `nsum`; `"CF_t"` is a subscript |
| `{note:text}` inside any text | a real footnote |
| `source(key, text)` + `{cite:key}` / `{cite:a,b}` / `{cite:key\|с. 45}` | `[1]`, `[1, 2]`, `[1, с. 45]`, numbered by first citation |
| `bibliography()` | the numbered list of sources (cited order, or `order="alphabetical"`) |
| `appendix("А", "title")` | ПРИЛОЖЕНИЕ А on a new page |
| `orientation(report, landscape=True)` | a landscape section for a wide table, and back |
| `save(path, pdf=True)` | resolves numbers, fills the contents, splits tables that run over a page under `Продолжение таблицы N`, writes the PDF; prints a page map and warnings |

`{fig:label}`, `{tab:label}`, `{eq:label}` in any text become that object's number, so the text can
mention a figure before it appears. A placeholder naming nothing stops `save` with the list of them.

## A build that survives the output limit

```
work/
  docx_builder.py office_common.py charts.py ...   (copied from the skill)
  data.py              numbers, one place; the xlsx and the charts read it too
  text/01-intro.py     TEXT = [("h1s", "Введение"), ("p", "..."), ...]  — 15 KB at most each
  text/02-theory.py
  build.py             reads text/*.py in order, draws charts, calls the builder
```

A tiny interpreter in `build.py` keeps the text files plain:

```python
import importlib, pathlib
for module in sorted(pathlib.Path("text").glob("*.py")):
    for kind, *args in importlib.import_module(f"text.{module.stem}").TEXT:
        {"h1": lambda t: doc.heading(t), "h1s": lambda t: doc.heading(t, structural=True),
         "h2": lambda t: doc.heading(t, level=2), "p": doc.paragraph, "ul": doc.bullets,
         "table": lambda spec: doc.table(**spec), "fig": lambda spec: doc.figure(**spec),
         "eq": lambda spec: doc.formula(**spec)}[kind](*args)
```

(`text/__init__.py` may be empty.) Write one text file per call; read the page map after each build.

## Things python-docx does not tell you

- The template's heading styles take their font from the theme (`asciiTheme`), which beats a plain
  `font.name`: headings come out blue Calibri in Word while LibreOffice shows them right. The builder
  rewrites all four font slots; do the same for any style you add by hand.
- A table's column widths live in two places (the grid and each cell); setting only the cells is
  ignored by LibreOffice. The builder sets both. A header word wider than its column breaks mid-word
  ("Обязательст-ва"); the builder warns — widen the column or abbreviate.
- Word's own list numbering restarts differently in Word and LibreOffice; numbers written as text do not.
- Fields (the contents, page numbers) are computed by the program that opens the file. The builder
  writes the contents with their page numbers already in place, measured in LibreOffice. Word may move
  a page break by a line; leave a page of margin under any limit and tell the person that pressing
  F9 in Word (or "Update table") refreshes the contents.
- The properties of python-docx's template say `python-docx` wrote the file in 2013; the builder
  sets author, title and today's dates. Pass `author=` only with a name the person gave.
- Never edit a generated `.docx` by hand or by unzipping it: change the source and rebuild.
- Editing someone else's `.docx` (a template from the department): open it with `Document(path)`, keep
  its styles, add content through `doc.add_paragraph(text, style="...")` using the style names it
  already has (`[s.name for s in doc.styles]`), and render it to check the result looks like theirs.

## What is not here

Tracked changes and comments, text boxes, multiple columns, equations beyond fractions, powers,
indices, roots and sums (draw such a formula with matplotlib mathtext into a PNG and `picture` it),
cross-references Word itself updates (the numbers are written as text).
