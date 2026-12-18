"""Render a document's pages to PNG pictures to look at before handing the document over.

    python3 render_pages.py report.docx            # -> report-pages/page-01.png ... and sheet-1.png
    python3 render_pages.py deck.pptx --dpi 60
    python3 render_pages.py table.xlsx --pages 1-3

docx, xlsx, pptx, odt and the like go through LibreOffice to PDF first; a PDF is rendered directly.
Pages are drawn by poppler's ``pdftoppm`` when it is installed and by ``pypdfium2`` otherwise. Besides
one picture per page it writes contact sheets (``sheet-N.png``, up to 12 pages each) and prints a
page map: how many lines each page holds and how it begins. A sheet answers layout questions only
(blank or half-empty pages, a table or picture pushed to the next page); its thumbnails are too small
to read, and a vision model asked to read them invents text. Read words from the page map or
``pdftotext``, and look at single pages for anything else.

Exit codes: 0 rendered, 2 nothing could render (the message says what is missing).
"""

from __future__ import annotations

import argparse
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import office_common  # noqa: E402

SHEET_COLUMNS, SHEET_ROWS = 4, 3


def to_pdf(source: Path, scratch: Path) -> Path:
    if source.suffix.lower() == ".pdf":
        return source
    return office_common.convert(source, "pdf", scratch)


def page_range(spec: str | None, total: int) -> list[int]:
    if not spec:
        return list(range(1, total + 1))
    wanted: list[int] = []
    for part in spec.split(","):
        first, _, last = part.partition("-")
        wanted += range(int(first), int(last or first) + 1)
    return [n for n in wanted if 1 <= n <= total]


def render(pdf: Path, outdir: Path, dpi: int, pages: list[int]) -> list[Path]:
    outdir.mkdir(parents=True, exist_ok=True)
    width = len(str(max(pages)))
    written = []
    if shutil.which("pdftoppm"):
        for number in pages:
            stem = outdir / f"page-{number:0{width}d}"
            subprocess.run(["pdftoppm", "-png", "-r", str(dpi), "-f", str(number), "-l", str(number),
                            "-singlefile", str(pdf), str(stem)], check=True, timeout=120)
            written.append(stem.with_suffix(".png"))
        return written
    try:
        import pypdfium2
    except ImportError as exc:
        raise office_common.OfficeUnavailable(
            "neither pdftoppm (poppler-utils) nor the pypdfium2 module is installed, so pages cannot be drawn; "
            "run this with `uv run --no-project --with pypdfium2 --with pypdf python3 render_pages.py ...`"
        ) from exc
    document = pypdfium2.PdfDocument(str(pdf))
    for number in pages:
        image = document[number - 1].render(scale=dpi / 72).to_pil()
        target = outdir / f"page-{number:0{width}d}.png"
        image.save(target)
        written.append(target)
    return written


def contact_sheets(images: list[Path], outdir: Path, thumb_width: int = 420) -> list[Path]:
    from PIL import Image, ImageDraw

    sheets = []
    per_sheet = SHEET_COLUMNS * SHEET_ROWS
    for start in range(0, len(images), per_sheet):
        group = images[start:start + per_sheet]
        thumbs = []
        for path in group:
            with Image.open(path) as image:
                ratio = thumb_width / image.width
                thumbs.append((path, image.convert("RGB").resize((thumb_width, int(image.height * ratio)))))
        cell_height = max(t.height for _, t in thumbs) + 24
        columns = min(SHEET_COLUMNS, len(thumbs))
        rows = (len(thumbs) + columns - 1) // columns
        sheet = Image.new("RGB", (columns * (thumb_width + 16) + 16, rows * (cell_height + 16) + 16), "#9a9a9a")
        draw = ImageDraw.Draw(sheet)
        for index, (path, thumb) in enumerate(thumbs):
            x = 16 + (index % columns) * (thumb_width + 16)
            y = 16 + (index // columns) * (cell_height + 16)
            sheet.paste(thumb, (x, y + 24))
            draw.text((x, y + 4), path.stem, fill="black")
        target = outdir / f"sheet-{start // per_sheet + 1}.png"
        sheet.save(target)
        sheets.append(target)
    return sheets


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("document")
    parser.add_argument("--out", help="folder for the pictures (default: <name>-pages beside the document)")
    parser.add_argument("--dpi", type=int, default=110, help="110 reads body text; 150 for small print")
    parser.add_argument("--pages", help="e.g. 1-3,7 (default: all)")
    args = parser.parse_args(argv)
    source = Path(args.document).resolve()
    outdir = Path(args.out) if args.out else source.with_name(f"{source.stem}-pages")
    with tempfile.TemporaryDirectory(prefix="render-") as scratch:
        try:
            pdf = to_pdf(source, Path(scratch))
            total = office_common.pdf_pages(pdf)
            images = render(pdf, outdir, args.dpi, page_range(args.pages, total))
            texts = office_common.pdf_page_texts(pdf)
        except office_common.OfficeUnavailable as exc:
            print(f"cannot render {source.name}: {exc}", file=sys.stderr)
            return 2
    sheets = contact_sheets(images, outdir)
    print(f"{total} pages; rendered {len(images)} into {outdir}")
    print("page map (lines of text on the page, and how it begins):")
    for number, text in enumerate(texts, start=1):
        lines = [line.strip() for line in text.splitlines() if line.strip()]
        print(f"  {number:3}  {len(lines):3} lines  {(lines[0] if lines else '(no text: blank, a picture or a scan)')[:70]}")
    for sheet in sheets:
        print(f"contact sheet: {sheet}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
