---
name: office-documents
description: Use when the result is a Word, Excel, PowerPoint or PDF file or a chart in one, or text is needed from one (.docx .xlsx .pptx .pdf).
---
# Office documents

A document is built by a Python script you keep, from text kept in data files, with the helpers in
`scripts/`, and it is not finished until its pages have been rendered and looked at and the file
you attach is the one you checked. This page is the method; the format pages hold the detail:

| making | read |
|---|---|
| a Word document, a report, a coursework | `references/docx.md`; for Russian university work also `references/academic-ru.md` |
| a spreadsheet, calculations, Excel charts | `references/xlsx.md` |
| a presentation | `references/pptx.md` |
| a PDF, or reading one | `references/pdf.md` |
| a chart to put in any of them | `references/charts.md` |

`Read` shows the text of a PDF and any picture; it does not open the other formats. To get text out of
those, read them with the Python library that writes them, or convert them to PDF first.

## Procedure

1. **Know the machine, once.** `python3 <skill>/scripts/office_check.py env` names what is installed:
   the libraries, LibreOffice, poppler, fonts with Cyrillic. Run scripts with that same `python3`.
   Do not add these libraries to the person's project. If one is missing, the report prints the `uv run
   --no-project --with ...` command that runs your script with it and leaves every environment alone;
   without `uv`, use a virtual environment in the work folder. LibreOffice missing means no PDF
   conversion, no recalculation and no page pictures: say so, and ask before you install it.
2. **Make a folder and copy the helpers into it** — the deliverable must rebuild after this session:
   `mkdir -p work && cp <skill>/scripts/*.py work/` (`<skill>` is this skill's folder, given with it).
3. **Budget before writing.** When the assignment limits pages (or slides), write the budget down
   first: pages per section, summing to two pages under the limit (LibreOffice and Word break pages a
   little differently). At 14 pt with 1.5 spacing a full A4 page is about 1 800 characters with spaces
   (~250 words); a table of 10 rows or a chart with its caption is about half a page. Writing past the
   budget and cutting afterwards costs many rebuilds.
4. **Write the generator in small files, never one giant write.** One output is capped; a build script
   holding a whole coursework is lost entirely when it hits the cap. Put the text in data files of
   ~15 KB at most each (`text/01-intro.md`, `text/02-theory.md`, or Python modules `part1.py`...),
   numbers in `data.py` or a CSV, and keep `build.py` short: it reads them and calls the helpers.
   Change a document by editing its sources and rebuilding, never by patching the `.docx`.
5. **Build, then look at where things landed.** `docx_builder.Report.save(..., pdf=True)` prints a
   page map (which page each heading is on) and fills the contents' page numbers. For any file,
   `python3 work/render_pages.py out/report.docx` writes a picture per page, contact sheets and a page
   map of lines per page. Compare the page map with the budget and cut the section that is over.
6. **Check** with the section below until it is clean.
7. **Hand over**: say where each checked file is, what it is, how many pages it has, and anything you could not do here
   (no LibreOffice: no PDF and no stored formula results; pagination measured in LibreOffice).

Dates you write are today's: the date of access in a bibliography entry, the year on a title page.

## Checks

Run every one that applies; each exits 0 when clean and 1 with `PROBLEM:` lines.

- `python3 work/office_check.py docx out/report.docx` — heading counts by level (the contents and
  the navigation pane come from them), tables, pictures, a contents field, leftover `{fig:...}`,
  `TODO` or `Lorem ipsum`.
- `python3 work/office_check.py xlsx out/book.xlsx` — recomputes a copy in LibreOffice and lists
  every formula's result and every error (`#REF!`, `#DIV/0!`, `#NAME?`...) by cell. Then, last,
  `python3 work/office_check.py recalc out/book.xlsx` stores the results in the file itself: the
  attached workbook must be that file, or it shows empty cells on a phone and in previews.
- `python3 work/office_check.py pptx out/deck.pptx` — 16:9, a title per slide, word count per slide,
  shapes off the slide, empty placeholders, notes.
- `python3 work/office_check.py pdf out/report.pdf` — pages, size, fonts embedded, text present.
- **Look at the pages.** `render_pages.py` writes `page-NN.png` (110 dpi) and `sheet-N.png`. Use the
  sheets only for layout — blank or half-empty pages, a table or figure pushed away from its text,
  a page count against the limit. To check what a page says, read the page map or `Read` the PDF
  by pages; to check how it looks, `Read` one `page-NN.png`, which shows you the picture. Ask yourself concrete questions ("is the table's header repeated
  and are its borders complete?", "is every letter of the chart drawn?"). Never judge
  text by a strip of thumbnails. Look at least at the title page, the
  contents, one page of each kind (text, table, figure, formula) and the last page.
- Against the assignment: every required section, table and figure present; the page limit kept with
  a margin; every source cited and every citation in the list (the builder warns); names of
  people and places only where the person gave them, never guessed.
