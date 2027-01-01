import type { ButtonHTMLAttributes, ComponentChildren } from "preact";
import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import uPlot from "uplot";
import "uplot/dist/uPlot.min.css";
import { ApiError } from "./api";
import type { Health } from "./api";
import { Icon } from "./icons";
import { fmtDateTime, fmtHM, fmtValue, healthMeta } from "./format";

// --- hooks ------------------------------------------------------------------

export interface LoadResult<T> {
  data: T | null;
  error: Error | null;
  loading: boolean;
  reload: () => void;
}

// useLoad runs loader whenever deps change (or reload is called). Previous data
// stays visible while a refresh is in flight so live updates do not flash.
export function useLoad<T>(loader: () => Promise<T>, deps: unknown[]): LoadResult<T> {
  const [state, setState] = useState<{ data: T | null; error: Error | null; loading: boolean }>({
    data: null,
    error: null,
    loading: true,
  });
  const [nonce, setNonce] = useState(0);
  const loaderRef = useRef(loader);
  loaderRef.current = loader;

  useEffect(() => {
    let cancelled = false;
    setState((s) => ({ data: s.data, error: null, loading: s.data === null }));
    loaderRef.current().then(
      (data) => {
        if (!cancelled) setState({ data, error: null, loading: false });
      },
      (err: unknown) => {
        if (cancelled) return;
        if (err instanceof ApiError && err.status === 401) return;
        setState((s) => ({ data: s.data, error: err instanceof Error ? err : new Error(String(err)), loading: false }));
      },
    );
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, nonce]);

  return {
    data: state.data,
    error: state.error,
    loading: state.loading,
    reload: () => setNonce((n) => n + 1),
  };
}

// --- primitives -------------------------------------------------------------

export type PillTone = "ok" | "warn" | "crit" | "info" | "pink" | "purple" | "neutral";

export function Pill(props: {
  tone?: PillTone;
  tiny?: boolean;
  dot?: boolean;
  children?: ComponentChildren;
  title?: string;
}) {
  return (
    <span class={`pill ${props.tone || "neutral"}${props.tiny ? " tiny" : ""}`} title={props.title}>
      {props.dot && <i class="dot" />}
      {props.children}
    </span>
  );
}

export function HealthPill({ health, tiny, dot = true }: { health: Health | string; tiny?: boolean; dot?: boolean }) {
  const meta = healthMeta(health);
  return (
    <Pill tone={meta.tone} tiny={tiny} dot={dot}>
      {meta.label}
    </Pill>
  );
}

type ButtonVariant = "default" | "primary" | "danger" | "ghost";

export interface ButtonProps extends Omit<ButtonHTMLAttributes<HTMLButtonElement>, "size" | "icon"> {
  variant?: ButtonVariant;
  size?: "sm";
  icon?: string;
  loading?: boolean;
}

export function Button(props: ButtonProps) {
  const { variant = "default", size, icon, loading, children, class: cls, disabled, ...rest } = props;
  const classes = [
    "btn",
    variant !== "default" ? variant : "",
    size === "sm" ? "small" : "",
    cls || "",
  ]
    .filter(Boolean)
    .join(" ");
  return (
    <button type="button" class={classes} disabled={disabled || loading} aria-busy={loading ? "true" : undefined} {...rest}>
      {loading ? <span class="spin" aria-hidden="true" /> : icon ? <Icon name={icon} /> : null}
      {children}
    </button>
  );
}

export function Card(props: {
  title?: ComponentChildren;
  sub?: ComponentChildren;
  actions?: ComponentChildren;
  children?: ComponentChildren;
  className?: string;
  flush?: boolean;
}) {
  const { title, sub, actions, children, className = "", flush } = props;
  const hasHead = title !== undefined || sub !== undefined || actions !== undefined;
  return (
    <section class={`card${flush ? " flush" : ""} ${className}`.trim()}>
      {hasHead && (
        <div class="card-h">
          <div class="grow">
            {title !== undefined && <h2 class="card-title">{title}</h2>}
            {sub !== undefined && <div class="card-sub">{sub}</div>}
          </div>
          {actions && <div class="card-actions">{actions}</div>}
        </div>
      )}
      {children}
    </section>
  );
}

export function Segmented<T extends string>(props: {
  value: T;
  options: { value: T; label: string }[];
  onChange: (value: T) => void;
  ariaLabel: string;
}) {
  return (
    <div class="seg" role="group" aria-label={props.ariaLabel}>
      {props.options.map((o) => (
        <button
          key={o.value}
          type="button"
          class={props.value === o.value ? "on" : ""}
          aria-pressed={props.value === o.value}
          onClick={() => props.onChange(o.value)}
        >
          {o.label}
        </button>
      ))}
    </div>
  );
}

export interface Column {
  label: string;
  num?: boolean;
  className?: string;
}

