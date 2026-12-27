import type { ReactNode } from "react";

const PRESETS: { days: number; label: string }[] = [
  { days: 1, label: "24h" },
  { days: 7, label: "7d" },
  { days: 30, label: "30d" },
  { days: 90, label: "90d" },
];

export function PresetRange({ valueDays, onChange }: { valueDays: number; onChange: (days: number) => void }) {
  return (
    <div className="preset-range" aria-label="Date range">
      {PRESETS.map((p) => (
        <button
          type="button"
          key={p.days}
          onClick={() => onChange(p.days)}
          className={`preset-range-button num${valueDays === p.days ? " active" : ""}`}
          aria-pressed={valueDays === p.days}
        >
          {p.label}
        </button>
      ))}
    </div>
  );
}

export function FilterRow({ children }: { children: ReactNode }) {
  return <div className="filter-row">{children}</div>;
}
