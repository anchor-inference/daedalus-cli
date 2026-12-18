"""A 16:9 deck from Python calls, with text sized to fit its box.

    from pptx_builder import Deck
    deck = Deck()                                         # 33.867 x 19.05 cm, the blank template's layouts
    deck.title("Курсовая работа", "Анализ рынка, 2026")
    deck.bullets("Цели работы", ["Оценить рынок", "Построить модель"], notes="Что сказать вслух")
    deck.picture("Рост выручки", "growth.png", caption="Рисунок 1 — Рост выручки")
    deck.table("Итоги", [["2024", "1,5"]], header=["Год", "Рост, %"])
    deck.chart("Выручка", ["2022", "2023"], {"Выручка": [1.2, 1.8]}, kind="column")
    deck.save("deck.pptx")

The template is python-pptx's own blank one, so its theme fonts are Calibri; ``font`` replaces them
on every text this module writes. A slide holds one idea: about six bullets of up to a dozen words;
``bullets`` refuses more than ``MAX_BULLETS`` rather than shrink them below legibility.
"""

from __future__ import annotations

from pathlib import Path
from typing import Any

from pptx import Presentation
from pptx.chart.data import CategoryChartData
from pptx.dml.color import RGBColor
from pptx.enum.chart import XL_CHART_TYPE, XL_LEGEND_POSITION
from pptx.enum.text import MSO_ANCHOR, PP_ALIGN
from pptx.util import Cm, Pt

MAX_BULLETS = 7
WIDTH_CM, HEIGHT_CM = 33.867, 19.05
MARGIN_CM = 1.5
LAYOUT_TITLE, LAYOUT_TITLE_ONLY, LAYOUT_BLANK = 0, 5, 6
CHARTS = {"column": XL_CHART_TYPE.COLUMN_CLUSTERED, "bar": XL_CHART_TYPE.BAR_CLUSTERED,
          "line": XL_CHART_TYPE.LINE_MARKERS, "pie": XL_CHART_TYPE.PIE}


