# Spreadsheets

Write with `openpyxl`. When the reader is meant to follow or check the calculation (coursework,
a budget, a model), every derived number is a **formula** over input cells, never a number computed
in Python and pasted: `ws["D5"] = "=B5/C5"`, not `ws["D5"] = 0.35`. Pasted numbers are right only
for raw input data, and they belong on their own sheet or in a marked block.

## Layout that reads

```python
from openpyxl import Workbook
from openpyxl.styles import Alignment, Border, Font, NamedStyle, PatternFill, Side
from openpyxl.utils import get_column_letter

wb = Workbook()
data = wb.active; data.title = "Исходные данные"         # inputs
calc = wb.create_sheet("Расчёт")                           # formulas only
thin = Side(style="thin", color="999999")
header = NamedStyle(name="header", font=Font(bold=True), fill=PatternFill("solid", fgColor="D9E1F2"),
                    alignment=Alignment(horizontal="center", vertical="center", wrap_text=True),
                    border=Border(top=thin, bottom=thin, left=thin, right=thin))
wb.add_named_style(header)
for cell in data[1]: cell.style = "header"
data.freeze_panes = "B2"                                   # headers and the first column stay in view
data.column_dimensions["A"].width = 38                     # in characters; nothing sizes itself
for column in range(2, 8): data.column_dimensions[get_column_letter(column)].width = 14
calc["B5"].number_format = "#,##0.00"                      # money; "0.0%" for shares stored as 0.153
```

- Cross-sheet references quote names with spaces: `='Исходные данные'!B5`.
- Number formats are not inferred: set one on every formula cell (`#,##0`, `0.00`, `0.0%`, `DD.MM.YYYY`).
  Excel shows them in the reader's locale (a decimal comma in Russian Excel) — do not write numbers as text.
- Merged cells: avoid them in data ranges (sorting, filters and formulas break on them). For a title over
  a table use `Alignment(horizontal="centerContinuous")` across the cells instead. If you must merge,
  write only the top-left cell.
- Functions: stay with ones both Excel and LibreOffice compute — `SUM`, `AVERAGE`, `IF`, `IFERROR`,
  `SUMIF(S)`, `COUNTIF(S)`, `INDEX`/`MATCH`, `ROUND`, `SUMPRODUCT`, `NPV`, `IRR`, `PMT`. Not `XLOOKUP`,
  `FILTER`, `UNIQUE`, `SORT`, `LET`, `SEQUENCE`: LibreOffice cannot check them and an openpyxl file
  cannot spill them.
- Formula text is English with commas, whatever the reader's locale: `=ROUND(B2/C2, 2)`.
- Write two or three formulas, run the check, see the values you expect, then fill the grid; a wrong
  row offset computes cleanly and is wrong everywhere.
- Guard divisions that can be zero: `=IF(C5=0, "", B5/C5)`.

## Native Excel charts

When the assignment says "в Excel" or the reader will change the data, the chart is an Excel chart
that reads the cells, not a picture:

```python
from openpyxl.chart import BarChart, LineChart, Reference
chart = BarChart()                      # LineChart, PieChart, ScatterChart ...
chart.title = "Выручка, млн руб."
chart.y_axis.title = "млн руб."; chart.x_axis.title = "Год"
chart.add_data(Reference(calc, min_col=2, min_row=1, max_row=6), titles_from_data=True)
chart.set_categories(Reference(calc, min_col=1, min_row=2, max_row=6))
chart.width, chart.height = 16, 9       # centimetres
chart.x_axis.delete = chart.y_axis.delete = False   # or some Excel versions draw no axes
chart.legend.position = "b"
calc.add_chart(chart, "H2")
```

A matplotlib picture is fine for a chart that only illustrates a Word document; the same data then
feeds both (`data.py`), so the picture and the workbook never disagree. When a document needs the
chart and the assignment wants it from Excel, make the Excel chart and ALSO draw the same series with
`charts.py` for the Word file, and say so.

## Recompute, check, store, attach

openpyxl stores formulas without results. Excel on a desktop computes them on opening; a phone, a
chat preview or Quick Look shows stored results only and finds empty cells.

```
python3 work/office_check.py xlsx out/book.xlsx      # recomputes a copy, lists results and errors
python3 work/office_check.py recalc out/book.xlsx    # LAST: stores the results in out/book.xlsx
```

`recalc` keeps charts (it refuses if LibreOffice's copy lost one) and re-checks the stored file.
Attach exactly that path. `render_pages.py book.xlsx` shows the sheets as they would print: a
chart cut across two pictures is a print-layout matter (`ws.page_setup.orientation = "landscape"`,
`ws.page_setup.fitToWidth = 1` with `ws.sheet_properties.pageSetUpPr.fitToPage = True` when the
workbook will be printed), not a broken chart. Without LibreOffice the results cannot be stored: set
`wb.calculation.fullCalcOnLoad = True` before saving and tell the person the file computes in Excel
but looks empty in previews. Reading values back yourself: `load_workbook(path, data_only=True)` —
and never save a workbook opened that way, it replaces every formula with its value.
