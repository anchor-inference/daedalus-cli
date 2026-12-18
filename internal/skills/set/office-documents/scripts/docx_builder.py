"""Build a Word document from Python calls, with a preset for Russian academic formatting.

Copy this file and ``office_common.py`` next to the script that builds the document, then::

    from docx_builder import Report

    doc = Report(preset="academic-ru")          # or "plain"
    doc.title_page(top=["Министерство ..."], title=["КУРСОВАЯ РАБОТА", "по дисциплине ..."],
                   right=["Выполнил: ...", "Проверил: ..."], bottom="Москва 2026")
    doc.contents()                              # СОДЕРЖАНИЕ, a real TOC field
    doc.heading("ВВЕДЕНИЕ", structural=True)
    doc.paragraph("Текст со ссылкой на источник {cite:gost} и на рисунок {fig:growth}.")
    doc.heading("Анализ рынка")                 # "1 Анализ рынка", a new page
    doc.heading("Методика", level=2)            # "1.1 Методика"
    doc.table([["2024", 1.5]], header=["Год", "Рост, %"], caption="Динамика", label="dyn")
    doc.figure("growth.png", caption="Рост выручки", label="growth")
    doc.formula(["NPV = ", nsum("t=1", "n", frac("CF_t", sup("(1+r)", "t")))], label="npv")
    doc.source("gost", "ГОСТ 7.32-2017. Отчёт о научно-исследовательской работе ...")
    doc.bibliography()
    result = doc.save("work.docx", pdf=True)   # fills the contents' page numbers, writes work.pdf

Text given to ``paragraph`` (and to table cells and list items) may carry ``**bold**``, ``*italic*``
and placeholders resolved at ``save``: ``{fig:label}``, ``{tab:label}``, ``{eq:label}`` become the
number of that figure, table or formula; ``{cite:key}`` or ``{cite:a,b}`` or ``{cite:key|с. 45}``
becomes ``[1]``, ``[1, 2]``, ``[1, с. 45]``, sources numbered in order of first citation;
``{note:text}`` becomes a footnote at that place. A placeholder naming nothing makes ``save`` raise,
so a document never ships with ``{fig:x}`` in it.

Headings are literal text with real Heading 1-3 styles: numbering is written into the text (``1``,
``1.1``) rather than kept in Word's list numbering, which LibreOffice and Word restart differently,
and the contents and the navigation pane are built from the styles.
"""

from __future__ import annotations

import copy
import re
import tempfile
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

import office_common
from docx import Document
from docx.enum.section import WD_ORIENT, WD_SECTION
from docx.enum.style import WD_STYLE_TYPE
from docx.enum.table import WD_TABLE_ALIGNMENT
from docx.enum.text import WD_ALIGN_PARAGRAPH, WD_BREAK, WD_TAB_ALIGNMENT, WD_TAB_LEADER
from docx.opc.constants import CONTENT_TYPE, RELATIONSHIP_TYPE
from docx.opc.packuri import PackURI
from docx.opc.part import XmlPart
from docx.oxml import OxmlElement, parse_xml
from docx.oxml.ns import nsdecls, qn
from docx.shared import Cm, Pt, RGBColor
from docx.text.paragraph import Paragraph

PRESETS: dict[str, dict[str, Any]] = {
    # The usual requirements of a Russian university (after GOST 7.32-2017 and GOST R 7.0.100-2018
    # for the sources). Departments differ in margins, heading case and caption size: read the
    # methodological guide when the person has one and override what it says.
    "academic-ru": {
        "font": "Times New Roman", "size": 14, "line_spacing": 1.5, "first_line_indent_cm": 1.25,
        "justify": True, "margins_mm": (20, 15, 20, 30),  # top, right, bottom, left
        "heading_sizes": (14, 14, 14), "heading_page_break": True, "numbered_headings": True,
        "caption_size": 14, "table_font_size": 12, "language": "ru-RU",
        "figure_word": "Рисунок", "table_word": "Таблица", "dash": " — ",
        "contents_title": "СОДЕРЖАНИЕ", "bibliography_title": "СПИСОК ИСПОЛЬЗОВАННЫХ ИСТОЧНИКОВ",
        "appendix_word": "ПРИЛОЖЕНИЕ", "decimal_comma": True, "continued_word": "Продолжение таблицы",
    },
    "plain": {
        "font": "Arial", "size": 11, "line_spacing": 1.15, "first_line_indent_cm": 0.0,
        "justify": False, "margins_mm": (20, 20, 20, 20),
        "heading_sizes": (16, 13, 12), "heading_page_break": False, "numbered_headings": False,
        "caption_size": 10, "table_font_size": 10, "language": "en-US",
        "figure_word": "Figure", "table_word": "Table", "dash": ". ",
        "contents_title": "Contents", "bibliography_title": "References",
        "appendix_word": "Appendix", "decimal_comma": False, "continued_word": "Table continued",
    },
}

A4_WIDTH_MM, A4_HEIGHT_MM = 210, 297
PLACEHOLDER = re.compile(r"\{(fig|tab|eq|cite):([^{}]+)\}")
INLINE = re.compile(r"(\*\*.+?\*\*|\*[^*\s][^*]*?\*|\{note:[^{}]+\})")
M_NS = "http://schemas.openxmlformats.org/officeDocument/2006/math"


