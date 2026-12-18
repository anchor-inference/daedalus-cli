---
name: webapp-testing
description: Use when a local web page or app has to be checked in a real browser - Playwright scripts, screenshots, clicks and forms, console logs.
---
# Web Application Testing

To test local web applications, write native Python Playwright scripts.

**Can you reach `BrowserOpen`?** Then look at the page with that tool and its companions: they open, click,
read the console and take pictures without a script. Write a script where the test is to be run again.

**Is Playwright there?** `python3 -c "import playwright"` says so. If not, ask the person before you
install it: `pip install playwright && playwright install chromium` in a virtual environment, which
downloads a browser of about 150 MB. In a project that has Playwright for Node already, use that one.
Write screenshots into a folder that is not committed (`qa/shots/`), then look at them with `Read`,
which shows you the picture.

**Helper Scripts Available**:
- `scripts/with_server.py` - Manages server lifecycle (supports multiple servers)

It lives in this skill's folder, whose absolute path is given with the skill: run it by that path,
since a command starts in the project. Run it with `--help` first; there is no need to read its source.

## Decision Tree: Choosing Your Approach

```
User task → Is it static HTML?
    ├─ Yes → Read HTML file directly to identify selectors
    │         ├─ Success → Write Playwright script using selectors
    │         └─ Fails/Incomplete → Treat as dynamic (below)
    │
    └─ No (dynamic webapp) → Is the server already running?
        ├─ No → Run: python scripts/with_server.py --help
        │        Then use the helper + write simplified Playwright script
        │
        └─ Yes → Reconnaissance-then-action:
            1. Navigate and wait for networkidle
            2. Take screenshot or inspect DOM
            3. Identify selectors from rendered state
            4. Execute actions with discovered selectors
```

## Example: Using with_server.py

To start a server, run `--help` first, then use the helper:

**Single server:**
```bash
python scripts/with_server.py --server "npm run dev" --port 5173 -- python your_automation.py
```

**Multiple servers (e.g., backend + frontend):**
```bash
python scripts/with_server.py \
  --server "cd backend && python server.py" --port 3000 \
  --server "cd frontend && npm run dev" --port 5173 \
  -- python your_automation.py
```

To create an automation script, include only Playwright logic (servers are managed automatically):
```python
from playwright.sync_api import sync_playwright

with sync_playwright() as p:
    browser = p.chromium.launch(headless=True) # Always launch chromium in headless mode
    page = browser.new_page()
    page.goto('http://localhost:5173') # Server already running and ready
    page.wait_for_load_state('networkidle') # CRITICAL: Wait for JS to execute
    # ... your automation logic
    browser.close()
```

## WebGL, three.js and other 3D pages

A headless browser often draws WebGL on the processor, whatever card the machine has. Check what draws
before you judge a frame rate, once per script:

```python
renderer = page.evaluate("""() => {
  const gl = document.createElement('canvas').getContext('webgl2') || document.createElement('canvas').getContext('webgl');
  if (!gl) return 'no WebGL';
  const info = gl.getExtension('WEBGL_debug_renderer_info');
  return info ? gl.getParameter(info.UNMASKED_RENDERER_WEBGL) : gl.getParameter(gl.RENDERER);
}""")
print('renderer:', renderer)   # "SwiftShader" or "llvmpipe" is the processor
```

With one of those two a frame rate says nothing about a visitor's machine: say so instead of reporting it.
`p.chromium.launch(args=["--use-angle=vulkan", "--ignore-gpu-blocklist"])` may reach the card on Linux.

**Test a heavy animation in two passes**, or every check waits on the scene:
1. One real WebGL check: load the page, wait for a couple of `requestAnimationFrame`s, read the renderer,
   check the canvas is not blank (a screenshot of the canvas, or `gl.readPixels` on a few points), and if it
   matters measure frames over three to five seconds. Once, not per check.
2. Everything else (layout, text, clicks, forms, responsive shots) with the animation skipped:
   `browser.new_context(reduced_motion="reduce")` when the page honours `prefers-reduced-motion` (build it
   to, a static frame is also what those visitors should get), or a switch of the page's own (`?static=1`
   that renders one frame and stops the loop). A screenshot of a still frame takes a moment; one of a
   running scene of many points on the processor took minutes.

## Reconnaissance-Then-Action Pattern

1. **Inspect rendered DOM**:
   ```python
   page.screenshot(path='qa/shots/inspect.png', full_page=True)
   content = page.content()
   page.locator('button').all()
   ```

2. **Identify selectors** from inspection results

3. **Execute actions** using discovered selectors

## Common Pitfall

❌ **Don't** inspect the DOM before waiting for `networkidle` on dynamic apps
✅ **Do** wait for `page.wait_for_load_state('networkidle')` before inspection

## Best Practices

- **Use bundled scripts as black boxes** - To accomplish a task, consider whether one of the scripts available in `scripts/` can help. These scripts handle common, complex workflows reliably without cluttering the context window. Use `--help` to see usage, then invoke directly.
- Use `sync_playwright()` for synchronous scripts
- Picture one section with `page.locator('#pricing').screenshot(path=...)` or the whole page with
  `full_page=True`: a viewport shot cuts the section at the fold
- Always close the browser when done
- Use descriptive selectors: `text=`, `role=`, CSS selectors, or IDs
- Add appropriate waits: `page.wait_for_selector()` or `page.wait_for_timeout()`

## Reference Files

- **examples/** - Examples showing common patterns:
  - `element_discovery.py` - Discovering buttons, links, and inputs on a page
  - `static_html_automation.py` - Using file:// URLs for local HTML
  - `console_logging.py` - Capturing console logs during automation
