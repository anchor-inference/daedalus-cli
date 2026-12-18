# Presentations

Build with `scripts/pptx_builder.py` (python-pptx underneath): 16:9 (33.867 × 19.05 cm), one font,
an accent colour, the title placed the same on every slide.

```python
from pptx_builder import Deck
deck = Deck(font="Arial", accent="1F4E79")
deck.title("Анализ финансового состояния", "Курсовая работа · 2026", notes="Представиться, тема")
deck.bullets("Задачи", ["Собрать отчётность", ("2023–2024 годы", 1), "Рассчитать коэффициенты"], notes="...")
deck.picture("Динамика выручки", "out/growth.png", caption="Рисунок 1 — Динамика выручки")
deck.chart("Структура активов", ["2023", "2024"], {"Активы": [326.0, 351.2]}, kind="column")
deck.table("Итоги", [["ROE", "19,1 %", "22,0 %"]], header=["Показатель", "2023", "2024"])
deck.save("out/deck.pptx")
```

- One idea per slide. `bullets` takes at most seven items and sizes text 26 → 22 → 18 pt with the
  amount; it refuses more rather than shrink below legibility. What does not fit goes into `notes=`
  (the speaker's text), which is where a defence speech belongs.
- Pictures are scaled to fit under the title, keeping proportions. Draw charts for slides with
  `charts.use(target="pptx", family="sans")` and `charts.figure("pptx")`: larger type, wider shape.
- `chart(...)` makes a native chart the reader can edit (its data is embedded); a matplotlib picture
  is fine when nobody will edit it.
- `table` takes up to ten rows; a longer table belongs in the document, with the slide showing the
  rows that matter.
- Editing someone's template: `Presentation("template.pptx")`, use its layouts
  (`[l.name for l in prs.slide_layouts]`) and fill placeholders by `idx`; then render and compare.

Check: `python3 work/office_check.py pptx out/deck.pptx` (word counts, shapes off the slide, empty
placeholders that show "Click to add text"), then `python3 work/render_pages.py out/deck.pptx` and
look at every slide yourself (`Read` on each picture) — text running out of its box is visible only on the picture.
