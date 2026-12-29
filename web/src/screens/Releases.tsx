// Releases screen: per-release health metrics and a side-by-side comparison of
// two releases. See docs/reference/api-http.md "Releases and release comparison".

import { useEffect, useState } from "preact/hooks";
import type { ComponentChildren } from "preact";
import { api, apiErrorMessage } from "../api";
import type { NavGame, ReleaseRow } from "../api";
import { Card, EmptyNote, EmptyState, ErrorNotice, Loading, Pill, Segmented, Table, useLoad } from "../ui";
import { fmtAgo, fmtDateTime, fmtDuration, fmtNum, fmtPctValue, humanizeId, plural, shortHash } from "../format";
import {
  RANGE_WITH_ALL_OPTIONS,
  STATUS_ORDER,
  rangeLabel,
  statusLabel,
  type Range,
} from "./module-kit";

function releaseTypePill(type: string): ComponentChildren {
  if (type === "manifest") {
    return (
      <Pill tone="purple" tiny>
        Manifest
      </Pill>
    );
  }
  return (
    <Pill tone="info" tiny>
      Release
    </Pill>
  );
}

function releaseName(row: ReleaseRow): string {
  if (row.type === "manifest") return shortHash(row.release || row.manifest_hash);
  return row.release || "—";
}

function optionLabel(r: ReleaseRow, now: number): string {
  const name = r.type === "manifest" ? `manifest ${shortHash(r.release)}` : r.release || "(unnamed)";
  if (r.last_seen > 0) return `${name} · last seen ${fmtAgo(r.last_seen, now)}`;
  return `${name} · no runs in range`;
}

function Delta(props: {
  rel: number | null | undefined;
  base: number | null | undefined;
  format: (n: number) => string;
  higherIsBad?: boolean;
}) {
  const { rel, base } = props;
  if (typeof rel !== "number" || typeof base !== "number" || !isFinite(rel) || !isFinite(base)) {
    return <span class="dim">—</span>;
  }
  const d = rel - base;
  if (Math.abs(d) < 1e-9) return <span class="dim">0</span>;
  const higherIsBad = props.higherIsBad !== false;
  const tone = higherIsBad ? (d > 0 ? "crit-text" : "ok-text") : d > 0 ? "ok-text" : "crit-text";
  return (
    <span class={tone}>
      {d > 0 ? "+" : "−"}
      {props.format(Math.abs(d))}
    </span>
  );
}

function fmtSignedPp(n: number): string {
  const r = Math.round(n * 10) / 10;
  return `${Number.isInteger(r) ? r : r.toFixed(1)} pp`;
}

function fmtMsDelta(n: number): string {
  return `${fmtNum(Math.round(n))} ms`;
}

function fmtScoreVal(v: number | null | undefined): string {
  if (v === null || v === undefined || !isFinite(v)) return "—";
  return fmtNum(v);
}

export interface ReleasesScreenProps {
  game: NavGame;
  server: string;
  tick: number;
  now: number;
}

