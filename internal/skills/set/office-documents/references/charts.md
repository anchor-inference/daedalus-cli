# Charts for documents

`scripts/charts.py` sets matplotlib up for a page: a font with Cyrillic found by file (Liberation
Serif for a Times New Roman document, Liberation Sans for slides, DejaVu as the fallback), sizes in
centimetres at the size the picture is placed, 200 dpi, a palette that survives greyscale printing,
and no font-cache warnings in a read-only home.

```python
import charts, data
charts.use(target="docx")                       # pptx: charts.use("pptx", family="sans")
fig, ax = charts.figure("docx")                 # 16 x 9 cm; "docx-half" 8 x 6; or (w_cm, h_cm)
ax.plot(data.YEARS, data.REVENUE, marker="o", label="Выручка")
ax.plot(data.YEARS, data.COSTS, marker="s", label="Расходы")
ax.set_xlabel("Год"); ax.set_ylabel("млн руб.")
ax.set_xticks(data.YEARS)                       # years as labels, not 2 022,5
charts.decimal_comma(ax, decimals=0)            # 1 500 / 2,5 on the axis, as Russian text writes them
charts.legend_below(ax)                         # under the plot: "best" still covers data
charts.save(fig, "out/revenue.png")             # then doc.figure("out/revenue.png", "Динамика выручки и расходов")
```

- **No `ax.set_title`**: the caption under the figure is its title.
- Axis labels name the unit ("млн руб.", "%"), not just the quantity.
- Draw at the size it is placed (`figure("docx")` matches `Report.figure`'s default width); a chart
  drawn large and shrunk has unreadable ticks.
- Bars start at zero; a line may not, but then say so in the text.
- One chart = one message; more than five series or a pie with more than six slices does not read.
- The data comes from the same `data.py` the tables and the workbook read, never retyped.
- Look at the PNG yourself with `Read` ("are all labels legible, letters beyond Latin rendered, nothing clipped?")
  before it goes into the document.
- When the assignment wants the charts in Excel, see `xlsx.md` (native charts).
