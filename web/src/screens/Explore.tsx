import { useMemo, useRef, useState } from "preact/hooks";
import { api, apiErrorMessage, errorStatus } from "../api";
import type { ExploreFilter, ExploreMeasure, ExploreRequest, ExploreResponse, ExploreSplit, NavGame } from "../api";
import { Button, Card, Chart, EmptyNote, EmptyState, ErrorNotice, Loading, Segmented, Table } from "../ui";
import { fmtDate, fmtDateTime, fmtHM, fmtNum, fmtPctValue, fmtValue, humanizeId, plural } from "../format";
import { RANGE_WITH_ALL_OPTIONS, SERIES_COLORS, rangeLabel, type Range } from "./module-kit";

const CORE_EVENTS = [
  "player.joined",
  "player.departed",
  "match.started",
  "match.ended",
  "round.started",
  "round.finished",
  "scores.recorded",
  "player.round",
];

const SUGGESTED_PROPS = [
  "player_ref",
  "room_id",
  "match_id",
  "round",
  "activity",
  "release",
  "platform",
  "server_id",
  "run_id",
  "reason",
  "away_ms",
  "standing",
  "planned_rounds",
  "rounds_played",
  "duration_ms",
  "planned_duration_ms",
  "end_reason",
  "flags",
  "rules_version",
  "status",
  "possible_ms",
  "active_ms",
  "actions",
];

interface FilterDraft {
  id: number;
  prop: string;
  op: "eq" | "in";
  value: string;
}

function parseScalar(raw: string): string | number | boolean {
  const t = raw.trim();
  if (t === "true") return true;
  if (t === "false") return false;
  if (/^-?\d+(\.\d+)?$/.test(t)) return Number(t);
  return t;
}

function buildFilters(drafts: FilterDraft[]): { filters: ExploreFilter[]; error: string } {
  const filters: ExploreFilter[] = [];
  for (const d of drafts) {
    const prop = d.prop.trim();
    if (!prop) return { filters: [], error: "Every filter needs a property, or remove the empty filter." };
    const raw = d.value.trim();
    if (d.op === "eq") {
      if (!raw) return { filters: [], error: `Filter on ${prop} needs a value.` };
      filters.push({ prop, op: "eq", value: parseScalar(raw) });
    } else {
      const parts = raw
        .split(",")
        .map((p) => p.trim())
        .filter(Boolean);
      if (parts.length === 0) return { filters: [], error: `Filter on ${prop} needs one or more comma-separated values.` };
      if (parts.length > 100) return { filters: [], error: `Filter on ${prop} accepts at most 100 values.` };
      filters.push({ prop, op: "in", value: parts.map(parseScalar) });
    }
  }
  return { filters, error: "" };
}

export interface ExploreScreenProps {
  game: NavGame;
}