export function ReleasesScreen({ game, server, tick, now }: ReleasesScreenProps) {
  const gameId = game.game_id;
  const [range, setRange] = useState<Range>("30d");
  const [cmpRelease, setCmpRelease] = useState("");
  const [cmpBaseline, setCmpBaseline] = useState("");

  const list = useLoad(() => api.getReleases(gameId, { server, range }), [gameId, server, range, tick]);
  const releases = list.data?.releases || [];
  const releaseKey = releases.map((r) => r.release).join("\u0000");

  // Keep the compare selectors on valid releases; default to the two most
  // recent releases with runs when available.
  useEffect(() => {
    const ids = releases.map((r) => r.release);
    if (ids.length === 0) {
      if (cmpRelease) setCmpRelease("");
      if (cmpBaseline) setCmpBaseline("");
      return;
    }
    const runnable = releases.filter((r) => r.type !== "manifest");
    const pool = runnable.length >= 2 ? runnable : releases;
    let rel = cmpRelease;
    let base = cmpBaseline;
    if (!rel || !ids.includes(rel)) {
      rel = pool[0]?.release || "";
      const next = pool.find((r) => r.release !== rel) || releases.find((r) => r.release !== rel);
      base = next?.release || "";
    } else if (!base || !ids.includes(base) || base === rel) {
      const next = pool.find((r) => r.release !== rel) || releases.find((r) => r.release !== rel);
      base = next?.release || "";
    }
    if (rel !== cmpRelease) setCmpRelease(rel);
    if (base !== cmpBaseline) setCmpBaseline(base);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [releaseKey]);

  const canCompare = !!cmpRelease && !!cmpBaseline && cmpRelease !== cmpBaseline && releases.length >= 2;
  const cmp = useLoad(
    () =>
      canCompare
        ? api.compareReleases(gameId, { release: cmpRelease, baseline: cmpBaseline, server, range })
        : Promise.resolve(null),
    [gameId, server, range, cmpRelease, cmpBaseline, canCompare, tick],
  );

  const d = cmp.data;
  const relSummary: ReleaseRow | null = d ? d.comparison.core?.release || d.releases[d.release] || null : null;
  const baseSummary: ReleaseRow | null = d ? d.comparison.core?.baseline || d.releases[d.baseline] || null : null;

  const coreRows: { label: string; rel: number; base: number; format: (n: number) => string; delta?: (n: number) => string; higherIsBad?: boolean }[] =
    relSummary && baseSummary
      ? [
          { label: "Server runs", rel: relSummary.server_runs, base: baseSummary.server_runs, format: fmtNum },
          { label: "Client runs", rel: relSummary.client_runs, base: baseSummary.client_runs, format: fmtNum },
          { label: "Clean runs", rel: relSummary.clean_runs, base: baseSummary.clean_runs, format: fmtNum, higherIsBad: false },
          { label: "Unclean runs", rel: relSummary.unclean_runs, base: baseSummary.unclean_runs, format: fmtNum },
          { label: "Crash rate", rel: relSummary.crash_rate, base: baseSummary.crash_rate, format: fmtPctValue, delta: fmtSignedPp },
          { label: "Error events", rel: relSummary.error_events, base: baseSummary.error_events, format: fmtNum },
          { label: "Error groups", rel: relSummary.error_groups, base: baseSummary.error_groups, format: fmtNum },
          {
            label: "Mean session",
            rel: relSummary.mean_session_ms,
            base: baseSummary.mean_session_ms,
            format: (v) => (v > 0 ? fmtDuration(v) : "—"),
            delta: fmtMsDelta,
            higherIsBad: false,
          },
          { label: "Active players", rel: relSummary.active_players, base: baseSummary.active_players, format: fmtNum, higherIsBad: false },
        ]
      : [];

  // Participation statuses in display order, including any extra keys.
  const partRel = d?.comparison.participation?.release;
  const partBase = d?.comparison.participation?.baseline;
  const partKeys: string[] = [];
  if (partRel || partBase) {
    for (const k of STATUS_ORDER) partKeys.push(k);
    for (const src of [partRel?.counts, partBase?.counts]) {
      for (const k of Object.keys(src || {})) if (!partKeys.includes(k)) partKeys.push(k);
    }
  }
  const partHasData = (partRel?.total || 0) > 0 || (partBase?.total || 0) > 0;

  return (
    <div class="view">
      <Card className="filter-bar">
        <div class="row between">
          <div class="row">
            <span class="filter-label">Range</span>
            <Segmented<Range> ariaLabel="Release range" value={range} onChange={setRange} options={RANGE_WITH_ALL_OPTIONS} />
          </div>
          <span class="dim small">
            {rangeLabel(range)} · {server ? `server ${server}` : "all servers"}
            {list.data ? ` · source: ${list.data.source}` : ""}
          </span>
        </div>
      </Card>

      <Card
        title={
          <>
            Releases <span class="counter">{releases.length}</span>
          </>
        }
        sub={`${rangeLabel(range)} · ${server ? `server ${server}` : "all servers"} · newest activity first`}
        flush
      >
        {list.error && !list.data ? (
          <div class="card-section">
            <ErrorNotice message={apiErrorMessage(list.error)} onRetry={list.reload} />
          </div>
        ) : !list.data ? (
          <Loading label="Loading releases…" />
        ) : releases.length === 0 ? (
          <EmptyState
            icon="layers"
            title="No releases recorded"
            text="Releases appear here once servers or clients report runs, or after a manifest is registered. Try a wider range or another server."
          />
        ) : (
          <>
            {list.error && (
              <div class="card-inline-notice">
                <ErrorNotice title="Refresh failed" message={apiErrorMessage(list.error)} onRetry={list.reload} />
              </div>
            )}
            <Table
              caption="Release metrics"
              columns={[
                { label: "Release" },
                { label: "Type" },
                { label: "Server runs", num: true },
                { label: "Client runs", num: true },
                { label: "Clean", num: true },
                { label: "Unclean", num: true },
                { label: "Crash rate", num: true },
                { label: "Error events", num: true },
                { label: "Error groups", num: true },
                { label: "Mean session", num: true },
                { label: "Active players", num: true },
                { label: "First seen" },
                { label: "Last seen" },
              ]}
            >
              {releases.map((r) => (
                <tr key={`${r.type}:${r.release}`}>
                  <td>
                    <b class="mono" title={r.release}>
                      {releaseName(r)}
                    </b>
                    {r.type !== "manifest" && (r.app_version || r.build_id) && (
                      <small class="dim cmd-sub">
                        {r.app_version || "—"}
                        {r.build_id ? ` · build ${r.build_id}` : ""}
                      </small>
                    )}
                  </td>
                  <td>{releaseTypePill(r.type)}</td>
                  <td class="num">{fmtNum(r.server_runs)}</td>
                  <td class="num">{fmtNum(r.client_runs)}</td>
                  <td class="num">{fmtNum(r.clean_runs)}</td>
                  <td class="num">{fmtNum(r.unclean_runs)}</td>
                  <td class={`num${r.crash_rate >= 20 ? " crit-text" : r.crash_rate > 0 ? " warn-text" : ""}`}>
                    {fmtPctValue(r.crash_rate)}
                  </td>
                  <td class="num">{fmtNum(r.error_events)}</td>
                  <td class="num">{fmtNum(r.error_groups)}</td>
                  <td class="num">{r.mean_session_ms > 0 ? fmtDuration(r.mean_session_ms) : "—"}</td>
                  <td class="num">{fmtNum(r.active_players)}</td>
                  <td class="when" title={fmtDateTime(r.first_seen)}>
                    {r.first_seen > 0 ? fmtDateTime(r.first_seen) : "—"}
                  </td>
                  <td class="when" title={r.last_seen > 0 ? fmtDateTime(r.last_seen) : undefined}>
                    {r.last_seen > 0 ? fmtAgo(r.last_seen, now) : "—"}
                    {r.last_seen > 0 && <small>{fmtDateTime(r.last_seen)}</small>}
                  </td>
                </tr>
              ))}
            </Table>
          </>
        )}
      </Card>

      <Card
        title="Compare releases"
        sub={
          canCompare
            ? `${cmpRelease} vs baseline ${cmpBaseline} · ${rangeLabel(range)} · ${server ? `server ${server}` : "all servers"}`
            : "Compare health metrics, scores, participation and funnel between two releases."
        }
        actions={
          releases.length >= 2 ? (
            <div class="row compare-pickers">
              <label class="inline-select">
                <span class="filter-label">Release</span>
                <select aria-label="Release to compare" value={cmpRelease} onChange={(e) => setCmpRelease(e.currentTarget.value)}>
                  {releases.map((r) => (
                    <option key={`${r.type}:${r.release}`} value={r.release}>
                      {optionLabel(r, now)}
                    </option>
                  ))}
                </select>
              </label>
              <label class="inline-select">
                <span class="filter-label">Baseline</span>
                <select aria-label="Baseline release" value={cmpBaseline} onChange={(e) => setCmpBaseline(e.currentTarget.value)}>
                  {releases.map((r) => (
                    <option key={`${r.type}:${r.release}`} value={r.release}>
                      {optionLabel(r, now)}
                    </option>
                  ))}
                </select>
              </label>
            </div>
          ) : undefined
        }
      >
        {!list.data ? (
          <EmptyNote>Release metrics load first; the comparison uses the same range and server.</EmptyNote>
        ) : releases.length < 2 ? (
          <EmptyNote>At least two releases in range are needed to compare.</EmptyNote>
        ) : !canCompare ? (
          <EmptyNote>Choose a release and a baseline to compare.</EmptyNote>
        ) : cmp.error && !cmp.data ? (
          <ErrorNotice message={apiErrorMessage(cmp.error)} onRetry={cmp.reload} />
        ) : !d ? (
          <Loading label="Comparing releases…" />
        ) : (
          <div class="cmp-sections">
            {cmp.error && <ErrorNotice title="Refresh failed" message={apiErrorMessage(cmp.error)} onRetry={cmp.reload} />}
            {relSummary && baseSummary && (
              <div class="detail-section">
                <div class="subh">Core metrics</div>
                <Table
                  caption="Core metric comparison"
                  columns={[
                    { label: "Metric" },
                    { label: "Release", num: true },
                    { label: "Baseline", num: true },
                    { label: "Δ (release − baseline)", num: true },
                  ]}
                >
                  {coreRows.map((row) => (
                    <tr key={row.label}>
                      <td>{row.label}</td>
                      <td class="num">
                        <b>{row.format(row.rel)}</b>
                      </td>
                      <td class="num">{row.format(row.base)}</td>
                      <td class="num">
                        <Delta
                          rel={row.rel}
                          base={row.base}
                          format={row.delta || row.format}
                          higherIsBad={row.higherIsBad}
                        />
                      </td>
                    </tr>
                  ))}
                </Table>
              </div>
            )}

            {d.comparison.scores !== undefined && (
              <div class="detail-section">
                <div class="subh">Scores</div>
                {(d.comparison.scores || []).length === 0 ? (
                  <EmptyNote>No scores recorded for these releases in range.</EmptyNote>
                ) : (
                  <Table
                    caption="Score comparison"
                    columns={[
                      { label: "Activity" },
                      { label: "Rules version" },
                      { label: "Release n", num: true },
                      { label: "Release median", num: true },
                      { label: "Release p99", num: true },
                      { label: "Baseline n", num: true },
                      { label: "Baseline median", num: true },
                      { label: "Baseline p99", num: true },
                    ]}
                  >
                    {(d.comparison.scores || []).map((s) => (
                      <tr key={`${s.activity}:${s.rules_version}`}>
                        <td>
                          <b>{humanizeId(s.activity)}</b>
                        </td>
                        <td>
                          <span class="act-chip">{s.rules_version}</span>
                        </td>
                        <td class="num">{fmtScoreVal(s.release?.n)}</td>
                        <td class="num">
                          <b>{fmtScoreVal(s.release?.p50)}</b>
                        </td>
                        <td class="num">{fmtScoreVal(s.release?.p99)}</td>
                        <td class="num">{fmtScoreVal(s.baseline?.n)}</td>
                        <td class="num">{fmtScoreVal(s.baseline?.p50)}</td>
                        <td class="num">{fmtScoreVal(s.baseline?.p99)}</td>
                      </tr>
                    ))}
                  </Table>
                )}
                <div class="small dim cmp-foot">
                  {plural((d.comparison.scores || []).length, "series", "series")} · quantiles per activity and rules version;
                  score direction follows the manifest.
                </div>
              </div>
            )}

            {d.comparison.participation !== undefined && (
              <div class="detail-section">
                <div class="subh">Participation</div>
                {!partHasData ? (
                  <EmptyNote>No participation statuses recorded for these releases in range.</EmptyNote>
                ) : (
                  <Table
                    caption="Participation comparison"
                    columns={[
                      { label: "Status" },
                      { label: "Release count", num: true },
                      { label: "Release %", num: true },
                      { label: "Baseline count", num: true },
                      { label: "Baseline %", num: true },
                    ]}
                  >
                    {partKeys.map((k) => (
                      <tr key={k}>
                        <td>{statusLabel(k)}</td>
                        <td class="num">{fmtNum(partRel?.counts?.[k] || 0)}</td>
                        <td class="num">{fmtPctValue(partRel?.percentages?.[k] || 0)}</td>
                        <td class="num">{fmtNum(partBase?.counts?.[k] || 0)}</td>
                        <td class="num">{fmtPctValue(partBase?.percentages?.[k] || 0)}</td>
                      </tr>
                    ))}
                  </Table>
                )}
              </div>
            )}

            {d.comparison.engagement !== undefined && (
              <div class="detail-section">
                <div class="subh">Engagement funnel</div>
                {(d.comparison.engagement || []).length === 0 ? (
                  <EmptyNote>No funnel steps recorded for these releases in range.</EmptyNote>
                ) : (
                  <Table
                    caption="Engagement funnel comparison"
                    columns={[
                      { label: "Step" },
                      { label: "Release count", num: true },
                      { label: "Release conversion", num: true },
                      { label: "Baseline count", num: true },
                      { label: "Baseline conversion", num: true },
                    ]}
                  >
                    {(d.comparison.engagement || []).map((e) => (
                      <tr key={e.step}>
                        <td>
                          <b>{humanizeId(e.step)}</b>
                        </td>
                        <td class="num">{fmtNum(e.release?.count || 0)}</td>
                        <td class="num">{fmtPctValue(e.release?.conversion || 0)}</td>
                        <td class="num">{fmtNum(e.baseline?.count || 0)}</td>
                        <td class="num">{fmtPctValue(e.baseline?.conversion || 0)}</td>
                      </tr>
                    ))}
                  </Table>
                )}
              </div>
            )}
          </div>
        )}
      </Card>
    </div>
  );
}