@dataclass
class SaveResult:
    docx: Path
    pdf: Path | None = None
    pages: int | None = None
    contents_filled: bool = False
    heading_pages: list[tuple[str, int | None]] = field(default_factory=list)
    continued_tables: int = 0
    warnings: list[str] = field(default_factory=list)

    def __str__(self) -> str:
        parts = [f"docx: {self.docx}"]
        if self.pdf:
            parts.append(f"pdf: {self.pdf} ({self.pages} pages)")
        parts.append("contents: page numbers filled" if self.contents_filled else "contents: page numbers NOT filled")
        if self.continued_tables:
            parts.append(f"tables split across pages with a continuation line: {self.continued_tables}")
        if self.heading_pages:
            parts.append("page map: " + "; ".join(f"{page or '?'} {text[:40]}" for text, page in self.heading_pages))
        parts += [f"warning: {w}" for w in self.warnings]
        return "\n".join(parts)


# Formula pieces. Each returns OMML; a plain string is a run of math text, a list is a sequence.
def frac(numerator: Any, denominator: Any) -> tuple:
    return ("frac", numerator, denominator)


def sup(base: Any, exponent: Any) -> tuple:
    return ("sup", base, exponent)


def sub(base: Any, index: Any) -> tuple:
    return ("sub", base, index)


def sqrt(body: Any) -> tuple:
    return ("sqrt", body)


def nsum(lower: Any, upper: Any, body: Any, symbol: str = "∑") -> tuple:
    return ("nary", symbol, lower, upper, body)


def _omml(expr: Any) -> str:
    if expr is None:
        return ""
    if isinstance(expr, str):
        # "CF_t" is a convenience for the commonest case, a subscripted name.
        if "_" in expr and len(expr) > 2 and not expr.startswith("_"):
            base, _, index = expr.partition("_")
            return _omml(("sub", base, index))
        text = expr.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")
        return f'<m:r><m:t xml:space="preserve">{text}</m:t></m:r>'
    if isinstance(expr, list):
        return "".join(_omml(item) for item in expr)
    kind, *args = expr
    e = lambda x: f"<m:e>{_omml(x)}</m:e>"  # noqa: E731 — a local shorthand reads better than four copies
    if kind == "frac":
        return f"<m:f><m:num>{_omml(args[0])}</m:num><m:den>{_omml(args[1])}</m:den></m:f>"
    if kind in ("sup", "sub") and args[0] in ("", None):
        raise ValueError(f"{kind}() needs a base: sub('K', 'тл'), not sub('', 'тл') — an empty base is drawn as a box")
    if kind == "sup":
        return f"<m:sSup>{e(args[0])}<m:sup>{_omml(args[1])}</m:sup></m:sSup>"
    if kind == "sub":
        return f"<m:sSub>{e(args[0])}<m:sub>{_omml(args[1])}</m:sub></m:sSub>"
    if kind == "sqrt":
        return f'<m:rad><m:radPr><m:degHide m:val="1"/></m:radPr><m:deg/>{e(args[0])}</m:rad>'
    if kind == "nary":
        symbol, lower, upper, body = args
        return (f'<m:nary><m:naryPr><m:chr m:val="{symbol}"/><m:limLoc m:val="undOvr"/></m:naryPr>'
                f"<m:sub>{_omml(lower)}</m:sub><m:sup>{_omml(upper)}</m:sup>{e(body)}</m:nary>")
    raise ValueError(f"unknown formula piece {kind!r}")


