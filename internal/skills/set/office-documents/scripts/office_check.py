"""Check what this machine can do, and check a finished office file before it is handed over.

    python3 office_check.py env                  # libraries, LibreOffice, poppler, fonts; how to run
    python3 office_check.py docx report.docx     # headings, tables, pictures, leftovers
    python3 office_check.py xlsx book.xlsx       # recomputes a copy; lists every formula error by cell
    python3 office_check.py recalc book.xlsx     # stores computed results IN the file: do this last
    python3 office_check.py pptx deck.pptx       # slide size, titles, text that will not fit, notes
    python3 office_check.py pdf report.pdf       # pages, text per page, fonts embedded, Cyrillic

Exit codes: 0 clean, 1 problems listed (fix them), 2 the check itself could not run.
"""

from __future__ import annotations

import argparse
import importlib.util
import re
import shutil
import sys
import tempfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import office_common  # noqa: E402

MODULES = {
    "docx": "python-docx", "openpyxl": "openpyxl", "pptx": "python-pptx", "matplotlib": "matplotlib",
    "reportlab": "reportlab", "pypdf": "pypdf", "pypdfium2": "pypdfium2", "PIL": "pillow",
}
ERRORS = ("#REF!", "#DIV/0!", "#NAME?", "#VALUE!", "#N/A", "#NUM!", "#NULL!", "Err:", "#ERR")
LEFTOVER = re.compile(r"\{(fig|tab|eq|cite|note):|TODO|Lorem ipsum|\?\?\?")


def env() -> int:
    missing = [package for module, package in MODULES.items() if importlib.util.find_spec(module) is None]
    print(f"python: {sys.executable}")
    for package in MODULES.values():
        print(f"  {package:12} {'ok' if package not in missing else 'MISSING'}")
    binary = office_common.soffice()
    print(f"LibreOffice: {binary or 'MISSING — no conversion to PDF, no formula recalculation, no page pictures of docx/xlsx/pptx'}")
    for program in ("pdftoppm", "pdftotext"):
        print(f"{program}: {shutil.which(program) or 'missing (pypdfium2/pypdf stand in)'}")
    for kind in ("serif", "sans"):
        font = office_common.find_font(kind)
        print(f"font {kind}: {font or 'MISSING — Cyrillic in PDFs and charts falls back to whatever is there'}")
    if missing:
        # All of them, not only the missing: the environment uv makes may not see this python's own packages.
        packages = " ".join(f"--with {p}" for p in MODULES.values())
        print("\nSome libraries are missing from this python. Run the build script through uv, which fetches them "
              "into its cache without touching any environment:\n"
              f"  uv run --no-project {packages} python3 build.py\n"
              "No uv and no network: say which file types cannot be produced here rather than improvising.")
    return 0


def check_docx(path: Path) -> int:
    from docx import Document
    from docx.oxml.ns import qn

    doc = Document(str(path))
    problems: list[str] = []
    headings: dict[str, list[str]] = {}
    for paragraph in doc.paragraphs:
        name = paragraph.style.name if paragraph.style is not None else ""
        if name.startswith("Heading"):
            headings.setdefault(name, []).append(paragraph.text.strip())
            if not paragraph.text.strip():
                problems.append("an empty heading paragraph")
        if LEFTOVER.search(paragraph.text):
            problems.append(f"leftover text: {paragraph.text[:80]!r}")
    body = doc.element.body
    pictures = len(body.findall(".//" + qn("w:drawing")))
    toc = any("TOC" in (node.text or "") for node in body.iter(qn("w:instrText")))
    section = doc.sections[0]
    print(f"{path.name}: page {section.page_width.cm:.1f}x{section.page_height.cm:.1f} cm, margins "
          f"top {section.top_margin.cm:.1f} right {section.right_margin.cm:.1f} bottom {section.bottom_margin.cm:.1f} "
          f"left {section.left_margin.cm:.1f} cm")
    normal = doc.styles["Normal"].font
    print(f"Normal: {normal.name} {normal.size.pt if normal.size else '?'} pt")
    for name in sorted(headings):
        print(f"{name}: {len(headings[name])} — " + "; ".join(h[:40] for h in headings[name][:6]) + (" ..." if len(headings[name]) > 6 else ""))
    print(f"tables: {len(doc.tables)}, pictures: {pictures}, contents field: {'yes' if toc else 'no'}")
    if not headings:
        problems.append("no paragraph uses a Heading style: no contents and no navigation can be built")
    for problem in dict.fromkeys(problems):
        print(f"PROBLEM: {problem}")
    return 1 if problems else 0