export function Table(props: { columns: Column[]; children: ComponentChildren; className?: string; caption?: string }) {
  return (
    <div class="tbl-wrap">
      <table class={`tbl ${props.className || ""}`.trim()}>
        {props.caption && <caption class="sr-only">{props.caption}</caption>}
        <thead>
          <tr>
            {props.columns.map((c) => (
              <th key={c.label} scope="col" class={`${c.num ? "num" : ""} ${c.className || ""}`.trim()}>
                {c.label}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>{props.children}</tbody>
      </table>
    </div>
  );
}

export function EmptyState(props: { icon?: string; title: string; text?: ComponentChildren; children?: ComponentChildren }) {
  return (
    <div class="empty-state">
      {props.icon && <Icon name={props.icon} className="empty-ic" />}
      <h3>{props.title}</h3>
      {props.text && <p>{props.text}</p>}
      {props.children}
    </div>
  );
}

export function EmptyNote({ children }: { children: ComponentChildren }) {
  return <div class="empty-note">{children}</div>;
}

export function Loading({ label = "Loading…" }: { label?: string }) {
  return (
    <div class="loading" role="status">
      <span class="spin" aria-hidden="true" />
      <span>{label}</span>
    </div>
  );
}

export function ErrorNotice(props: { message: string; onRetry?: () => void; title?: string }) {
  return (
    <div class="notice crit" role="alert">
      <Icon name="alert" />
      <div class="grow">
        <div class="notice-title">{props.title || "Could not load this"}</div>
        <div class="notice-text">{props.message}</div>
      </div>
      {props.onRetry && (
        <Button size="sm" icon="refresh" onClick={props.onRetry}>
          Retry
        </Button>
      )}
    </div>
  );
}

// --- charts -----------------------------------------------------------------

function hexToRgba(hex: string, alpha: number): string {
  const m = /^#?([0-9a-f]{6})$/i.exec(hex.trim());
  if (!m) return hex;
  const n = parseInt(m[1], 16);
  const r = (n >> 16) & 255;
  const g = (n >> 8) & 255;
  const b = n & 255;
  return `rgba(${r},${g},${b},${alpha})`;
}

export function Sparkline(props: {
  values: (number | null | undefined)[] | null | undefined;
  color: string;
  width?: number;
  height?: number;
}) {
  const { width = 72, height = 24 } = props;
  const nums = (props.values || []).map((v) => (typeof v === "number" && isFinite(v) ? v : null));
  if (nums.filter((v) => v !== null).length < 2) return null;
  const finite = nums.filter((v): v is number => v !== null);
  const min = Math.min(...finite);
  const max = Math.max(...finite);
  const span = max - min || 1;
  const pts = nums.map((v, i) => {
    if (v === null) return null;
    const x = 2 + (i / Math.max(1, nums.length - 1)) * (width - 4);
    const y = height - 3 - ((v - min) / span) * (height - 7);
    return [Math.round(x * 10) / 10, Math.round(y * 10) / 10] as [number, number];
  });
  const segs: [number, number][][] = [];
  let cur: [number, number][] = [];
  for (const p of pts) {
    if (p) cur.push(p);
    else if (cur.length) {
      segs.push(cur);
      cur = [];
    }
  }
  if (cur.length) segs.push(cur);
  const lastSeg = segs.length ? segs[segs.length - 1] : null;
  const last = lastSeg ? lastSeg[lastSeg.length - 1] : null;
  return (
    <svg class="spark" width={width} height={height} viewBox={`0 0 ${width} ${height}`} aria-hidden="true">
      {segs.map((seg, i) => (
        <polyline
          key={i}
          points={seg.map((p) => p.join(",")).join(" ")}
          fill="none"
          stroke={props.color}
          stroke-width="1.8"
          stroke-linecap="round"
          stroke-linejoin="round"
        />
      ))}
      {last && <circle cx={last[0]} cy={last[1]} r="2.2" fill={props.color} />}
    </svg>
  );
}

export interface ChartSeries {
  label: string;
  color: string;
  data: (number | null)[];
  area?: boolean;
  bars?: boolean;
  width?: number;
}

export interface ChartProps {
  xs: number[];
  series: ChartSeries[];
  height?: number;
  yFormat?: (v: number) => string;
  xFormat?: (v: number) => string;
  ariaLabel: string;
  emptyText?: string;
  loading?: boolean;
}

// Chart is a thin uPlot wrapper: dark theme, local-time x axis, hover readout.
export function Chart(props: ChartProps) {
  const { xs, series, height = 200, ariaLabel, emptyText = "No data in this range yet." } = props;
  const wrapRef = useRef<HTMLDivElement>(null);
  const tipRef = useRef<HTMLDivElement>(null);
  const plotRef = useRef<uPlot | null>(null);
  const [hoverIdx, setHoverIdx] = useState<number | null>(null);
  const yFormat = props.yFormat || fmtValue;
  const xFormat = props.xFormat || fmtHM;

  const hasData = xs.length > 0 && series.some((s) => s.data.some((v) => v !== null && isFinite(v)));

  // Stable primitive key so the chart is rebuilt only when data actually changes.
  const dataKey = useMemo(() => {
    const tail = xs.length ? `${xs[0]}:${xs[xs.length - 1]}:${xs.length}` : "0";
    let sum = 0;
    let mix = 0;
    for (const s of series) for (let i = 0; i < s.data.length; i++) {
      const v = s.data[i];
      sum += v || 0;
      mix = (mix * 31 + Math.round((v || 0) * 1000) + i * 7) | 0;
    }
    const variant = series.map((s) => `${s.bars ? 1 : 0}${s.area ? 1 : 0}${s.color || ""}`).join(",");
    return `${tail}:${series.length}:${sum}:${mix}:${variant}`;
  }, [xs, series]);

  useEffect(() => {
    const el = wrapRef.current;
    if (!el || !hasData) return;

    const width = Math.max(220, el.clientWidth || 600);
    const heightPx = height;
    const colors = series.map((s) => s.color);

    const opts: uPlot.Options = {
      width,
      height: heightPx,
      legend: { show: false },
      cursor: {
        drag: { x: false, y: false, setScale: false },
        points: { show: true, size: 6, fill: (u, i) => colors[i - 1] || "#fff", stroke: () => "#0c0f15", width: 1.5 },
        y: false,
      },
      scales: {
        x: { time: false },
        y: {
          range: (_u, _min, max) => {
            const top = max > 0 ? max * 1.15 : 1;
            return [0, top];
          },
        },
      },
      axes: [
        {
          stroke: "#66728a",
          grid: { stroke: "rgba(255,255,255,.05)", width: 1 },
          ticks: { stroke: "rgba(255,255,255,.09)", width: 1, size: 4 },
          font: '11px system-ui, -apple-system, "Segoe UI", Roboto, sans-serif',
          values: (_u, splits) => splits.map((v) => (v == null ? "" : xFormat(v))),
        },
        {
          stroke: "#66728a",
          grid: { stroke: "rgba(255,255,255,.05)", width: 1 },
          ticks: { show: false },
          font: '11px system-ui, -apple-system, "Segoe UI", Roboto, sans-serif',
          size: 48,
          values: (_u, splits) => splits.map((v) => (v == null ? "" : yFormat(v))),
        },
      ],
      series: [
        { label: "time" },
        ...series.map((s) => ({
          label: s.label,
          stroke: s.color,
          fill: s.bars ? hexToRgba(s.color, 0.7) : s.area ? hexToRgba(s.color, 0.12) : undefined,
          width: s.width ?? 2,
          paths: s.bars && uPlot.paths.bars ? uPlot.paths.bars({ size: [0.6, 40] }) : undefined,
          points: { show: false },
        })),
      ],
      hooks: {
        setCursor: [
          (u) => {
            const idx = u.cursor.idx;
            setHoverIdx(idx === undefined || idx === null ? null : idx);
          },
        ],
      },
    };

    const data = [xs, ...series.map((s) => s.data.map((v) => (v !== null && isFinite(v) ? v : null)))] as unknown as uPlot.AlignedData;

    let plot: uPlot;
    try {
      plot = new uPlot(opts, data, el);
    } catch {
      return;
    }
    plotRef.current = plot;

    let raf = 0;
    const ro = new ResizeObserver((entries) => {
      const w = Math.floor(entries[0]?.contentRect.width || 0);
      if (!w || w < 80) return;
      cancelAnimationFrame(raf);
      raf = requestAnimationFrame(() => {
        if (plotRef.current === plot) {
          try {
            plot.setSize({ width: w, height: heightPx });
          } catch {
            // ignore resize after teardown
          }
        }
      });
    });
    ro.observe(el);

    return () => {
      cancelAnimationFrame(raf);
      ro.disconnect();
      if (plotRef.current === plot) plotRef.current = null;
      try {
        plot.destroy();
      } catch {
        // ignore
      }
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [dataKey, height, hasData]);

  if (!hasData) {
    return (
      <div class="chart-empty" style={{ height: `${Math.min(height, 180)}px` }}>
        {props.loading ? (
          <Loading label="Loading chart…" />
        ) : (
          <span>{emptyText}</span>
        )}
      </div>
    );
  }

  const idx = hoverIdx !== null && hoverIdx >= 0 && hoverIdx < xs.length ? hoverIdx : null;
  return (
    <div class="chart-wrap">
      <div ref={wrapRef} class="chart-host" role="img" aria-label={ariaLabel} />
      {idx !== null && (
        <div class="chart-tip" ref={tipRef} aria-hidden="true">
          <div class="tip-h">{fmtDateTime(xs[idx])}</div>
          {series.map((s) => {
            const v = s.data[idx];
            return (
              <div class="tip-r" key={s.label}>
                <i style={{ background: s.color }} />
                <span>{s.label}</span>
                <b>{v === null || v === undefined || !isFinite(v) ? "—" : yFormat(v)}</b>
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
