"""Render a portable chart from the benchmark measurements."""

from html import escape

TITLES = {
    "static": (
        "Static command lookup",
        "Recognize hits and misses in a mix of messages.",
    ),
    "course": (
        "Course lookup",
        "Build a reply with course information or a lookup error.",
    ),
    "rank": ("Leaderboard ranking", "Rank 1,000 scores plus a user with no score yet."),
    "board_memory": (
        "Reaction board, in memory",
        "Replay the same SQLite scoring and post operations.",
    ),
    "board_disk": (
        "Reaction board, on disk",
        "Replay the scoring and post operations in a fresh file.",
    ),
    "startup": (
        "Offline startup",
        "Launch the process, read the data, build the command registry and open SQLite.",
    ),
    "memory": (
        "Peak memory at startup",
        "Maximum resident set size during the offline startup process.",
    ),
}


def panel(key, metric):
    title, detail = TITLES[key]
    medians = metric["medians"]
    largest = max(medians.values())
    bars = []
    for language, value in medians.items():
        width = value / largest * 100
        shown = f"{value:,.1f} {metric['unit']}"
        bars.append(f"""
        <div class="row">
          <span>{language}</span>
          <div class="track" aria-hidden="true">
            <div class="bar {language.lower()}" style="width:{width:.3f}%"></div>
          </div>
          <strong>{shown}</strong>
        </div>""")
    return f"""
      <section>
        <h2>{title}</h2>
        <p>{detail}</p>{"".join(bars)}
      </section>"""


def render(results):
    versions = " · ".join(
        f"{lang} {version} / SQLite {results['sqlite_versions'][lang]}"
        for lang, version in results["versions"].items()
    )
    charts = "".join(
        panel(key, metric) for key, metric in results["measurements"].items()
    )
    return f"""<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Sherpbot benchmarks</title>
<style>
  body {{ max-width: 1080px; margin: auto; padding: 4px 0; color: var(--foreground, #162538); font-family: var(--font-sans, system-ui, sans-serif); }}
  h2 {{ font-size: 16px; margin: 0 0 5px; }}
  p {{ opacity: .8; line-height: 1.45; margin: 0; }}
  main {{ display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 310px), 1fr)); gap: 12px; margin: 12px 0; }}
  section {{ background: var(--card, #f4f6fa); border: 1px solid var(--border, #dce3eb); border-radius: var(--radius, 10px); padding: 16px; }}
  section p {{ font-size: 13px; margin-bottom: 12px; }}
  .row {{ display: grid; grid-template-columns: 47px 1fr 124px; align-items: center; gap: 8px; font-size: 13px; margin-top: 7px; }}
  .track {{ background: var(--secondary, #e5ebf3); height: 11px; border-radius: 2px; overflow: hidden; }}
  .bar {{ height: 100%; min-width: 1px; }}
  .python {{ background: var(--chart-1, #526581); }}
  .go {{ background: var(--chart-2, #07818c); }}
  .rust {{ background: var(--chart-3, #ba4c24); }}
  .blood {{ background: var(--chart-4, #a3123a); }}
  strong {{ white-space: nowrap; text-align: right; font-variant-numeric: tabular-nums; }}
  header, footer {{ font-size: 13px; }}
</style>
</head>
<body>
<header>
  <p>Offline medians of {results["samples"]} runs per implementation. Shorter bars are better.</p>
</header>
<main>{charts}</main>
<footer>
  <p>{escape(results["machine"])} · CPU {results["cpu"]} · {escape(results["filesystem"])}</p>
  <p>{escape(versions)}</p>
</footer>
</body>
</html>
"""
