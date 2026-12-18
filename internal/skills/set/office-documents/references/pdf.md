# PDF

## Making one

The reliable path is to build the `.docx` (or `.pptx`, `.xlsx`) and convert it with LibreOffice:
`Report.save(path, pdf=True)`, or for any file

```python
import office_common
office_common.convert("out/report.docx", "pdf", "out")   # own profile per call; raises OfficeUnavailable with a reason
```

(the shell equivalent is `soffice --headless --convert-to pdf --outdir out out/report.docx`, which
fails silently when two conversions share a profile or `$HOME` is read-only — use the helper). The
fonts are embedded; Times New Roman and Arial come out as Liberation Serif and Sans, same metrics.

Without LibreOffice, a PDF straight from `reportlab` is the fallback. It needs a TrueType font with
Cyrillic registered by file — the built-in Helvetica/Times have no Cyrillic and print black boxes:

```python
from reportlab.lib.pagesizes import A4
from reportlab.lib.styles import getSampleStyleSheet
from reportlab.lib.units import cm
from reportlab.pdfbase import pdfmetrics
from reportlab.pdfbase.ttfonts import TTFont
from reportlab.platypus import Image, Paragraph, SimpleDocTemplate, Spacer, Table, TableStyle
import office_common

pdfmetrics.registerFont(TTFont("Serif", str(office_common.find_font("serif"))))
pdfmetrics.registerFont(TTFont("Serif-Bold", str(office_common.find_font("serif-bold"))))
styles = getSampleStyleSheet()
body = styles["BodyText"].clone("body", fontName="Serif", fontSize=12, leading=18, firstLineIndent=1.25 * cm)
story = [Paragraph("Отчёт", styles["Title"].clone("t", fontName="Serif-Bold")), Paragraph("Текст …", body)]
table = Table([["Год", "Выручка"], ["2024", "1 500"]], colWidths=[4 * cm, 4 * cm])
table.setStyle(TableStyle([("FONT", (0, 0), (-1, -1), "Serif"), ("GRID", (0, 0), (-1, -1), 0.5, "#999999")]))
story += [Spacer(1, 12), table, Image("out/growth.png", width=16 * cm, height=9 * cm)]
SimpleDocTemplate("out/report.pdf", pagesize=A4, leftMargin=3 * cm, rightMargin=1.5 * cm,
                  topMargin=2 * cm, bottomMargin=2 * cm).build(story)
```

## Reading one

- Text: `Read` with `pages: "3-5"`. In a script: `pdftotext -layout file.pdf -` (`-f 3 -l 5` for pages 3-5), or
  `pypdf.PdfReader(path).pages[i].extract_text()` without poppler. Both take under a second for a
  hundred pages. Do not install `pymupdf` for this: its current release pulls in ~200 MB.
- A page with almost no text is a scan: make pictures of the pages
  with `render_pages.py` and look at them with `Read`, a few at a time. Transcribe from what you
  see and check totals and sums you transcribe against each other. Long statements: ask for the pages
  you need, never the whole file.
- Page count and size: `office_check.py pdf file.pdf` (also lists the fonts and whether they are embedded).

## Changing one (pypdf)

```python
from pypdf import PdfReader, PdfWriter
writer = PdfWriter()
for path in ["title.pdf", "report.pdf", "appendix.pdf"]:
    writer.append(path)                                   # merge
writer.write("out/full.pdf")

reader = PdfReader("report.pdf")                          # split: pages 3-5 (0-based 2..4)
part = PdfWriter(); [part.add_page(reader.pages[i]) for i in range(2, 5)]; part.write("out/part.pdf")

stamp = PdfReader("stamp.pdf").pages[0]                   # a watermark or a stamp drawn with reportlab
for page in writer.pages:
    page.merge_page(stamp)
```

Rotate with `page.rotate(90)`; encrypt with `writer.encrypt("password")`. Scans that must become
searchable need OCR (tesseract), which this image does not carry — say so.
