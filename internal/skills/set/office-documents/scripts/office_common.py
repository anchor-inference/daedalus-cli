"""What the other helpers share: finding LibreOffice and a font, and converting through LibreOffice.

Every function here degrades instead of failing deep inside a build: ``soffice()`` answers ``None``
when LibreOffice is not installed, and ``convert()`` raises ``OfficeUnavailable`` with a sentence the
agent can repeat to the person. Only the standard library is used, so this module imports anywhere.
"""

from __future__ import annotations

import os
import shutil
import subprocess
import tempfile
from pathlib import Path

CONVERT_TIMEOUT = 240
"""Seconds for one LibreOffice conversion. A 40-page document takes 10-20 s on a loaded machine; the
first start after an install builds a profile and takes longer."""


class OfficeUnavailable(RuntimeError):
    """LibreOffice is not installed, or it ran and produced nothing."""


def soffice() -> str | None:
    """The LibreOffice binary, or ``None``. ``OFFICE_SOFFICE`` overrides the search."""
    override = os.environ.get("OFFICE_SOFFICE")
    if override:
        return override if Path(override).exists() else None
    for name in ("soffice", "libreoffice"):
        found = shutil.which(name)
        if found:
            return found
    for candidate in (
        "/usr/lib/libreoffice/program/soffice",
        "/opt/libreoffice/program/soffice",
        "/Applications/LibreOffice.app/Contents/MacOS/soffice",
        r"C:\Program Files\LibreOffice\program\soffice.exe",
    ):
        if Path(candidate).exists():
            return candidate
    return None


def convert(source: str | Path, target_format: str, outdir: str | Path | None = None) -> Path:
    """Convert ``source`` with LibreOffice headless and return the written file.

    ``target_format`` is what ``--convert-to`` takes: ``pdf``, ``docx``, ``xlsx``, ``png``... Each call
    gets a profile of its own in a temporary directory: the default profile lives in ``$HOME``, which a
    sandbox may mount read-only, and two conversions sharing one profile wait on each other's lock or
    exit silently with nothing written."""
    binary = soffice()
    if binary is None:
        raise OfficeUnavailable(
            "LibreOffice is not installed here, so nothing can be converted or rendered. "
            "Say so to the person; the file itself is still valid."
        )
    source = Path(source).resolve()
    outdir = Path(outdir or source.parent).resolve()
    outdir.mkdir(parents=True, exist_ok=True)
    extension = target_format.split(":", 1)[0]
    with tempfile.TemporaryDirectory(prefix="lo-profile-") as profile:
        command = [
            binary, "--headless", "--norestore", "--nolockcheck", "--nodefault",
            f"-env:UserInstallation={Path(profile).as_uri()}",
            "--convert-to", target_format, "--outdir", str(outdir), str(source),
        ]
        try:
            done = subprocess.run(command, capture_output=True, text=True, timeout=CONVERT_TIMEOUT)
        except subprocess.TimeoutExpired as exc:
            raise OfficeUnavailable(f"LibreOffice did not finish converting {source.name} in {CONVERT_TIMEOUT} s") from exc
    written = outdir / f"{source.stem}.{extension}"
    if not written.is_file():
        raise OfficeUnavailable(
            f"LibreOffice wrote no {extension} for {source.name} (exit {done.returncode}): "
            f"{(done.stderr or done.stdout).strip()[:400]}"
        )
    return written


FONT_FILES = {
    # Liberation Serif and Sans have the metrics of Times New Roman and Arial, so a page laid out for
    # those breaks at the same places, and they carry Cyrillic. DejaVu is the fallback almost every
    # Linux has; it is wider, so text set in it runs longer.
    "serif": ["LiberationSerif-Regular.ttf", "Times New Roman.ttf", "times.ttf", "DejaVuSerif.ttf", "PTSerif-Regular.ttf"],
    "serif-bold": ["LiberationSerif-Bold.ttf", "Times New Roman Bold.ttf", "timesbd.ttf", "DejaVuSerif-Bold.ttf"],
    "sans": ["LiberationSans-Regular.ttf", "Arial.ttf", "arial.ttf", "DejaVuSans.ttf"],
    "sans-bold": ["LiberationSans-Bold.ttf", "Arial Bold.ttf", "arialbd.ttf", "DejaVuSans-Bold.ttf"],
}
FONT_DIRS = [
    "/usr/share/fonts", "/usr/local/share/fonts", str(Path.home() / ".fonts"),
    str(Path.home() / ".local/share/fonts"), "/Library/Fonts", "/System/Library/Fonts", r"C:\Windows\Fonts",
]


def find_font(kind: str = "serif") -> Path | None:
    """A TrueType file with Cyrillic for ``kind`` (``serif``, ``serif-bold``, ``sans``, ``sans-bold``)."""
    wanted = FONT_FILES[kind]
    found: dict[str, Path] = {}
    for root in FONT_DIRS:
        if not Path(root).is_dir():
            continue
        for path in Path(root).rglob("*.tt[fc]"):
            if path.name in wanted and path.name not in found:
                found[path.name] = path
    for name in wanted:
        if name in found:
            return found[name]
    return None


def pdf_pages(pdf: str | Path) -> int:
    from pypdf import PdfReader

    return len(PdfReader(str(pdf)).pages)


def pdf_page_texts(pdf: str | Path) -> list[str]:
    """The text of each page. ``pdftotext`` keeps words in reading order better than pypdf, so it is
    tried first; pypdf is the fallback that needs no program."""
    pdf = Path(pdf)
    if shutil.which("pdftotext"):
        done = subprocess.run(["pdftotext", "-layout", str(pdf), "-"], capture_output=True, text=True, timeout=120)
        if done.returncode == 0:
            pages = done.stdout.split("\f")
            if pages and not pages[-1].strip():
                pages = pages[:-1]
            return pages
    from pypdf import PdfReader

    return [page.extract_text() or "" for page in PdfReader(str(pdf)).pages]