class Deck:
    def __init__(self, font: str = "Arial", accent: str = "1F4E79") -> None:
        self.prs = Presentation()
        self.prs.slide_width, self.prs.slide_height = Cm(WIDTH_CM), Cm(HEIGHT_CM)
        self.font = font
        self.accent = RGBColor.from_string(accent)

    def _style(self, frame: Any, size: float, bold: bool = False, color: RGBColor | None = None,
               align: Any = None) -> None:
        for paragraph in frame.paragraphs:
            if align is not None:
                paragraph.alignment = align
            for run in paragraph.runs:
                run.font.name, run.font.size, run.font.bold = self.font, Pt(size), bold
                if color is not None:
                    run.font.color.rgb = color

    def _title(self, slide: Any, text: str) -> None:
        shape = slide.shapes.title
        shape.left, shape.top = Cm(MARGIN_CM), Cm(0.8)
        shape.width, shape.height = Cm(WIDTH_CM - 2 * MARGIN_CM), Cm(2.6)
        shape.text_frame.text = text
        shape.text_frame.word_wrap = True
        shape.text_frame.vertical_anchor = MSO_ANCHOR.MIDDLE
        self._style(shape.text_frame, 32 if len(text) <= 45 else 26, bold=True, color=self.accent, align=PP_ALIGN.LEFT)

    def _notes(self, slide: Any, notes: str | None) -> None:
        if notes:
            slide.notes_slide.notes_text_frame.text = notes

    def _slide(self, title: str, notes: str | None) -> Any:
        slide = self.prs.slides.add_slide(self.prs.slide_layouts[LAYOUT_TITLE_ONLY])
        self._title(slide, title)
        self._notes(slide, notes)
        return slide

    def _body_box(self) -> tuple[Any, Any, Any, Any]:
        return Cm(MARGIN_CM), Cm(3.8), Cm(WIDTH_CM - 2 * MARGIN_CM), Cm(HEIGHT_CM - 3.8 - 1.2)

    def title(self, title: str, subtitle: str = "", notes: str | None = None) -> Any:
        slide = self.prs.slides.add_slide(self.prs.slide_layouts[LAYOUT_TITLE])
        heading, sub = slide.shapes.title, slide.placeholders[1]
        for shape, top, height in ((heading, 5.5, 4.5), (sub, 10.5, 3.5)):
            shape.left, shape.width = Cm(MARGIN_CM), Cm(WIDTH_CM - 2 * MARGIN_CM)
            shape.top, shape.height = Cm(top), Cm(height)
        heading.text_frame.text = title
        heading.text_frame.word_wrap = True
        self._style(heading.text_frame, 40 if len(title) <= 40 else 32, bold=True, color=self.accent)
        if subtitle:
            sub.text_frame.text = subtitle
            self._style(sub.text_frame, 22)
        else:
            sub._element.getparent().remove(sub._element)  # an empty placeholder shows "Click to add subtitle"
        self._notes(slide, notes)
        return slide

    def bullets(self, title: str, items: list[str | tuple[str, int]], notes: str | None = None) -> Any:
        """Bullets; an item ``(text, 1)`` is indented one level. Size steps down with the amount of text
        and never goes below 18 pt; past ``MAX_BULLETS`` it raises instead, because a slide that needs
        smaller type needs splitting."""
        if len(items) > MAX_BULLETS:
            raise ValueError(f"{len(items)} bullets on one slide; split it (at most {MAX_BULLETS})")
        slide = self._slide(title, notes)
        box = slide.shapes.add_textbox(*self._body_box())
        frame = box.text_frame
        frame.word_wrap = True
        words = sum(len((i if isinstance(i, str) else i[0]).split()) for i in items)
        size = 26 if words <= 40 else 22 if words <= 70 else 18
        for index, item in enumerate(items):
            text, level = (item, 0) if isinstance(item, str) else item
            paragraph = frame.paragraphs[0] if index == 0 else frame.add_paragraph()
            paragraph.text = ("• " if level == 0 else "– ") + text
            paragraph.level = level
            paragraph.space_after = Pt(10)
            for run in paragraph.runs:
                run.font.name, run.font.size = self.font, Pt(size - 4 * level)
        return slide

    def picture(self, title: str, image: str | Path, caption: str | None = None, notes: str | None = None) -> Any:
        """A picture scaled to fit below the title, centred, keeping its proportions."""
        from PIL import Image

        slide = self._slide(title, notes)
        left, top, width, height = self._body_box()
        if caption:
            height -= Cm(1.2)
        with Image.open(image) as img:
            ratio = img.width / img.height
        if width / height > ratio:
            pic_h, pic_w = height, int(height * ratio)
        else:
            pic_w, pic_h = width, int(width / ratio)
        slide.shapes.add_picture(str(image), left + (width - pic_w) // 2, top, pic_w, pic_h)
        if caption:
            box = slide.shapes.add_textbox(left, top + pic_h + Cm(0.2), width, Cm(1.0))
            box.text_frame.text = caption
            self._style(box.text_frame, 16, align=PP_ALIGN.CENTER)
        return slide

    def table(self, title: str, rows: list[list[Any]], header: list[str], notes: str | None = None) -> Any:
        if len(rows) > 10:
            raise ValueError(f"{len(rows)} rows on one slide; show the ten that matter or put the table in a document")
        slide = self._slide(title, notes)
        left, top, width, _ = self._body_box()
        shape = slide.shapes.add_table(len(rows) + 1, len(header), left, top, width, Cm(1.1 * (len(rows) + 1)))
        table = shape.table
        for column, text in enumerate(header):
            table.cell(0, column).text = str(text)
        for r, values in enumerate(rows, start=1):
            for column, value in enumerate(values):
                table.cell(r, column).text = str(value)
        for r in range(len(rows) + 1):
            for column in range(len(header)):
                self._style(table.cell(r, column).text_frame, 18, bold=(r == 0))
        return slide

    def chart(self, title: str, categories: list[str], series: dict[str, list[float]], kind: str = "column",
              notes: str | None = None, number_format: str = "0.0") -> Any:
        """A native chart (editable in PowerPoint, its data embedded as a small workbook)."""
        slide = self._slide(title, notes)
        data = CategoryChartData()
        data.categories = categories
        for name, values in series.items():
            data.add_series(name, values)
        graphic = slide.shapes.add_chart(CHARTS[kind], *self._body_box(), data)
        chart = graphic.chart
        chart.font.name, chart.font.size = self.font, Pt(16)
        chart.has_title = False  # the slide's title already says it; a single series would repeat its name
        chart.has_legend = len(series) > 1 or kind == "pie"
        if chart.has_legend:
            chart.legend.position, chart.legend.include_in_layout = XL_LEGEND_POSITION.BOTTOM, False
        if kind != "pie":
            chart.value_axis.tick_labels.number_format = number_format
            chart.value_axis.tick_labels.number_format_is_linked = False
            chart.value_axis.has_major_gridlines = True
        return slide

    def save(self, path: str | Path) -> Path:
        path = Path(path)
        self.prs.save(path)
        return path