def recalculated(path: Path, scratch: Path) -> Path | None:
    """A copy of the workbook with every formula computed by LibreOffice, or ``None`` without it.
    openpyxl writes formulas with no stored result, so a reader of stored values sees nothing until
    something computes them; the original is left as it is."""
    if office_common.soffice() is None:
        return None
    copy = scratch / f"recalc-{path.name}"
    shutil.copy(path, copy)
    out = scratch / "out"
    return office_common.convert(copy, "xlsx", out)


def check_xlsx(path: Path, show: int = 12, values_only: bool = False) -> int:
    """List formulas and their results. ``values_only``: the file already stores results (after
    ``recalc``), so they are read from it rather than from a fresh recomputation."""
    from openpyxl import load_workbook

    formulas_book = load_workbook(str(path))
    problems: list[str] = []
    with tempfile.TemporaryDirectory(prefix="xlsx-check-") as scratch:
        computed = path if values_only else recalculated(path, Path(scratch))
        values_book = load_workbook(str(computed), data_only=True) if computed else None
        if computed is None:
            print("LibreOffice is not installed: formulas were NOT recomputed; only their text is checked. "
                  "Say so when handing the workbook over.")
        total = 0
        for sheet in formulas_book.worksheets:
            formulas = [(c.coordinate, c.value) for row in sheet.iter_rows() for c in row
                        if isinstance(c.value, str) and c.value.startswith("=")]
            total += len(formulas)
            frozen = sheet.freeze_panes or "none"
            print(f"sheet {sheet.title!r}: {sheet.max_row} rows x {sheet.max_column} columns, {len(formulas)} formulas, "
                  f"frozen at {frozen}, merged ranges {len(sheet.merged_cells.ranges)}")
            for coordinate, formula in formulas:
                if "#REF!" in formula:
                    problems.append(f"{sheet.title}!{coordinate} refers to a deleted cell: {formula}")
            if values_book is not None:
                values = values_book[sheet.title]
                shown = 0
                for coordinate, formula in formulas:
                    value = values[coordinate].value
                    if isinstance(value, str) and value.startswith(ERRORS):
                        problems.append(f"{sheet.title}!{coordinate} = {value} ({formula})")
                    elif value is None:
                        problems.append(f"{sheet.title}!{coordinate} computed to nothing ({formula})")
                    elif shown < show:
                        print(f"  {coordinate}: {formula} -> {value!r}")
                        shown += 1
                if len(formulas) > shown:
                    print(f"  ... {len(formulas) - shown} more formulas")
        if total == 0:
            print("no formulas at all: if the reader is meant to check the calculation, write formulas, not numbers")
    for problem in problems[:60]:
        print(f"PROBLEM: {problem}")
    if len(problems) > 60:
        print(f"... and {len(problems) - 60} more problems")
    return 1 if problems else 0


def _charts_in(path: Path) -> int:
    import zipfile

    with zipfile.ZipFile(path) as archive:
        return sum(1 for name in archive.namelist() if re.fullmatch(r"xl/charts/chart\d+\.xml", name))


def recalc(path: Path) -> int:
    """Recompute every formula with LibreOffice and store the results IN the file, then check it.

    A workbook written by openpyxl holds formulas without results: Excel on a desktop computes them on
    opening, but a phone, a chat preview or Quick Look shows the stored results only, and finds none.
    So the file handed over must be the recomputed one, not the copy that was checked. The original
    is kept beside it as ``<name>.formulas-only.xlsx`` until the recomputed file passes."""
    if office_common.soffice() is None:
        print("LibreOffice is not installed: the workbook keeps formulas without stored results. Excel computes "
              "them on opening; previews show empty cells. Say so when handing it over.")
        return 2
    charts = _charts_in(path)
    backup = path.with_name(f"{path.stem}.formulas-only.xlsx")
    shutil.copy(path, backup)
    with tempfile.TemporaryDirectory(prefix="xlsx-recalc-") as scratch:
        computed = recalculated(path, Path(scratch))
        assert computed is not None
        after = _charts_in(computed)
        if after < charts:
            print(f"PROBLEM: LibreOffice's copy lost charts ({charts} -> {after}); the original is left as it was")
            backup.unlink()
            return 1
        shutil.copy(computed, path)
    code = check_xlsx(path, values_only=True)
    if code == 0:
        backup.unlink()
        print(f"{path.name} now stores the computed results ({charts} charts kept); this is the file to attach")
    return code


