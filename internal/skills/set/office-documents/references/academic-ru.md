# Russian academic formatting

The `academic-ru` preset follows GOST 7.32-2017 (the report on research work, which most
universities point to for coursework and theses) and GOST R 7.0.100-2018 for the sources. **The
department's methodological guide wins wherever it says otherwise** — read it first and override the
preset's keys (`Report(margins_mm=(20, 10, 20, 20), ...)`); write down which rules came from it.

| rule | preset value | key |
|---|---|---|
| page | A4 portrait | — |
| margins (top, right, bottom, left) | 20, 15, 20, 30 mm (guides often say right 10 or 15) | `margins_mm` |
| font | Times New Roman 14 pt (Liberation Serif, its metric twin, renders it on Linux) | `font`, `size` |
| line spacing | 1.5 | `line_spacing` |
| first-line indent | 1.25 cm | `first_line_indent_cm` |
| alignment | justified | `justify` |
| page numbers | Arabic, bottom centre, title page counted but not numbered | — |
| structural headings | ВВЕДЕНИЕ, ЗАКЛЮЧЕНИЕ, СПИСОК ИСПОЛЬЗОВАННЫХ ИСТОЧНИКОВ, ПРИЛОЖЕНИЕ А: centred, capitals, bold, no number — `heading(..., structural=True)` | — |
| section headings | `1 Название` (no full stop after the number or the title), bold, with the paragraph indent; each chapter on a new page | `numbered_headings`, `heading_page_break` |
| tables | `Таблица 1 — Название` above, left, no indent; numbering through the document; `Продолжение таблицы 1` over a part moved to the next page (automatic) | `table_word` |
| figures | `Рисунок 1 — Название` below, centred | `figure_word` |
| formulas | centred, number `(1)` at the right edge; "где" and the symbols explained on the next line without a colon; in text "по формуле (1)" — write `по формуле ({eq:label})` | — |
| table text | 12 pt is allowed and usual | `table_font_size` |
| references in text | `[1]`, `[1, с. 45]`, `[2; 5]` per guide; numbered in order of first citation | — |
| appendices | ПРИЛОЖЕНИЕ А, Б, В ... (letters without Ё, З, Й, О, Ч, Ъ, Ы, Ь) | — |

Typical parts of a coursework in order: title page, (реферат when asked: number of pages, figures,
tables, sources, keywords), СОДЕРЖАНИЕ, ВВЕДЕНИЕ (relevance, aim, tasks, object, subject, methods),
two or three chapters each ending with conclusions, ЗАКЛЮЧЕНИЕ (answers each task of the
introduction), СПИСОК ИСПОЛЬЗОВАННЫХ ИСТОЧНИКОВ, ПРИЛОЖЕНИЯ. Typical volume: 25-40 pages; budget it
(SKILL.md, step 3). Numbers in a реферат (pages, figures, tables, sources) come from the built
document: build once, read the counts from `save`'s result and `office_check.py`, then write them.

## Sources, GOST R 7.0.100-2018

Patterns (keep the spaced dashes and colons; access date = the day you actually looked):

- Book, one to three authors: `Иванов, И. И. Финансовый анализ : учебник / И. И. Иванов, П. П. Петров. — 3-е изд. — Москва : Юрайт, 2023. — 320 с. — ISBN 978-5-...`
- Article: `Сидоров, С. С. Название статьи / С. С. Сидоров // Финансы и кредит. — 2024. — Т. 30, № 2. — С. 15–27.`
- Law: `Об организации страхового дела в Российской Федерации : Закон РФ от 27.11.1992 № 4015-1 (ред. от ...). — Текст : электронный // КонсультантПлюс : [сайт]. — URL: http://www.consultant.ru/... (дата обращения: 29.11.2026).`
- Web page: `Название страницы. — Текст : электронный // Название сайта : [сайт]. — 2025. — URL: https://... (дата обращения: 29.11.2026).`
- Annual report / statements: `Годовой отчёт ПАО «...» за 2024 год. — Москва, 2025. — 180 с. — URL: ... (дата обращения: ...).`

Never invent a source, an author, a page or an ISBN. A source you found only in search results is
cited without page numbers; say in the answer which sources the person should check.
