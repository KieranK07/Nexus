// Sparkline renders a series of snapshot totals as an inline SVG polyline.
// Inline SVG elements are not affected by the style-src CSP — there are no inline
// style attributes; stroke colour comes from class-based CSS. With fewer than two
// points it draws a flat placeholder line rather than erroring.
export function Sparkline({ data }: { data: number[] }) {
  const w = 120;
  const h = 32;
  const pad = 2;

  if (!data || data.length < 2) {
    return (
      <svg className="spark" viewBox={`0 0 ${w} ${h}`} preserveAspectRatio="none" aria-hidden="true">
        <line x1={pad} y1={h / 2} x2={w - pad} y2={h / 2} className="spark-flat" />
      </svg>
    );
  }

  const min = Math.min(...data);
  const max = Math.max(...data);
  const range = max - min || 1;
  const points = data
    .map((v, i) => {
      const x = pad + (i / (data.length - 1)) * (w - 2 * pad);
      const y = h - pad - ((v - min) / range) * (h - 2 * pad);
      return `${x.toFixed(1)},${y.toFixed(1)}`;
    })
    .join(" ");
  const up = data[data.length - 1] >= data[0];
  // Close the line down to the baseline for a soft gradient area fill.
  const area = `${pad},${h} ${points} ${w - pad},${h}`;
  const tone = up ? "up" : "down";

  return (
    <svg className="spark" viewBox={`0 0 ${w} ${h}`} preserveAspectRatio="none" aria-hidden="true">
      <defs>
        <linearGradient id="spark-fill" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0%" className={"spark-fill-top " + tone} />
          <stop offset="100%" className="spark-fill-bot" />
        </linearGradient>
      </defs>
      <polygon points={area} className="spark-area" fill="url(#spark-fill)" />
      <polyline points={points} className={"spark-line " + tone} />
    </svg>
  );
}
