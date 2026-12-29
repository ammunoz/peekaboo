import { useMemo, useState } from "preact/hooks";
import { api, apiErrorMessage } from "../api";
import type { NavGame } from "../api";
import { Card, Chart, EmptyNote, ErrorNotice, Loading, Segmented, useLoad } from "../ui";
import { fmtDate, fmtDuration, fmtHM, fmtNum, fmtPctValue, fmtValue, humanizeKey, plural } from "../format";
import { DEFAULT_RANGE_OPTIONS, RANGE_WITH_ALL_OPTIONS, rangeLabel, type Range } from "./module-kit";

function Funnel({ steps }: { steps: { step: string; count: number }[] }) {
  if (steps.length === 0) return <EmptyNote>No funnel steps recorded in this range.</EmptyNote>;
  const first = steps[0]?.count || 0;
  const max = Math.max(1, ...steps.map((s) => s.count));
  return (
    <div class="funnel">
      {steps.map((s, i) => {
        const prev = i > 0 ? steps[i - 1].count : 0;
        const pctFirst = first > 0 ? (s.count / first) * 100 : 0;
        const pctPrev = i > 0 && prev > 0 ? (s.count / prev) * 100 : null;
        return (
          <div class="funnel-row" key={`${s.step}-${i}`}>
            <div class="funnel-label">
              <b>{humanizeKey(s.step)}</b>
              <span class="dim small mono">{s.step}</span>
            </div>
            <div class="funnel-track" aria-hidden="true">
              <i style={{ width: `${Math.max(s.count > 0 ? 2 : 0, (s.count / max) * 100)}%` }} />
            </div>
            <div class="funnel-val">
              <b>{fmtNum(s.count)}</b>
              <small>
                {i === 0
                  ? "start"
                  : `${fmtPctValue(pctFirst)} of first${pctPrev !== null ? ` · ${fmtPctValue(pctPrev)} of previous` : ""}`}
              </small>
            </div>
          </div>
        );
      })}
    </div>
  );
}

export interface EngagementScreenProps {
  game: NavGame;
  server: string;
  tick: number;
}

export function EngagementScreen({ game, server, tick }: EngagementScreenProps) {
  const gameId = game.game_id;
  const [range, setRange] = useState<Range>("7d");
  const eng = useLoad(() => api.getEngagement(gameId, { server, range }), [gameId, server, range, tick]);

  const data = eng.data;
  const buckets = data ? (data.bucket_ms >= 86400000 ? "daily buckets" : "hourly buckets") : "";
  const xFormat = data && data.bucket_ms >= 86400000 ? fmtDate : fmtHM;

  const depChart = useMemo(() => {
    const pts = data?.departures || [];
    return {
      xs: pts.map((p) => p.ts),
      series: [{ label: "Departures", color: "#e28b4f", area: true, data: pts.map((p) => p.count) }],
    };
  }, [data]);

  const actChart = useMemo(() => {
    const pts = data?.activity || [];
    return {
      xs: pts.map((p) => p.ts),
      series: [{ label: "Active time", color: "#4db6d1", area: true, data: pts.map((p) => p.active_ms) }],
    };
  }, [data]);

  const totalDepartures = depChart.series[0].data.reduce((n, v) => n + (v || 0), 0);
  const totalActive = actChart.series[0].data.reduce((n, v) => n + (v || 0), 0);

  return (
    <div class="view">
      <Card className="filter-bar">
        <div class="row between">
          <div class="row">
            <span class="filter-label">Range</span>
            <Segmented<Range>
              ariaLabel="Engagement range"
              value={range}
              onChange={setRange}
              options={RANGE_WITH_ALL_OPTIONS}
            />
          </div>
          <span class="dim small">
            {rangeLabel(range)} · {server ? server : "all servers"}
            {data ? ` · source: ${data.source} · ${buckets}` : ""}
          </span>
        </div>
      </Card>

      {eng.error && !data ? (
        <ErrorNotice message={apiErrorMessage(eng.error)} onRetry={eng.reload} />
      ) : !data ? (
        <Card>
          <Loading label="Loading engagement…" />
        </Card>
      ) : (
        <>
          {eng.error && <ErrorNotice title="Refresh failed" message={apiErrorMessage(eng.error)} onRetry={eng.reload} />}

          <Card
            title="Funnel"
            sub={
              data.source === "mixed"
                ? "Counts per step over the selected range"
                : `Counts per step · ${rangeLabel(range)}`
            }
          >
            <Funnel steps={data.funnel || []} />
          </Card>

          <div class="grid2">
            <Card
              title="Departures over time"
              sub={`${plural(totalDepartures, "departure")} · ${buckets}`}
            >
              <Chart
                xs={depChart.xs}
                series={depChart.series}
                height={220}
                ariaLabel="Departures over time"
                xFormat={xFormat}
                yFormat={fmtValue}
                emptyText="No departures in this range."
              />
            </Card>
            <Card
              title="Active time over time"
              sub={`${fmtDuration(totalActive)} total active time · ${buckets}`}
            >
              <Chart
                xs={actChart.xs}
                series={actChart.series}
                height={220}
                ariaLabel="Active time over time"
                xFormat={xFormat}
                yFormat={(v) => (v <= 0 ? "0" : fmtDuration(v))}
                emptyText="No active time recorded in this range."
              />
            </Card>
          </div>
        </>
      )}
    </div>
  );
}
