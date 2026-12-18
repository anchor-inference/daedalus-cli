"""Charts for documents and slides with matplotlib: Cyrillic that renders, sizes that fit the page.

    import charts
    charts.use(target="docx")                 # or "pptx"
    fig, ax = charts.figure()                 # the text width of an A4 page with academic margins
    ax.bar(years, revenue, color=charts.PALETTE[0])
    ax.set_xlabel("Год"); ax.set_ylabel("Выручка, млн руб.")
    charts.save(fig, "growth.png")            # 200 dpi PNG for Word; .svg or .pdf also work

No title on the axes: the caption under the picture is the title (``Рисунок 1 — ...``), and both at
once say the same thing twice. Every number on a chart comes from the data the document cites.
"""

from __future__ import annotations

import os
import tempfile
from pathlib import Path

# matplotlib keeps its font cache under ~/.config, which the sandbox mounts read-only: it then warns
# on every run and rebuilds the cache in a fresh temporary folder each time. One shared folder per
# machine keeps the cache between runs.
if not os.access(os.path.expanduser("~/.config"), os.W_OK) and "MPLCONFIGDIR" not in os.environ:
    os.environ["MPLCONFIGDIR"] = os.path.join(tempfile.gettempdir(), "matplotlib-office")

import matplotlib  # noqa: E402 — must follow the cache folder choice

matplotlib.use("Agg")  # no display in a sandbox; the default backend may try one and fail
import matplotlib.pyplot as plt  # noqa: E402 — must follow the backend choice
import office_common  # noqa: E402
from matplotlib import font_manager  # noqa: E402

CM = 1 / 2.54
SIZES = {
    # width, height in centimetres at the size the picture is placed: drawn at the final size, the
    # tick labels print at the font size asked for instead of shrinking with the picture.
    "docx": (16.0, 9.0),
    "docx-half": (8.0, 6.0),
    "pptx": (25.0, 13.0),
}
PALETTE = ["#1f4e79", "#c55a11", "#548235", "#7f6000", "#7030a0", "#2e75b6", "#a5a5a5"]
"""Dark enough to print in greyscale and to tell apart; the first is the series that matters."""


def _register(kind: str) -> str | None:
    path = office_common.find_font(kind)
    if path is None:
        return None
    font_manager.fontManager.addfont(str(path))
    return font_manager.FontProperties(fname=str(path)).get_name()


def use(target: str = "docx", family: str = "serif") -> str:
    """Set the style for ``target`` (``docx`` or ``pptx``). Returns the font family in use.

    ``serif`` matches a Times New Roman document (Liberation Serif has its metrics and Cyrillic);
    ``sans`` suits slides. A font found by file is registered explicitly: matplotlib's own default,
    DejaVu Sans, has Cyrillic too, so the fallback is still readable, only in a different face."""
    name = _register(family) or "DejaVu Sans"
    _register(f"{family}-bold")
    size = 12 if target.startswith("docx") else 16
    matplotlib.rcParams.update({
        "font.family": name,
        "font.size": size,
        "axes.titlesize": size,
        "axes.labelsize": size,
        "xtick.labelsize": size - 1,
        "ytick.labelsize": size - 1,
        "legend.fontsize": size - 1,
        "axes.prop_cycle": matplotlib.cycler(color=PALETTE),
        "axes.spines.top": False,
        "axes.spines.right": False,
        "axes.grid": True,
        "grid.alpha": 0.3,
        "axes.axisbelow": True,
        "figure.dpi": 100,
        "savefig.dpi": 200,
        "savefig.bbox": "tight",
        "axes.formatter.use_locale": False,
        "axes.unicode_minus": True,
    })
    return name


def figure(size: str | tuple[float, float] = "docx", **kwargs):
    """A figure at a named size from ``SIZES`` or ``(width_cm, height_cm)``."""
    width, height = SIZES[size] if isinstance(size, str) else size
    return plt.subplots(figsize=(width * CM, height * CM), layout="constrained", **kwargs)


def decimal_comma(ax, axis: str = "y", decimals: int = 0) -> None:
    """Show tick numbers with a decimal comma and a space between thousands, as Russian text does."""
    from matplotlib.ticker import FuncFormatter

    def fmt(value, _position):
        return f"{value:,.{decimals}f}".replace(",", " ").replace(".", ",")

    (ax.yaxis if axis == "y" else ax.xaxis).set_major_formatter(FuncFormatter(fmt))


def legend_below(ax, columns: int | None = None) -> None:
    """The legend under the plot instead of over it: matplotlib's "best" place still covers a bar
    or a line end whenever the data fills the corners, which on a small chart it usually does."""
    handles, labels = ax.get_legend_handles_labels()
    ax.legend(handles, labels, loc="upper center", bbox_to_anchor=(0.5, -0.18), ncol=columns or min(len(labels), 3),
              frameon=False)


def save(fig, path: str | Path) -> Path:
    path = Path(path)
    fig.savefig(path)
    plt.close(fig)
    return path