class Report:
    """One document. Methods append in order; ``save`` resolves numbers and writes the file."""

    def __init__(self, preset: str = "academic-ru", **overrides: Any) -> None:
        self.p = {**PRESETS[preset], **overrides}
        self.doc = Document()
        self._tables: list[dict[str, Any]] = []
        self._build_warnings: list[str] = []
        self._counters = {"fig": 0, "tab": 0, "eq": 0}
        self._labels: dict[str, dict[str, str]] = {"fig": {}, "tab": {}, "eq": {}}
        self._headings: list[tuple[int, str]] = []
        self._numbers = [0, 0, 0]
        self._sources: dict[str, str] = {}
        self._bibliography_at: Any = None
        self._bibliography_order = "cited"
        self._contents_at: Any = None
        self._footnotes: Any = None
        self._resolved = False
        self._setup_page()
        self._setup_styles()

    # ----- setup
    @property
    def text_width_cm(self) -> float:
        top, right, bottom, left = self.p["margins_mm"]
        return (A4_WIDTH_MM - left - right) / 10

    def _setup_page(self) -> None:
        top, right, bottom, left = self.p["margins_mm"]
        section = self.doc.sections[0]
        section.page_width, section.page_height = Cm(A4_WIDTH_MM / 10), Cm(A4_HEIGHT_MM / 10)
        section.top_margin, section.right_margin = Cm(top / 10), Cm(right / 10)
        section.bottom_margin, section.left_margin = Cm(bottom / 10), Cm(left / 10)
        section.footer_distance = Cm(1.0)
        # The title page is counted but carries no number.
        section.different_first_page_header_footer = True
        footer = section.footer.paragraphs[0]
        footer.alignment = WD_ALIGN_PARAGRAPH.CENTER
        footer.paragraph_format.first_line_indent = Cm(0)
        _field(footer, "PAGE", "1")

    def _fonts(self, rpr_owner: Any, size: float | None = None, bold: bool | None = None) -> None:
        """Name the font in all four slots and drop the theme ones: the template's heading styles
        point at the theme's Calibri Light through ``asciiTheme``, which wins over a plain
        ``font.name`` and turns every heading blue-grey Calibri in Word while LibreOffice shows it right."""
        font = rpr_owner.font
        font.name = self.p["font"]
        rpr = rpr_owner.element.get_or_add_rPr()
        fonts = rpr.find(qn("w:rFonts"))
        if fonts is None:
            fonts = OxmlElement("w:rFonts")
            rpr.insert(0, fonts)
        for attribute in list(fonts.attrib):
            if attribute.endswith("Theme") or attribute.endswith("theme"):
                del fonts.attrib[attribute]
        for slot in ("w:ascii", "w:hAnsi", "w:cs", "w:eastAsia"):
            fonts.set(qn(slot), self.p["font"])
        if size:
            font.size = Pt(size)
            szcs = rpr.find(qn("w:szCs"))
            if szcs is None:
                szcs = OxmlElement("w:szCs")
                rpr.append(szcs)
            szcs.set(qn("w:val"), str(int(size * 2)))
        if bold is not None:
            font.bold = bold
        font.color.rgb = RGBColor(0, 0, 0)

    def _setup_styles(self) -> None:
        styles = self.doc.styles
        normal = styles["Normal"]
        self._fonts(normal, self.p["size"])
        lang = OxmlElement("w:lang")
        lang.set(qn("w:val"), self.p["language"])
        normal.element.get_or_add_rPr().append(lang)
        fmt = normal.paragraph_format
        fmt.line_spacing = self.p["line_spacing"]
        fmt.space_before = fmt.space_after = Pt(0)
        fmt.first_line_indent = Cm(self.p["first_line_indent_cm"])
        fmt.alignment = WD_ALIGN_PARAGRAPH.JUSTIFY if self.p["justify"] else WD_ALIGN_PARAGRAPH.LEFT
        fmt.widow_control = True
        for level, size in enumerate(self.p["heading_sizes"], start=1):
            style = styles[f"Heading {level}"]
            self._fonts(style, size, bold=True)
            style.font.italic = False
            hf = style.paragraph_format
            hf.keep_with_next = True
            hf.first_line_indent = Cm(self.p["first_line_indent_cm"])
            hf.alignment = WD_ALIGN_PARAGRAPH.LEFT
            hf.line_spacing = self.p["line_spacing"]
            hf.space_before = Pt(0 if level == 1 else 12)
            hf.space_after = Pt(12 if level == 1 else 6)
        caption = styles["Caption"]
        self._fonts(caption, self.p["caption_size"], bold=False)
        caption.font.italic = False
        caption.paragraph_format.first_line_indent = Cm(0)
        caption.paragraph_format.space_after = Pt(6)
        for level in (1, 2, 3):
            name = f"toc {level}"
            style = styles[name] if name in [s.name for s in styles] else styles.add_style(name, WD_STYLE_TYPE.PARAGRAPH)
            style.base_style = normal
            sf = style.paragraph_format
            sf.first_line_indent = Cm(0)
            sf.left_indent = Cm(0.5 * (level - 1))
            sf.alignment = WD_ALIGN_PARAGRAPH.LEFT
            sf.space_after = Pt(0)
            sf.tab_stops.add_tab_stop(Cm(self.text_width_cm), WD_TAB_ALIGNMENT.RIGHT, WD_TAB_LEADER.DOTS)
        if "footnote text" not in [s.name for s in styles]:
            note = styles.add_style("footnote text", WD_STYLE_TYPE.PARAGRAPH)
            note.base_style = normal
            self._fonts(note, max(self.p["size"] - 4, 9))
            note.paragraph_format.line_spacing = 1.0
            note.paragraph_format.first_line_indent = Cm(0)

    # ----- text
    def _runs(self, paragraph: Any, text: str, bold: bool = False, italic: bool = False, size: float | None = None) -> None:
        for piece in INLINE.split(str(text)):
            if not piece:
                continue
            if piece.startswith("{note:"):
                self._footnote(paragraph, piece[6:-1])
                continue
            b, i = bold, italic
            if piece.startswith("**") and piece.endswith("**") and len(piece) > 4:
                piece, b = piece[2:-2], True
            elif piece.startswith("*") and piece.endswith("*") and len(piece) > 2:
                piece, i = piece[1:-1], True
            run = paragraph.add_run(piece)
            run.bold, run.italic = b or None, i or None
            if size:
                run.font.size = Pt(size)

    def paragraph(self, text: str = "", *, align: str | None = None, indent: bool = True, bold: bool = False,
                  italic: bool = False, size: float | None = None, space_after: float | None = None,
                  keep_with_next: bool = False) -> Any:
        """A body paragraph. ``align`` is left, center, right or justify; ``indent=False`` drops the
        first-line indent (centred lines, title page)."""
        paragraph = self.doc.add_paragraph()
        self._runs(paragraph, text, bold, italic, size)
        fmt = paragraph.paragraph_format
        if align:
            paragraph.alignment = _ALIGN[align]
        if not indent or align == "center":
            fmt.first_line_indent = Cm(0)
        if space_after is not None:
            fmt.space_after = Pt(space_after)
        if keep_with_next:
            fmt.keep_with_next = True
        return paragraph

    def page_break(self) -> None:
        self.doc.add_paragraph().add_run().add_break(WD_BREAK.PAGE)

    def bullets(self, items: list[str], marker: str = "–") -> None:
        """A list with a dash (the Russian academic norm) or ``marker="•"``. The marker is text, not
        Word's list numbering, so it looks the same in every program and never restarts wrongly."""
        for item in items:
            self.paragraph(f"{marker} {item}")

    def numbered(self, items: list[str], style: str = "1)") -> None:
        """``1)``, ``1.``, ``а)`` (Cyrillic letters) or ``a)``."""
        letters = "абвгдежиклмнпрстуфхцшщэюя" if style.startswith("а") else "abcdefghijklmnopqrstuvwxyz"
        for number, item in enumerate(items, start=1):
            mark = f"{letters[number - 1]}{style[-1]}" if style[0] in "аa" else f"{number}{style[-1]}"
            self.paragraph(f"{mark} {item}")

    def heading(self, text: str, level: int = 1, *, structural: bool = False, new_page: bool | None = None) -> Any:
        """A heading with the real Heading 1-3 style.

        ``structural=True`` is for ВВЕДЕНИЕ, ЗАКЛЮЧЕНИЕ and the like: centred, upper case, unnumbered.
        Otherwise, with a numbering preset, ``1``, ``1.1``, ``1.1.1`` is prefixed. A level-1 heading
        starts a new page under the academic preset."""
        if structural:
            text = text.upper()
        elif self.p["numbered_headings"]:
            self._numbers[level - 1] += 1
            for deeper in range(level, 3):
                self._numbers[deeper] = 0
            text = ".".join(str(n) for n in self._numbers[:level]) + " " + text
        paragraph = self.doc.add_paragraph(style=f"Heading {level}")
        paragraph.add_run(text)
        if structural:
            paragraph.alignment = WD_ALIGN_PARAGRAPH.CENTER
            paragraph.paragraph_format.first_line_indent = Cm(0)
        breaks = self.p["heading_page_break"] if new_page is None else new_page
        if level == 1 and breaks and len(self.doc.paragraphs) > 1:
            paragraph.paragraph_format.page_break_before = True
        self._headings.append((level, text))
        return paragraph

    def appendix(self, letter: str, title: str) -> None:
        """ПРИЛОЖЕНИЕ А on a new page, centred, with its title on the next line; in the contents."""
        paragraph = self.doc.add_paragraph(style="Heading 1")
        paragraph.add_run(f"{self.p['appendix_word']} {letter}")
        paragraph.add_run().add_break()
        paragraph.add_run(title).bold = True
        paragraph.alignment = WD_ALIGN_PARAGRAPH.CENTER
        paragraph.paragraph_format.first_line_indent = Cm(0)
        paragraph.paragraph_format.page_break_before = True
        self._headings.append((1, f"{self.p['appendix_word']} {letter} {title}"))

    # ----- title page and contents
    def title_page(self, top: list[str], title: list[str], right: list[str] | None = None,
                   bottom: str | None = None) -> None:
        """A title page: ``top`` lines centred (ministry, university, department), ``title`` lines
        centred and bold lower down, ``right`` lines in a block at the right (who wrote it, who checks
        it), ``bottom`` centred at the foot (city and year). Then a page break. The vertical gaps are
        fixed space, measured to fill one A4 page at 14 pt; a long ``top`` may need fewer lines."""
        for line in top:
            self.paragraph(line, align="center", size=self.p["size"])
        first = True
        for line in title:
            p = self.paragraph(line, align="center", bold=first)
            if first:
                p.paragraph_format.space_before = Pt(170 - 20 * len(top))
                first = False
        if right:
            for index, line in enumerate(right):
                p = self.paragraph(line, align="left", indent=False)
                p.paragraph_format.left_indent = Cm(self.text_width_cm * 0.5)
                if index == 0:
                    p.paragraph_format.space_before = Pt(110)
        if bottom:
            p = self.paragraph(bottom, align="center")
            p.paragraph_format.space_before = Pt(120 - 4 * len(right or []))
        self.page_break()

    def contents(self, title: str | None = None) -> None:
        """The table of contents as a real Word field (``TOC \\o "1-3"``), so Word can refresh it.
        Its entries and page numbers are written at ``save`` from the headings and the rendered pages."""
        self.paragraph(title or self.p["contents_title"], align="center", indent=False, bold=True, space_after=12)
        self._contents_at = self.doc.add_paragraph()

    def _write_contents(self, pages: dict[int, int] | None) -> None:
        """Replace the placeholder with the field: begin + instruction + separate in the first entry,
        end in the last. Word shows the entries as they are until someone presses F9; LibreOffice
        imports them as its own index with the same text."""
        anchor = self._contents_at
        entries = [(level, text) for level, text in self._headings if level <= 3]
        if not entries:
            entries = [(1, "")]
        paragraphs = []
        for index, (level, text) in enumerate(entries):
            paragraph = copy.deepcopy(anchor._p)
            anchor._p.addprevious(paragraph)
            entry = Paragraph(paragraph, anchor._parent)
            entry.style = self.doc.styles[f"toc {level}"]
            if index == 0:
                _field_begin(entry, ' TOC \\o "1-3" \\h \\z \\u ')
            page = "" if pages is None else str(pages.get(index, ""))
            entry.add_run(f"{text}\t{page}")
            paragraphs.append(entry)
        _field_end(paragraphs[-1])
        anchor._p.getparent().remove(anchor._p)
        self._contents_paragraphs = paragraphs

    def _set_contents_pages(self, pages: dict[int, int]) -> None:
        for index, paragraph in enumerate(self._contents_paragraphs):
            runs = [r for r in paragraph.runs if "\t" in (r.text or "")]
            if runs:
                head = runs[-1].text.split("\t", 1)[0]
                runs[-1].text = f"{head}\t{pages.get(index, '')}"

    # ----- tables, figures, formulas
    def _number(self, kind: str, label: str | None) -> str:
        self._counters[kind] += 1
        number = str(self._counters[kind])
        if label:
            if label in self._labels[kind]:
                raise ValueError(f"label {kind}:{label} is used twice")
            self._labels[kind][label] = number
        return number

    def _format(self, value: Any, decimals: int) -> str:
        if isinstance(value, bool) or value is None:
            return "" if value is None else str(value)
        if isinstance(value, int):
            text = f"{value:,}".replace(",", " ")
        elif isinstance(value, float):
            text = f"{value:,.{decimals}f}".replace(",", " ")
        else:
            return str(value)
        return text.replace(".", ",") if self.p["decimal_comma"] else text

    def table(self, rows: list[list[Any]], header: list[str] | None = None, *, caption: str | None = None,
              label: str | None = None, widths_cm: list[float] | None = None, align: list[str] | None = None,
              decimals: int = 2, font_size: float | None = None) -> str:
        """A bordered table with its caption above (``Таблица N — caption``). Returns the number.

        Numbers are formatted here (thin spaces between thousands, a decimal comma under the academic
        preset) and right-aligned unless ``align`` says otherwise. The header row repeats on every page
        and no row splits across a page."""
        number = self._number("tab", label)
        if caption:
            p = self.doc.add_paragraph(style="Caption")
            self._runs(p, f"{self.p['table_word']} {number}{self.p['dash']}{caption}")
            p.alignment = WD_ALIGN_PARAGRAPH.LEFT
            p.paragraph_format.keep_with_next = True
            p.paragraph_format.space_before = Pt(6)
            p.paragraph_format.space_after = Pt(0)
        columns = len(header or rows[0])
        widths = widths_cm or [self.text_width_cm / columns] * columns
        table = self.doc.add_table(rows=0, cols=columns)
        table.style = self.doc.styles["Table Grid"]
        table.alignment = WD_TABLE_ALIGNMENT.CENTER
        # Cell widths alone are a hint LibreOffice ignores: it lays the table out from the grid, which
        # python-docx writes with equal columns. Both are set, and autofit is off so Word keeps them too.
        table.autofit = False
        for column, grid in enumerate(table._tbl.tblGrid.findall(qn("w:gridCol"))):
            grid.set(qn("w:w"), str(int(widths[column] / 2.54 * 1440)))
        size = font_size or self.p["table_font_size"]
        all_rows = ([header] if header else []) + rows
        for row_index, values in enumerate(all_rows):
            is_header = header is not None and row_index == 0
            row = table.add_row()
            trpr = row._tr.get_or_add_trPr()
            trpr.append(OxmlElement("w:cantSplit"))
            if is_header:
                trpr.append(OxmlElement("w:tblHeader"))
            for column, value in enumerate(values):
                cell = row.cells[column]
                cell.width = Cm(widths[column])
                paragraph = cell.paragraphs[0]
                pf = paragraph.paragraph_format
                pf.first_line_indent, pf.line_spacing = Cm(0), 1.0
                numeric = isinstance(value, (int, float)) and not isinstance(value, bool)
                self._runs(paragraph, self._format(value, decimals), bold=is_header, size=size)
                if is_header:
                    paragraph.alignment = WD_ALIGN_PARAGRAPH.CENTER
                elif align:
                    paragraph.alignment = _ALIGN[align[column]]
                else:
                    paragraph.alignment = WD_ALIGN_PARAGRAPH.RIGHT if numeric else WD_ALIGN_PARAGRAPH.LEFT
        if header:
            for column, text in enumerate(header):
                longest = max((len(word) for word in str(text).split()), default=0)
                # Bold Times averages about 0.55 of the size per letter; a word wider than its cell is
                # broken mid-word ("Обязательст-ва") by Word and LibreOffice alike.
                if longest * size * 0.55 / 72 * 2.54 > widths[column] - 0.2:
                    self._build_warnings.append(
                        f"table {number}: the header word in column {column + 1} ({text!r}) is wider than its "
                        f"{widths[column]:.1f} cm column and will break mid-word; widen it or abbreviate")
        if caption:
            self._tables.append({"tbl": table._tbl, "number": number, "header": header is not None,
                                 "marker": _squash(f"{self.p['table_word']} {number}{self.p['dash']}{caption}")[:40],
                                 "rows": [_words(" ".join(self._format(v, decimals) for v in values)) for values in rows]})
        # A paragraph after the table keeps the next caption or heading from gluing to its border.
        self.doc.add_paragraph().paragraph_format.space_after = Pt(6)
        return number

    def figure(self, image: str | Path, caption: str, *, label: str | None = None, width_cm: float | None = None) -> str:
        """A picture centred on its own line and ``Рисунок N — caption`` under it. Returns the number.
        The width defaults to the text width less a centimetre; draw the chart at that size."""
        number = self._number("fig", label)
        width = min(width_cm or self.text_width_cm - 1, self.text_width_cm)
        holder = self.doc.add_paragraph()
        holder.alignment = WD_ALIGN_PARAGRAPH.CENTER
        holder.paragraph_format.first_line_indent = Cm(0)
        holder.paragraph_format.keep_with_next = True
        holder.paragraph_format.line_spacing = 1.0
        holder.paragraph_format.space_before = Pt(6)
        holder.add_run().add_picture(str(image), width=Cm(width))
        p = self.doc.add_paragraph(style="Caption")
        self._runs(p, f"{self.p['figure_word']} {number}{self.p['dash']}{caption}")
        p.alignment = WD_ALIGN_PARAGRAPH.CENTER
        p.paragraph_format.space_after = Pt(12)
        return number

    def formula(self, expression: Any, *, label: str | None = None) -> str:
        """A display formula, centred, with its number ``(N)`` at the right margin. Returns the number.

        ``expression`` is built from strings and ``frac``, ``sup``, ``sub``, ``sqrt``, ``nsum``; a string
        ``"CF_t"`` is a subscript. It is real Office Math, which Word and LibreOffice both draw. Anything
        richer (matrices, limits, piecewise) is beyond this helper: draw it with matplotlib's mathtext
        into a PNG and insert that with ``picture``."""
        number = self._number("eq", label)
        paragraph = self.doc.add_paragraph()
        fmt = paragraph.paragraph_format
        fmt.first_line_indent = Cm(0)
        fmt.space_before = fmt.space_after = Pt(6)
        fmt.tab_stops.add_tab_stop(Cm(self.text_width_cm / 2), WD_TAB_ALIGNMENT.CENTER)
        fmt.tab_stops.add_tab_stop(Cm(self.text_width_cm), WD_TAB_ALIGNMENT.RIGHT)
        paragraph.add_run("\t")
        math = parse_xml(f'<m:oMath xmlns:m="{M_NS}">{_omml(expression)}</m:oMath>')
        paragraph._p.append(math)
        paragraph.add_run(f"\t({number})")
        return number

    def picture(self, image: str | Path, width_cm: float) -> None:
        """A picture with no caption (a logo, a formula drawn as an image)."""
        holder = self.doc.add_paragraph()
        holder.alignment = WD_ALIGN_PARAGRAPH.CENTER
        holder.paragraph_format.first_line_indent = Cm(0)
        holder.add_run().add_picture(str(image), width=Cm(width_cm))

    # ----- footnotes
    def _footnote(self, paragraph: Any, text: str) -> None:
        if self._footnotes is None:
            self._footnotes = self._footnotes_part()
        root = self._footnotes.element
        ids = [int(n.get(qn("w:id"))) for n in root.findall(qn("w:footnote"))]
        note_id = max([0, *ids]) + 1
        size = max(self.p["size"] - 4, 9) * 2
        body = text.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")
        root.append(parse_xml(
            f'<w:footnote {nsdecls("w")} w:id="{note_id}"><w:p><w:pPr><w:pStyle w:val="{self._footnote_style}"/>'
            f'<w:spacing w:line="240" w:lineRule="auto"/><w:ind w:firstLine="0"/><w:jc w:val="both"/></w:pPr>'
            f'<w:r><w:rPr><w:vertAlign w:val="superscript"/><w:sz w:val="{size}"/></w:rPr><w:footnoteRef/></w:r>'
            f'<w:r><w:rPr><w:sz w:val="{size}"/></w:rPr><w:t xml:space="preserve"> {body}</w:t></w:r></w:p></w:footnote>'
        ))
        run = paragraph.add_run()
        rpr = run._r.get_or_add_rPr()
        vert = OxmlElement("w:vertAlign")
        vert.set(qn("w:val"), "superscript")
        rpr.append(vert)
        reference = OxmlElement("w:footnoteReference")
        reference.set(qn("w:id"), str(note_id))
        run._r.append(reference)

    def _footnotes_part(self) -> Any:
        """The footnotes part, made on first use: python-docx's template has none and the library
        cannot add one, so it is written here with the two separators Word expects."""
        for rel in self.doc.part.rels.values():
            if rel.reltype == RELATIONSHIP_TYPE.FOOTNOTES:
                return rel.target_part
        xml = (f'<w:footnotes {nsdecls("w")}>'
               '<w:footnote w:type="separator" w:id="-1"><w:p><w:r><w:separator/></w:r></w:p></w:footnote>'
               '<w:footnote w:type="continuationSeparator" w:id="0"><w:p><w:r><w:continuationSeparator/></w:r></w:p></w:footnote>'
               "</w:footnotes>")
        part = XmlPart(PackURI("/word/footnotes.xml"), CONTENT_TYPE.WML_FOOTNOTES, parse_xml(xml), self.doc.part.package)
        self.doc.part.relate_to(part, RELATIONSHIP_TYPE.FOOTNOTES)
        self._footnote_style = self.doc.styles["footnote text"].style_id
        return part

    # ----- sources
    def source(self, key: str, text: str) -> None:
        """Register a source under ``key`` for ``{cite:key}``. Write ``text`` in GOST R 7.0.100-2018 form;
        see references/academic-ru.md for the patterns."""
        self._sources[key] = text

    def bibliography(self, title: str | None = None, order: str = "cited") -> None:
        """The numbered list of sources, filled at ``save``: in order of first citation (``cited``,
        the usual rule) or ``alphabetical``. Sources registered but never cited are listed after the
        cited ones and reported as a warning."""
        self.heading(title or self.p["bibliography_title"], structural=True)
        self._bibliography_order = order
        self._bibliography_at = self.doc.add_paragraph()

    # ----- save
    def _resolve(self, warnings: list[str]) -> None:
        if self._resolved:
            return
        self._resolved = True
        cited: list[str] = []
        unknown: list[str] = []
        body = self.doc.element.body

        def replace(match: re.Match[str]) -> str:
            kind, value = match.group(1), match.group(2).strip()
            if kind != "cite":
                number = self._labels[kind].get(value)
                if number is None:
                    unknown.append(match.group(0))
                    return match.group(0)
                return number
            keys, _, page = value.partition("|")
            numbers = []
            for key in (k.strip() for k in keys.split(",")):
                if key not in self._sources:
                    unknown.append(f"{{cite:{key}}}")
                    continue
                if key not in cited:
                    cited.append(key)
                numbers.append(str(cited.index(key) + 1))
            return "[" + ", ".join(numbers) + (f", {page.strip()}" if page else "") + "]"

        for node in body.iter(qn("w:t")):
            if node.text and "{" in node.text:
                node.text = PLACEHOLDER.sub(replace, node.text)
        if unknown:
            raise ValueError("placeholders that name nothing: " + ", ".join(sorted(set(unknown))))
        if self._bibliography_at is not None:
            rest = [k for k in self._sources if k not in cited]
            if rest:
                warnings.append("sources never cited: " + ", ".join(rest))
            keys = sorted(self._sources, key=lambda k: self._sources[k].lower()) if self._bibliography_order == "alphabetical" else cited + rest
            for number, key in enumerate(keys, start=1):
                paragraph = self.doc.add_paragraph()
                self._runs(paragraph, f"{number}. {self._sources[key]}")
                if "URL:" in self._sources[key]:
                    # Justified, a long unbreakable address stretches the spaces of its line into gaps.
                    paragraph.alignment = WD_ALIGN_PARAGRAPH.LEFT
                self._bibliography_at._p.addprevious(paragraph._p)
            self._bibliography_at._p.getparent().remove(self._bibliography_at._p)
        elif self._sources and cited:
            warnings.append("sources are cited but bibliography() was never called")

    def _find_pages(self, pdf: Path) -> dict[int, int]:
        """The page each heading lands on, read from the rendered PDF: headings in order, each looked for
        on or after the page of the one before it, starting after the contents' own pages (which name
        every heading too)."""
        squash = _squash
        pages = [squash(t) for t in office_common.pdf_page_texts(pdf)]
        entries = [text for level, text in self._headings if level <= 3]
        title = squash(self.p["contents_title"])
        start = next((i for i, page in enumerate(pages) if title in page), 0)
        last = squash(entries[-1])[:60] if entries else ""
        while start + 1 < len(pages) and last and last not in pages[start]:
            start += 1
        found: dict[int, int] = {}
        cursor = start + 1
        for index, text in enumerate(entries):
            needle = squash(text)[:60]
            for page in range(cursor, len(pages)):
                if needle in pages[page]:
                    found[index] = page + 1
                    cursor = page
                    break
        return found

    def _continue_tables(self, pages: list[str]) -> int:
        """Split every captioned table that runs onto the next page and put ``Продолжение таблицы N``
        over the part that moved, as GOST 7.32 asks. Which row moved is read from the rendered pages: a
        row is looked for by all its cells' text, then by its first cell's, from the caption on. A row
        is on a page when every word of it is there: a cell that wraps interleaves its lines with the
        next cell's in the extracted text, so a row's text is never contiguous, but its words are all
        present. A row that cannot be placed is not guessed at; the table is then left whole. Returns
        the splits made."""
        splits = 0
        for part in list(self._tables):
            if part.get("checked"):
                continue
            part["checked"] = True
            page = next((i for i, text in enumerate(pages) if part["marker"] in text), None)
            if page is None:
                continue
            cursor, offset = page, pages[page].index(part["marker"])
            moved_at = None
            for index, words in enumerate(part["rows"]):
                found = None
                for candidate in range(cursor, min(cursor + 2, len(pages))):
                    haystack = pages[candidate][offset:] if candidate == cursor else pages[candidate]
                    if words and all(word in haystack for word in words):
                        found = candidate
                        break
                if found is None:
                    break
                if found > page:
                    moved_at = index
                    break
            if moved_at is None or moved_at == 0:
                continue
            tbl = part["tbl"]
            rows = tbl.findall(qn("w:tr"))
            skip = 1 if part["header"] else 0
            tail = copy.deepcopy(tbl)
            tail_rows = tail.findall(qn("w:tr"))
            for row in tail_rows[skip:skip + moved_at]:
                tail.remove(row)
            for row in rows[skip + moved_at:]:
                tbl.remove(row)
            line = self.doc.add_paragraph(style="Caption")
            line.add_run(f"{self.p['continued_word']} {part['number']}")
            line.alignment = WD_ALIGN_PARAGRAPH.LEFT
            line.paragraph_format.keep_with_next = True
            line.paragraph_format.space_after = Pt(0)
            tbl.addnext(line._p)
            line._p.addnext(tail)
            self._tables.append({**part, "tbl": tail, "checked": False,
                                 "marker": _squash(f"{self.p['continued_word']} {part['number']}"),
                                 "rows": part["rows"][moved_at:]})
            splits += 1
        return splits

    def _metadata(self) -> None:
        """Replace the template's properties: python-docx's own say ``python-docx`` wrote the file in 2013."""
        from datetime import UTC, datetime

        now = datetime.now(UTC).replace(microsecond=0)
        props = self.doc.core_properties
        props.author = props.last_modified_by = self.p.get("author", "")
        props.title = self.p.get("title", "")
        props.comments = props.subject = props.keywords = ""
        props.created = props.modified = now
        props.revision = 1

    def save(self, path: str | Path, *, pdf: bool = False, fill_contents: bool = True,
             continued_tables: bool | None = None) -> SaveResult:
        """Write the document. With LibreOffice present, render it to learn where things landed: the page
        of every heading goes into the contents, and (under the academic preset, or with
        ``continued_tables=True``) a table running onto the next page is split there under a
        ``Продолжение таблицы N`` line. With ``pdf=True`` also write ``<name>.pdf`` beside it. Without
        LibreOffice the contents keep their entries without numbers and Word is told to refresh fields
        on opening (it asks the reader first). The page map in the result is LibreOffice's: Word may
        break a page a line or two differently."""
        path = Path(path)
        result = SaveResult(docx=path)
        result.warnings += self._build_warnings
        self._resolve(result.warnings)
        contents = self._contents_at is not None
        if contents and not hasattr(self, "_contents_paragraphs"):
            self._write_contents(None)
        self._metadata()
        if continued_tables is None:
            continued_tables = self.p["continued_word"].startswith("Продолжение")
        have_office = office_common.soffice() is not None
        if have_office and ((contents and fill_contents) or (continued_tables and self._tables)):
            with tempfile.TemporaryDirectory(prefix="docx-pages-") as scratch:
                for _ in range(6):
                    if contents:
                        self._set_contents_pages({i: 999 for i in range(len(self._headings))})
                    probe = Path(scratch) / path.name
                    self.doc.save(probe)
                    rendered = office_common.convert(probe, "pdf", scratch)
                    made = self._continue_tables([_squash(t) for t in office_common.pdf_page_texts(rendered)]) if continued_tables else 0
                    result.continued_tables += made
                    if not made:
                        break
                pages = self._find_pages(rendered)
            entries = [text for level, text in self._headings if level <= 3]
            result.heading_pages = [(text, pages.get(index)) for index, text in enumerate(entries)]
            if contents and fill_contents:
                missing = [text for index, text in enumerate(entries) if index not in pages]
                if missing:
                    result.warnings.append("headings not found in the rendered pages: " + "; ".join(missing[:5]))
                self._set_contents_pages(pages)
                result.contents_filled = not missing
        elif contents and fill_contents:
            _update_fields_on_open(self.doc)
            result.warnings.append("LibreOffice is not installed: the contents have no page numbers; "
                                   "Word fills them when the reader agrees to update fields")
        self.doc.save(path)
        if pdf:
            if have_office:
                result.pdf = office_common.convert(path, "pdf", path.parent)
                result.pages = office_common.pdf_pages(result.pdf)
            else:
                result.warnings.append("no PDF: LibreOffice is not installed (see references/pdf.md for the fallback)")
        return result