export function ExploreScreen({ game }: ExploreScreenProps) {
  const gameId = game.game_id;
  const [event, setEvent] = useState("player.joined");
  const [measure, setMeasure] = useState<ExploreMeasure>("count");
  const [splitBy, setSplitBy] = useState<ExploreSplit>("none");
  const [range, setRange] = useState<Range>("7d");
  const [bucket, setBucket] = useState<"hour" | "day">("day");
  const [chartType, setChartType] = useState<"line" | "bars">("line");
  const [drafts, setDrafts] = useState<FilterDraft[]>([]);
  const nextId = useRef(1);
  const [result, setResult] = useState<ExploreResponse | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [ran, setRan] = useState<ExploreRequest | null>(null);

  const addFilter = () =>
    setDrafts((list) => [...list, { id: nextId.current++, prop: "activity", op: "eq", value: "" }]);

  const updateFilter = (id: number, patch: Partial<FilterDraft>) =>
    setDrafts((list) => list.map((d) => (d.id === id ? { ...d, ...patch } : d)));

  const removeFilter = (id: number) => setDrafts((list) => list.filter((d) => d.id !== id));

  const run = async (e?: Event) => {
    e?.preventDefault();
    const ev = event.trim();
    if (!ev) {
      setError("Choose an event name to query.");
      return;
    }
    const built = buildFilters(drafts);
    if (built.error) {
      setError(built.error);
      return;
    }
    const body: ExploreRequest = {
      event: ev,
      measure,
      split_by: splitBy,
      filters: built.filters,
      range,
      bucket,
    };
    setLoading(true);
    setError("");
    try {
      const res = await api.explore(gameId, body);
      setResult(res);
      setRan(body);
    } catch (err) {
      if (errorStatus(err) === 401) return;
      setError(apiErrorMessage(err));
      setResult(null);
      setRan(body);
    } finally {
      setLoading(false);
    }
  };

  const view = useMemo(() => {
    if (!result) return null;
    const buckets = result.buckets || [];
    const split = result.split_by !== "none";
    const xsSet = new Set<number>();
    const groupsSet = new Set<string>();
    const cells = new Map<string, Map<number, number>>();
    for (const b of buckets) {
      const g = split ? b.group ?? "" : "";
      xsSet.add(b.ts);
      groupsSet.add(g);
      let m = cells.get(g);
      if (!m) {
        m = new Map<number, number>();
        cells.set(g, m);
      }
      m.set(b.ts, (m.get(b.ts) || 0) + b.value);
    }
    const xs = [...xsSet].sort((a, b) => a - b);
    const groups = [...groupsSet].sort((a, b) => a.localeCompare(b));
    const series = groups.map((g, i) => {
      const m = cells.get(g) || new Map<number, number>();
      const data = xs.map((ts) => m.get(ts) || 0);
      const total = data.reduce((n, v) => n + v, 0);
      let peak = 0;
      let peakTs = 0;
      for (const ts of xs) {
        const v = m.get(ts) || 0;
        if (v > peak) {
          peak = v;
          peakTs = ts;
        }
      }
      // Groups with no data would be noise; only keep groups that appear in buckets.
      const label = split ? g || "(empty)" : result.event;
      return {
        group: label,
        rawGroup: g,
        color: SERIES_COLORS[i % SERIES_COLORS.length],
        data,
        total,
        peak,
        peakTs,
        avg: xs.length > 0 ? total / xs.length : 0,
      };
    });
    const grand = series.reduce((n, s) => n + s.total, 0);
    series.sort((a, b) => b.total - a.total || a.group.localeCompare(b.group));
    return { xs, series, grand, split };
  }, [result]);

  const xFormat = result && result.bucket_ms >= 86400000 ? fmtDate : fmtHM;
  const measureLabel = result?.measure === "unique_players" ? "unique players" : "event count";
  const splitLabel = result && result.split_by !== "none" ? result.split_by : "none";
  const resRange = (ran?.range || "7d") as Range;

  return (
    <div class="view">
      <Card>
        <form onSubmit={run}>
          <div class="explore-builder">
            <label class="field">
              <span>Event</span>
              <input
                type="text"
                list="explore-events"
                value={event}
                placeholder="player.joined or game.powerup"
                aria-label="Event name"
                onInput={(e) => setEvent(e.currentTarget.value)}
              />
              <datalist id="explore-events">
                {CORE_EVENTS.map((ev) => (
                  <option key={ev} value={ev} />
                ))}
              </datalist>
              <small class="dim">Core events are listed; type any declared game.* event name.</small>
            </label>
            <label class="field">
              <span>Measure</span>
              <select value={measure} onChange={(e) => setMeasure(e.currentTarget.value as ExploreMeasure)}>
                <option value="count">Event count</option>
                <option value="unique_players">Unique players</option>
              </select>
            </label>
            <label class="field">
              <span>Split by</span>
              <select value={splitBy} onChange={(e) => setSplitBy(e.currentTarget.value as ExploreSplit)}>
                <option value="none">Nothing · one series</option>
                <option value="release">Release</option>
                <option value="platform">Platform</option>
                <option value="activity">Activity</option>
              </select>
            </label>
            <label class="field">
              <span>Range</span>
              <select value={range} onChange={(e) => setRange(e.currentTarget.value as Range)}>
                {RANGE_WITH_ALL_OPTIONS.map((o) => (
                  <option key={o.value} value={o.value}>
                    {o.label}
                  </option>
                ))}
              </select>
            </label>
            <label class="field">
              <span>Bucket</span>
              <select value={bucket} onChange={(e) => setBucket(e.currentTarget.value as "hour" | "day")}>
                <option value="day">Day</option>
                <option value="hour">Hour</option>
              </select>
            </label>
          </div>

          <div class="explore-filters">
            <div class="row between">
              <span class="filter-label">Where</span>
              <Button size="sm" icon="plus" type="button" onClick={addFilter}>
                Add filter
              </Button>
            </div>
            {drafts.length === 0 ? (
              <div class="dim small">No filters — every matching event is counted.</div>
            ) : (
              <div class="filter-rows">
                {drafts.map((d) => (
                  <div class="filter-row" key={d.id}>
                    <input
                      type="text"
                      list="explore-props"
                      value={d.prop}
                      placeholder="prop (e.g. activity)"
                      aria-label="Filter property"
                      onInput={(e) => updateFilter(d.id, { prop: e.currentTarget.value })}
                    />
                    <select
                      value={d.op}
                      aria-label="Filter operator"
                      onChange={(e) => updateFilter(d.id, { op: e.currentTarget.value as "eq" | "in" })}
                    >
                      <option value="eq">equals</option>
                      <option value="in">in list</option>
                    </select>
                    <input
                      type="text"
                      value={d.value}
                      placeholder={d.op === "in" ? "value1, value2" : "value"}
                      aria-label="Filter value"
                      onInput={(e) => updateFilter(d.id, { value: e.currentTarget.value })}
                    />
                    <Button
                      size="sm"
                      variant="ghost"
                      type="button"
                      icon="x"
                      aria-label={`Remove filter on ${d.prop || "row"}`}
                      onClick={() => removeFilter(d.id)}
                    />
                  </div>
                ))}
                <datalist id="explore-props">
                  {SUGGESTED_PROPS.map((p) => (
                    <option key={p} value={p} />
                  ))}
                </datalist>
              </div>
            )}
          </div>

          <div class="row between explore-foot">
            <span class="dim small">
              {event || "event"} · {measure === "unique_players" ? "unique players" : "event count"} ·{" "}
              {splitBy === "none" ? "no split" : `split by ${splitBy}`} · {rangeLabel(range)} · {bucket}ly buckets
            </span>
            <Button variant="primary" icon="explore" type="submit" loading={loading}>
              Run query
            </Button>
          </div>
        </form>
      </Card>

      {error && <ErrorNotice title="Query failed" message={error} />}

      {!result && !error && !loading && (
        <Card>
          <EmptyState
            icon="explore"
            title="Explore events"
            text="Pick an event, measure and optional split or filters, then run the query. Results appear as a chart and a breakdown table."
          />
        </Card>
      )}

      {loading && !result && (
        <Card>
          <Loading label="Running query…" />
        </Card>
      )}

      {result && view && (
        <>
          <Card>
            <div class="chart-head">
              <div class="grow">
                <h2 class="card-title">
                  {result.event}
                  {result.split_by !== "none" ? ` by ${result.split_by}` : ""}
                </h2>
                <div class="card-sub">
                  {rangeLabel(resRange)} · {measureLabel} · {result.bucket}ly buckets
                  {result.bucket_ms ? ` (${result.bucket_ms >= 86400000 ? "24 h" : "1 h"})` : ""}
                  {ran && ran.filters.length > 0
                    ? ` · filters: ${ran.filters.map((f) => `${f.prop} ${f.op === "eq" ? "=" : "in"} ${Array.isArray(f.value) ? f.value.join(",") : String(f.value)}`).join(" · ")}`
                    : ""}
                  {" "}· source: {result.source}
                </div>
              </div>
              <div class="row">
                <Segmented<"line" | "bars">
                  ariaLabel="Chart type"
                  value={chartType}
                  onChange={setChartType}
                  options={[
                    { value: "line", label: "Line" },
                    { value: "bars", label: "Bars" },
                  ]}
                />
              </div>
            </div>

            {view.series.length === 0 ? (
              <EmptyNote>No matching events in this range.</EmptyNote>
            ) : (
              <>
                {view.series.length > 1 && (
                  <div class="legend">
                    {view.series.map((s) => (
                      <span key={s.rawGroup}>
                        <i class={chartType === "line" ? "line" : ""} style={{ background: s.color }} />
                        {s.group} <b class="legend-val">{fmtNum(s.total)}</b>
                      </span>
                    ))}
                  </div>
                )}
                <Chart
                  xs={view.xs}
                  series={view.series.map((s) => ({
                    label: s.group,
                    color: s.color,
                    data: s.data,
                    area: chartType === "line" && view.series.length === 1,
                    bars: chartType === "bars",
                  }))}
                  height={280}
                  ariaLabel={`${result.event}${result.split_by !== "none" ? ` by ${result.split_by}` : ""}`}
                  xFormat={xFormat}
                  yFormat={(v) => fmtValue(v)}
                  emptyText="No matching events in this range."
                />
              </>
            )}
          </Card>

          <Card
            title="Breakdown"
            sub={`Totals per group over ${rangeLabel(resRange)}`}
            flush
          >
            {view.series.length === 0 ? (
              <div class="card-section">
                <EmptyNote>No matching events in this range.</EmptyNote>
              </div>
            ) : (
              <>
                <Table
                  caption="Explore breakdown"
                  columns={[
                    { label: view.split ? humanizeId(splitLabel) : "Group" },
                    { label: measureLabel, num: true },
                    { label: "Share", num: true },
                    { label: "Avg / bucket", num: true },
                    { label: "Peak bucket" },
                  ]}
                >
                  {view.series.map((s) => (
                    <tr key={s.rawGroup}>
                      <td>
                        <span class="row" style={{ flexWrap: "nowrap" }}>
                          <i class="swatch-dot" style={{ background: s.color }} />
                          <b>{s.group}</b>
                        </span>
                      </td>
                      <td class="num">{fmtNum(s.total)}</td>
                      <td class="num">{view.grand > 0 ? fmtPctValue((s.total / view.grand) * 100) : "—"}</td>
                      <td class="num">{fmtValue(s.avg)}</td>
                      <td>
                        {s.peak > 0 ? (
                          <>
                            <b>{fmtNum(s.peak)}</b> <span class="dim small">at {formatBucketTs(s.peakTs, result.bucket_ms)}</span>
                          </>
                        ) : (
                          <span class="dim">—</span>
                        )}
                      </td>
                    </tr>
                  ))}
                  {view.series.length > 1 && (
                    <tr>
                      <td>
                        <b>Total</b>
                      </td>
                      <td class="num">
                        <b>{fmtNum(view.grand)}</b>
                      </td>
                      <td class="num">100%</td>
                      <td class="num">{fmtValue(view.xs.length > 0 ? view.grand / view.xs.length : 0)}</td>
                      <td />
                    </tr>
                  )}
                </Table>
                <div class="card-foot" style={{ padding: "0 18px 14px" }}>
                  {plural(result.buckets?.length || 0, "bucket")} returned, {plural(view.series.length, "group")}. Up to 1,000 rows are available per query.
                </div>
              </>
            )}
          </Card>
        </>
      )}
    </div>
  );
}

function formatBucketTs(ts: number, bucketMs: number): string {
  if (!ts) return "—";
  return bucketMs >= 86400000 ? fmtDate(ts) : fmtDateTime(ts);
}
