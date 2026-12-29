import type { ComponentChildren } from "preact";
import { Card, EmptyNote, ErrorNotice, Loading, Pill, Table } from "../ui";
import { apiErrorMessage } from "../api";
import type { DeparturesResponse, Quantiles } from "../api";
import { fmtAgo, fmtDateTime, fmtDuration, fmtNum, fmtValue, humanizeId, humanizeKey, plural } from "../format";

export type Range = "24h" | "7d" | "30d" | "90d" | "all";

export const RANGE_LABEL: Record<Range, string> = {
  "24h": "24 h",
  "7d": "7 d",
  "30d": "30 d",
  "90d": "90 d",
  all: "All",
};

export const DEFAULT_RANGE_OPTIONS: { value: Range; label: string }[] = [
  { value: "24h", label: "24 h" },
  { value: "7d", label: "7 d" },
  { value: "30d", label: "30 d" },
  { value: "90d", label: "90 d" },
];

export const RANGE_WITH_ALL_OPTIONS: { value: Range; label: string }[] = [
  ...DEFAULT_RANGE_OPTIONS,
  { value: "all", label: "All" },
];

export function rangeLabel(range: Range): string {
  return range === "all" ? "all time" : `last ${RANGE_LABEL[range]}`;
}

export function valueText(v: unknown): string {
  if (v === null || v === undefined) return "—";
  if (typeof v === "string") return v === "" ? "—" : v;
  if (typeof v === "number") return fmtValue(v);
  if (typeof v === "boolean") return v ? "Yes" : "No";
  try {
    return JSON.stringify(v);
  } catch {
    return String(v);
  }
}

export function asRecord(v: unknown): Record<string, unknown> {
  return v && typeof v === "object" && !Array.isArray(v) ? (v as Record<string, unknown>) : {};
}

export function fieldLabel(key: string): string {
  return humanizeKey(key);
}

export const STATUS_ORDER = ["active", "partly_active", "idle", "no_chance", "disconnected", "not_reported"] as const;

export const STATUS_META: Record<string, { label: string; color: string }> = {
  active: { label: "Active", color: "#2fb37a" },
  partly_active: { label: "Partly active", color: "#4db6d1" },
  idle: { label: "Idle", color: "#d9b24c" },
  no_chance: { label: "No chance", color: "#9a7ae6" },
  disconnected: { label: "Disconnected", color: "#e5484d" },
  not_reported: { label: "Not reported", color: "#66728a" },
};

export function statusLabel(status: string): string {
  return STATUS_META[status]?.label || humanizeId(status);
}

export function statusColor(status: string): string {
  return STATUS_META[status]?.color || "#5c93e8";
}

export const SERIES_COLORS = ["#6b8afd", "#4db6d1", "#d9b24c", "#9a7ae6", "#2fb37a", "#e28b4f", "#5c93e8", "#e5484d"];

// QuantileBar draws a compact distribution overview from min / p01 / p50 / p99 / max.
export function QuantileBar(props: { q: Quantiles; color?: string; compact?: boolean }) {
  const { q } = props;
  const color = props.color || "#6b8afd";
  const span = q.max - q.min;
  const pos = (v: number) => (span > 0 ? Math.max(0, Math.min(100, ((v - q.min) / span) * 100)) : 50);
  const left = pos(q.p01);
  const right = pos(q.p99);
  const width = Math.max(2, right - left);
  return (
    <div class={`qbar${props.compact ? " compact" : ""}`}>
      <div
        class="qbar-track"
        role="img"
        aria-label={`Lowest 1% ${fmtValue(q.p01)}, median ${fmtValue(q.p50)}, highest 1% ${fmtValue(q.p99)}, range ${fmtValue(q.min)} to ${fmtValue(q.max)}`}
        title={`min ${fmtValue(q.min)} · p01 ${fmtValue(q.p01)} · median ${fmtValue(q.p50)} · p99 ${fmtValue(q.p99)} · max ${fmtValue(q.max)}`}
      >
        <i class="qbar-span" style={{ left: `${left}%`, width: `${width}%`, background: color }} />
        <i class="qbar-mid" style={{ left: `${pos(q.p50)}%` }} />
      </div>
      {!props.compact && (
        <div class="qbar-legend">
          <span>
            Min <b>{fmtValue(q.min)}</b>
          </span>
          <span>
            Lowest 1% <b>{fmtValue(q.p01)}</b>
          </span>
          <span>
            Median <b>{fmtValue(q.p50)}</b>
          </span>
          <span>
            Highest 1% <b>{fmtValue(q.p99)}</b>
          </span>
          <span>
            Max <b>{fmtValue(q.max)}</b>
          </span>
        </div>
      )}
    </div>
  );
}