def _words(text: str) -> list[str]:
    return [word.lower() for word in text.split()]


def _squash(text: str) -> str:
    """Text with every space removed and lower-cased: how a line is matched against a rendered page,
    whose layout puts spaces and line breaks wherever it likes."""
    return re.sub(r"\s+", "", text).lower()


_ALIGN = {"left": WD_ALIGN_PARAGRAPH.LEFT, "center": WD_ALIGN_PARAGRAPH.CENTER,
          "right": WD_ALIGN_PARAGRAPH.RIGHT, "justify": WD_ALIGN_PARAGRAPH.JUSTIFY}


def _fld(kind: str) -> Any:
    run = OxmlElement("w:r")
    char = OxmlElement("w:fldChar")
    char.set(qn("w:fldCharType"), kind)
    run.append(char)
    return run


def _instr(text: str) -> Any:
    run = OxmlElement("w:r")
    instr = OxmlElement("w:instrText")
    instr.set(qn("xml:space"), "preserve")
    instr.text = text
    run.append(instr)
    return run


def _field(paragraph: Any, instruction: str, shown: str) -> None:
    """A complete field (PAGE, NUMPAGES...) with ``shown`` as its cached result."""
    paragraph._p.append(_fld("begin"))
    paragraph._p.append(_instr(f" {instruction} "))
    paragraph._p.append(_fld("separate"))
    paragraph.add_run(shown)
    paragraph._p.append(_fld("end"))


def _field_begin(paragraph: Any, instruction: str) -> None:
    paragraph._p.append(_fld("begin"))
    paragraph._p.append(_instr(instruction))
    paragraph._p.append(_fld("separate"))


def _field_end(paragraph: Any) -> None:
    paragraph._p.append(_fld("end"))


def _update_fields_on_open(doc: Any) -> None:
    settings = doc.settings.element
    if settings.find(qn("w:updateFields")) is None:
        flag = OxmlElement("w:updateFields")
        flag.set(qn("w:val"), "true")
        settings.append(flag)


def orientation(report: Report, landscape: bool) -> None:
    """Start a new page in landscape (a wide table) or back in portrait. The page number continues."""
    section = report.doc.add_section(WD_SECTION.NEW_PAGE)
    width, height = sorted((section.page_width, section.page_height))
    section.orientation = WD_ORIENT.LANDSCAPE if landscape else WD_ORIENT.PORTRAIT
    section.page_width, section.page_height = (height, width) if landscape else (width, height)
    section.different_first_page_header_footer = False


__all__ = ["Report", "SaveResult", "frac", "sup", "sub", "sqrt", "nsum", "PRESETS", "orientation"]