def check_pptx(path: Path) -> int:
    from pptx import Presentation
    from pptx.util import Emu

    deck = Presentation(str(path))
    problems: list[str] = []
    width, height = Emu(deck.slide_width).cm, Emu(deck.slide_height).cm
    print(f"{path.name}: {len(deck.slides)} slides, {width:.2f}x{height:.2f} cm ({'16:9' if abs(width / height - 16 / 9) < 0.01 else '4:3 or other'})")
    for number, slide in enumerate(deck.slides, start=1):
        title = slide.shapes.title.text_frame.text if slide.shapes.title is not None and slide.shapes.title.has_text_frame else ""
        words = 0
        for shape in slide.shapes:
            if shape.left is not None and (shape.left < 0 or shape.top < 0 or shape.left + shape.width > deck.slide_width + 10
                                           or shape.top + shape.height > deck.slide_height + 10):
                problems.append(f"slide {number}: shape {shape.name!r} reaches past the slide's edge")
            if not shape.has_text_frame:
                continue
            text = shape.text_frame.text
            words += len(text.split())
            if not text.strip() and shape.is_placeholder:
                problems.append(f"slide {number}: an empty placeholder {shape.name!r} (shows 'Click to add text' in PowerPoint)")
        notes = slide.has_notes_slide and slide.notes_slide.notes_text_frame.text.strip()
        print(f"  {number}: {title[:60]!r}, {words} words{', notes' if notes else ''}")
        if words > 90:
            problems.append(f"slide {number}: {words} words — more than a slide can carry legibly; split it or move text to the notes")
    for problem in problems:
        print(f"PROBLEM: {problem}")
    return 1 if problems else 0


def check_pdf(path: Path) -> int:
    from pypdf import PdfReader

    reader = PdfReader(str(path))
    problems: list[str] = []
    box = reader.pages[0].mediabox
    print(f"{path.name}: {len(reader.pages)} pages, first page {float(box.width) / 72 * 2.54:.1f}x{float(box.height) / 72 * 2.54:.1f} cm")
    texts = office_common.pdf_page_texts(path)
    empty = [i + 1 for i, t in enumerate(texts) if len(t.strip()) < 20]
    if empty:
        print(f"pages with almost no text (a picture, a blank, or a scan): {empty[:20]}")
    joined = "".join(texts)
    if re.search(r"[а-яА-Я]", joined) is None and re.search(r"[■□�]", joined):
        problems.append("boxes instead of letters: a font without Cyrillic was used")
    fonts: set[str] = set()
    unembedded: set[str] = set()
    for page in reader.pages:
        resources = page.get("/Resources") or {}
        for font in (resources.get("/Font") or {}).values():
            font = font.get_object()
            name = str(font.get("/BaseFont", "?"))
            fonts.add(name)
            descriptor = font.get("/FontDescriptor")
            if font.get("/Subtype") == "/Type0":
                descriptor = font["/DescendantFonts"][0].get_object().get("/FontDescriptor")
            if descriptor is not None:
                descriptor = descriptor.get_object()
                if not any(key in descriptor for key in ("/FontFile", "/FontFile2", "/FontFile3")):
                    unembedded.add(name)
    print(f"fonts: {', '.join(sorted(fonts)) or 'none'}")
    if unembedded:
        problems.append(f"fonts not embedded (another machine substitutes them): {', '.join(sorted(unembedded))}")
    print(f"text: {len(joined)} characters; first page begins: {texts[0].strip()[:120]!r}" if texts else "text: none")
    for problem in problems:
        print(f"PROBLEM: {problem}")
    return 1 if problems else 0


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("kind", choices=["env", "docx", "xlsx", "recalc", "pptx", "pdf"])
    parser.add_argument("file", nargs="?")
    args = parser.parse_args(argv)
    if args.kind == "env":
        return env()
    if not args.file or not Path(args.file).is_file():
        print(f"no such file: {args.file}", file=sys.stderr)
        return 2
    check = {"docx": check_docx, "xlsx": check_xlsx, "recalc": recalc, "pptx": check_pptx, "pdf": check_pdf}[args.kind]
    try:
        return check(Path(args.file))
    except ImportError as exc:
        print(f"cannot check: {exc}. Run `python3 office_check.py env` for how to get it.", file=sys.stderr)
        return 2
    except office_common.OfficeUnavailable as exc:
        print(f"cannot check: {exc}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    raise SystemExit(main())