export function BarList(props: {
  items: { label: string; value: number; color?: string; hint?: string }[];
  empty?: string;
  formatValue?: (v: number) => string;
}) {
  const items = props.items;
  if (items.length === 0) return <EmptyNote>{props.empty || "No data in this range."}</EmptyNote>;
  const max = Math.max(1, ...items.map((i) => i.value));
  const total = items.reduce((n, i) => n + i.value, 0) || 1;
  const fmt = props.formatValue || fmtNum;
  return (
    <div class="barlist">
      {items.map((it, i) => {
        const share = (it.value / total) * 100;
        return (
          <div class="barrow" key={`${it.label}-${i}`}>
            <div class="barrow-top">
              <span class="barrow-label">{it.label}</span>
              <span class="barrow-val">
                <b>{fmt(it.value)}</b>
                <small>{share >= 0.05 || it.value === 0 ? ` · ${share.toFixed(share < 10 ? 1 : 0)}%` : ""}</small>
              </span>
            </div>
            <div class="barrow-track" aria-hidden="true">
              <i style={{ width: `${Math.max(it.value > 0 ? 1.5 : 0, (it.value / max) * 100)}%`, background: it.color || "#6b8afd" }} />
            </div>
            {it.hint && <div class="barrow-hint">{it.hint}</div>}
          </div>
        );
      })}
    </div>
  );
}

// DeparturesPanel renders GET /departures: reason totals, standing bands and the newest rows.
export function DeparturesPanel(props: {
  data: DeparturesResponse | null;
  loading: boolean;
  error: Error | null;
  onRetry: () => void;
  now: number;
  sub?: ComponentChildren;
}) {
  const { data, loading, error, onRetry, now } = props;
  if (error && !data) {
    return (
      <Card title="Departures">
        <ErrorNotice message={apiErrorMessage(error)} onRetry={onRetry} />
      </Card>
    );
  }
  if (!data) {
    return (
      <Card title="Departures">
        <Loading label="Loading departures…" />
      </Card>
    );
  }
  const reasons = (data.by_reason || []).map((r) => ({
    label: humanizeId(r.reason),
    value: r.count,
    color: "#e28b4f",
  }));
  const bands = (data.by_standing || []).map((b) => ({
    label: b.band === "none" ? "No placement" : b.band === "1" ? "1st" : b.band === "2-3" ? "2nd–3rd" : b.band === "4+" ? "4th+" : b.band,
    value: b.count,
    color: "#9a7ae6",
  }));
  const recent = data.recent || [];
  return (
    <Card
      title={`Departures · ${plural(data.total, "departure")}`}
      sub={props.sub ?? `Source: ${data.source}`}
      flush
    >
      {error && (
        <div class="card-inline-notice">
          <ErrorNotice title="Refresh failed" message={apiErrorMessage(error)} onRetry={onRetry} />
        </div>
      )}
      <div class="dep-grid">
        <div>
          <div class="subh">By reason</div>
          <BarList items={reasons} empty="No departures in this range." />
        </div>
        <div>
          <div class="subh">Standing placement</div>
          <BarList items={bands} empty="No departure standings in this range." />
        </div>
      </div>
      <div class="card-section">
        <div class="subh">Newest departures{data.source === "raw" ? " · up to 50" : ""}</div>
        {recent.length === 0 ? (
          <EmptyNote>
            {data.source === "raw" ? "No individual departure rows in this range." : "Individual rows are only available within the raw retention window (90 days)."}
          </EmptyNote>
        ) : (
          <Table
            caption="Recent departures"
            columns={[
              { label: "When" },
              { label: "Player" },
              { label: "Server" },
              { label: "Room" },
              { label: "Match" },
              { label: "Round", num: true },
              { label: "Reason" },
              { label: "Standing" },
              { label: "Away" },
            ]}
          >
            {recent.map((d, i) => {
              const st = d.standing || {};
              const placement = st.placement;
              return (
                <tr key={`${d.at}-${d.player_ref || ""}-${i}`}>
                  <td class="when" title={fmtDateTime(d.at)}>
                    {fmtAgo(d.at, now)}
                    <small>{fmtDateTime(d.at)}</small>
                  </td>
                  <td class="mono">{d.player_ref || "—"}</td>
                  <td>{d.server_id || "—"}</td>
                  <td class="mono">{d.room_id || "—"}</td>
                  <td class="mono wrap-id">{d.match_id || "—"}</td>
                  <td class="num">{d.round ?? "—"}</td>
                  <td>
                    <Pill tone="neutral" tiny>
                      {humanizeId(d.reason || "unknown")}
                    </Pill>
                  </td>
                  <td>{placement !== undefined && placement !== null ? `#${valueText(placement)}` : Object.keys(st).length ? valueText(st) : "—"}</td>
                  <td>{d.away_ms !== null && d.away_ms !== undefined ? fmtDuration(d.away_ms) : "—"}</td>
                </tr>
              );
            })}
          </Table>
        )}
      </div>
    </Card>
  );
}
