import { useState, type PointerEvent } from "react";

export const fmtInt = (n: number) =>
  Math.abs(n) >= 1000 ? Intl.NumberFormat("en", { notation: "compact", maximumFractionDigits: 1 }).format(n) : String(Math.round(n));
export const fmtUSD = (n: number) =>
  "$" + Intl.NumberFormat("en", { minimumFractionDigits: 2, maximumFractionDigits: n < 10 ? 4 : 2 }).format(n);
export const fmtPct = (n: number) => (n * 100).toFixed(n < 0.1 ? 2 : 1) + "%";
export const fmtMs = (n: number) => (n >= 1000 ? (n / 1000).toFixed(2) + "s" : Math.round(n) + "ms");

/** One number with its label, and optionally a small line of its history. */
export function StatTile({
  label,
  value,
  format = fmtInt,
  spark,
  tone,
}: {
  label: string;
  value: number;
  format?: (n: number) => string;
  spark?: number[];
  tone?: string;
}) {
  return (
    <div
      style={{
        background: "var(--surface-1)",
        border: "1px solid var(--border)",
        borderRadius: "var(--radius-2)",
        padding: "14px 16px",
        display: "flex",
        flexDirection: "column",
        gap: 6,
        minWidth: 0,
      }}
    >
      <div className="meta">{label}</div>
      <div
        className="num"
        style={{ fontSize: "clamp(22px, 3.2cqw, 30px)", fontWeight: 700, color: tone ?? "var(--text-1)", lineHeight: 1.1 }}
      >
        <span>{format(value)}</span>
      </div>
      {spark && spark.length > 1 && <Sparkline data={spark} />}
    </div>
  );
}

function Sparkline({ data }: { data: number[] }) {
  const width = 120;
  const height = 26;
  const max = Math.max(...data) || 1;
  const points = data
    .map((value, i) => `${(i / (data.length - 1)) * width},${height - 1 - (value / max) * (height - 2)}`)
    .join(" ");
  return (
    <svg width="100%" height={height} viewBox={`0 0 ${width} ${height}`} preserveAspectRatio="none" aria-hidden>
      <polyline points={points} fill="none" stroke="var(--series-1)" strokeWidth={1.5} vectorEffect="non-scaling-stroke" />
    </svg>
  );
}

/** Horizontal bars. The longest one fills the width. */
export function BarList({
  items,
  format,
}: {
  items: { label: string; value: number }[];
  format: (n: number) => string;
}) {
  const max = Math.max(...items.map((item) => item.value)) || 1;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
      {items.map((item) => (
        <div key={item.label}>
          <div style={{ display: "flex", justifyContent: "space-between", gap: 10, marginBottom: 4, fontSize: 12 }}>
            <span style={{ color: "var(--text-2)", overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }} title={item.label}>
              {item.label}
            </span>
            <span className="num" style={{ color: "var(--text-1)" }}>{format(item.value)}</span>
          </div>
          <div style={{ height: 6, background: "var(--surface-inset)", borderRadius: 2 }}>
            <div style={{ width: `${(item.value / max) * 100}%`, height: "100%", background: "var(--series-1)", borderRadius: 2, transition: "width .4s var(--ease)" }} />
          </div>
        </div>
      ))}
    </div>
  );
}

export interface Point {
  /** Milliseconds since 1970. */
  x: number;
  y: number;
}

const WIDTH = 640;
const HEIGHT = 230;
const MARGIN = { top: 8, right: 8, bottom: 22, left: 44 };

/** Line of counts over time. Pointing at it shows the value of the nearest day. */
export function TimeSeries({ label, points }: { label: string; points: Point[] }) {
  const [hoverIndex, setHoverIndex] = useState<number | null>(null);
  if (points.length === 0) return <div className="meta" style={{ padding: 24 }}>No data in range.</div>;

  const minX = Math.min(...points.map((point) => point.x));
  const maxX = Math.max(...points.map((point) => point.x));
  const maxY = Math.max(...points.map((point) => point.y), 1);
  const scaleX = (x: number) =>
    MARGIN.left + ((x - minX) / (maxX - minX || 1)) * (WIDTH - MARGIN.left - MARGIN.right);
  const scaleY = (y: number) => HEIGHT - MARGIN.bottom - (y / maxY) * (HEIGHT - MARGIN.top - MARGIN.bottom);

  const onPointerMove = (event: PointerEvent<SVGSVGElement>) => {
    const box = event.currentTarget.getBoundingClientRect();
    const pointer = ((event.clientX - box.left) / box.width) * WIDTH;
    const distances = points.map((point) => Math.abs(scaleX(point.x) - pointer));
    setHoverIndex(distances.indexOf(Math.min(...distances)));
  };

  const hovered = hoverIndex === null ? undefined : points[hoverIndex];
  // A line needs two points. A single one is always marked.
  const marked = hovered ?? (points.length === 1 ? points[0] : undefined);
  const ticks = [0, Math.round(maxY / 2), maxY];

  return (
    <div>
      <svg
        viewBox={`0 0 ${WIDTH} ${HEIGHT}`}
        width="100%"
        height={HEIGHT}
        role="img"
        aria-label={label}
        onPointerMove={onPointerMove}
        onPointerLeave={() => setHoverIndex(null)}
        style={{ display: "block", touchAction: "none" }}
      >
        {ticks.map((tick, i) => (
          <g key={i}>
            <line x1={MARGIN.left} x2={WIDTH - MARGIN.right} y1={scaleY(tick)} y2={scaleY(tick)} stroke="var(--viz-grid)" strokeWidth={1} />
            <text x={MARGIN.left - 6} y={scaleY(tick) + 3} textAnchor="end" fontSize={9} fill="var(--viz-ink-2)" className="num">
              {fmtInt(tick)}
            </text>
          </g>
        ))}
        <polyline
          fill="none"
          stroke="var(--series-1)"
          strokeWidth={2}
          vectorEffect="non-scaling-stroke"
          points={points.map((point) => `${scaleX(point.x)},${scaleY(point.y)}`).join(" ")}
        />
        {hovered && (
          <line x1={scaleX(hovered.x)} x2={scaleX(hovered.x)} y1={MARGIN.top} y2={HEIGHT - MARGIN.bottom} stroke="var(--border-strong)" strokeWidth={1} />
        )}
        {marked && (
          <circle cx={scaleX(marked.x)} cy={scaleY(marked.y)} r={3} fill="var(--series-1)" stroke="var(--viz-surface)" strokeWidth={1.5} />
        )}
      </svg>
      {hovered && (
        <div className="mono" style={{ fontSize: 11, color: "var(--text-2)", marginTop: 4 }}>
          {new Date(hovered.x).toISOString().slice(0, 10)} —{" "}
          <span style={{ color: "var(--series-1)" }}>■</span> {label} {fmtInt(hovered.y)}
        </div>
      )}
    </div>
  );
}
