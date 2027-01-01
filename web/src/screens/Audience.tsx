// Audience screen: install counts, daily activity and frame-rate health.
// Installs are not people; diagnostics-class records only. See
// docs/reference/api-http.md "Audience".

import { useState } from "preact/hooks";
import { api, apiErrorMessage } from "../api";
import type {
  AudienceInstallsResponse,
  AudiencePerformanceGroup,
  AudiencePerformanceResponse,
  NavGame,
} from "../api";
import { Card, EmptyNote, EmptyState, ErrorNotice, Loading, Segmented, Table, useLoad } from "../ui";
import { fmtDate, fmtNum, fmtPctValue, fmtValue, humanizeId, plural } from "../format";
import { BarList } from "./module-kit";

type AudienceTab = "installs" | "performance";
type AudienceRange = "7d" | "30d" | "90d";
type PerformanceRange = "7d" | "30d";
type GroupBy = "platform" | "release" | "gpu" | "os_version";

const TABS: { value: AudienceTab; label: string }[] = [
  { value: "installs", label: "Installs" },
  { value: "performance", label: "Performance" },
];

const INSTALL_RANGES: { value: AudienceRange; label: string }[] = [
  { value: "7d", label: "7d" },
  { value: "30d", label: "30d" },
  { value: "90d", label: "90d" },
];

const PERFORMANCE_RANGES: { value: AudienceRange; label: string }[] = [
  { value: "7d", label: "7d" },
  { value: "30d", label: "30d" },
];

const GROUP_BY_OPTIONS: { value: GroupBy; label: string }[] = [
  { value: "platform", label: "Platform" },
  { value: "release", label: "Release" },
  { value: "gpu", label: "GPU" },
  { value: "os_version", label: "OS version" },
];

const GROUP_COLUMN_LABEL: Record<GroupBy, string> = {
  platform: "Platform",
  release: "Release",
  gpu: "GPU",
  os_version: "OS version",
};

const DASH = "-";

function dashNum(n: number | null | undefined): string {
  return n === null || n === undefined || !isFinite(n) ? DASH : fmtNum(n);
}

function dashFps(n: number | null | undefined): string {
  return n === null || n === undefined || !isFinite(n) ? DASH : fmtValue(n);
}

function dashPct(n: number | null | undefined): string {
  return n === null || n === undefined || !isFinite(n) ? DASH : fmtPctValue(n);
}

function dayShort(day: string): string {
  return day.length >= 10 ? day.slice(5) : day;
}

function StackedDailyBars(props: { daily: AudienceInstallsResponse["daily"] }) {
  const daily = props.daily;
  if (daily.length === 0) return <EmptyNote>No activity in this range.</EmptyNote>;
  const W = 1000;
  const H = 140;
  const n = daily.length;
  const slot = W / n;
  const barW = Math.max(1, slot * 0.7);
  const maxTotal = Math.max(1, ...daily.map((d) => d.new + d.returning));
  const mid = daily[Math.floor((n - 1) / 2)];
  const last = daily[n - 1];

  return (
    <div>
      <div class="row small" style={{ gap: "14px", marginBottom: "8px" }}>
        <span>
          <i
            style={{
              display: "inline-block",
              width: "9px",
              height: "9px",
              borderRadius: "2px",
              background: "#6b8afd",
              marginRight: "5px",
            }}
          />
          New
        </span>
        <span>
          <i
            style={{
              display: "inline-block",
              width: "9px",
              height: "9px",
              borderRadius: "2px",
              background: "#4db6d1",
              marginRight: "5px",
            }}
          />
          Returning
        </span>
      </div>
      <svg
        width="100%"
        height="170"
        viewBox={`0 0 ${W} ${H}`}
        preserveAspectRatio="none"
        role="img"
        aria-label={`Daily active installs over ${plural(n, "day")}: new and returning`}
        style={{ display: "block", overflow: "visible" }}
      >
        {daily.map((d, i) => {
          const total = d.new + d.returning;
          const x = i * slot + (slot - barW) / 2;
          const totalH = (total / maxTotal) * H;
          const newH = (d.new / maxTotal) * H;
          const retH = totalH - newH;
          return (
            <g key={d.day}>
              <rect x={x} y={H - totalH} width={barW} height={retH} fill="#4db6d1" />
              <rect x={x} y={H - newH} width={barW} height={newH} fill="#6b8afd" />
              <rect x={i * slot} y={0} width={slot} height={H} fill="transparent">
                <title>{`${d.day}: ${fmtNum(d.new)} new, ${fmtNum(d.returning)} returning`}</title>
              </rect>
            </g>
          );
        })}
      </svg>
      <div class="row between small dim" style={{ marginTop: "4px" }}>
        <span>{daily[0]?.day || ""}</span>
        {n > 2 && <span>{mid?.day || ""}</span>}
        <span>{last?.day || ""}</span>
      </div>
    </div>
  );
}

function InstallsView(props: {
  data: AudienceInstallsResponse | null;
  error: Error | null;
  reload: () => void;
  range: AudienceRange;
}) {
  const { data, error, reload, range } = props;
  if (error && !data) {
    return <ErrorNotice message={apiErrorMessage(error)} onRetry={reload} />;
  }
  if (!data) {
    return (
      <Card>
        <Loading label="Loading installs…" />
      </Card>
    );
  }
  const k = data.kpis;
  const platformItems = data.by_platform.map((r) => ({
    label: r.key ? humanizeId(r.key) : DASH,
    value: r.installs,
    color: "#6b8afd",
  }));
  const releaseItems = data.by_release.map((r) => ({
    label: r.key === "other" ? "Other" : r.key || DASH,
    value: r.installs,
    color: "#9a7ae6",
  }));

  return (
    <>
      {error && <ErrorNotice title="Refresh failed" message={apiErrorMessage(error)} onRetry={reload} />}

      <div class="kpis kpis-4">
        <div class="kpi">
          <div class="kpi-top">Total installs</div>
          <div class="kpi-num">{fmtNum(k.total_installs)}</div>
          <div class="kpi-sub">
            {data.since_ms ? `First seen ${fmtDate(data.since_ms)}` : "No installs recorded yet"}
          </div>
        </div>
        <div class="kpi">
          <div class="kpi-top">New · {range}</div>
          <div class="kpi-num">{fmtNum(k.new)}</div>
          <div class="kpi-sub">Prior {range}: {dashNum(k.new_prior)}</div>
        </div>
        <div class="kpi">
          <div class="kpi-top">Active today</div>
          <div class="kpi-num">{fmtNum(k.active_today)}</div>
          <div class="kpi-sub">{plural(k.new_today, "new install")}</div>
        </div>
        <div class="kpi">
          <div class="kpi-top">Active · 30d</div>
          <div class="kpi-num">{fmtNum(k.active_30d)}</div>
          <div class="kpi-sub">{dashPct(k.returning_30d_pct)} returning</div>
        </div>
      </div>

      <Card title="Daily active installs" sub={`New and returning installs per day · last ${range}`} flush>
        <div class="card-section">
          <StackedDailyBars daily={data.daily} />
        </div>
        <div class="card-section" style={{ paddingTop: "0" }}>
          <div class="small dim">Counts installs, not people. Excludes players who turned off diagnostics.</div>
        </div>
      </Card>

      <div class="grid2">
        <Card title="By platform" sub={`Distinct active installs · last ${range}`}>
          <BarList items={platformItems} empty="No installs in this range." />
        </Card>
        <Card title="By release" sub={`Distinct active installs · last ${range}`}>
          <BarList items={releaseItems} empty="No installs in this range." />
        </Card>
      </div>
    </>
  );
}

function PerformanceView(props: {
  data: AudiencePerformanceResponse | null;
  error: Error | null;
  reload: () => void;
  groupBy: GroupBy;
  range: PerformanceRange;
  onGroupBy: (value: GroupBy) => void;
}) {
  const { data, error, reload, groupBy, range, onGroupBy } = props;
  if (error && !data) {
    return <ErrorNotice message={apiErrorMessage(error)} onRetry={reload} />;
  }
  if (!data) {
    return (
      <Card>
        <Loading label="Loading performance…" />
      </Card>
    );
  }
  const k = data.kpis;
  const groups = data.groups || [];
  const empty = k.installs_reporting === 0 || groups.length === 0;
  const groupLabel = (g: AudiencePerformanceGroup): string => {
    if (groupBy === "platform") return g.key ? humanizeId(g.key) : DASH;
    if (groupBy === "gpu" || groupBy === "os_version") {
      if (g.key === "unknown") return "Unknown";
      return g.key || DASH;
    }
    if (g.key === "other") return "Other";
    return g.key || DASH;
  };

  return (
    <>
      {error && <ErrorNotice title="Refresh failed" message={apiErrorMessage(error)} onRetry={reload} />}

      <Card>
        <div class="row between">
          <div class="row">
            <span class="filter-label">Group by</span>
            <Segmented<GroupBy>
              ariaLabel="Performance grouping"
              value={groupBy}
              onChange={onGroupBy}
              options={GROUP_BY_OPTIONS}
            />
          </div>
          <span class="dim small">Last {range} · client frame-rate samples</span>
        </div>
      </Card>

      {empty ? (
        <Card>
          <EmptyState
            icon="activity"
            title="No frame-rate data in this range."
            text="Frame-rate samples appear once client runs report them with diagnostics enabled."
          />
        </Card>
      ) : (
        <>
          <div class="kpis kpis-3">
            <div class="kpi">
              <div class="kpi-top">Median FPS</div>
              <div class="kpi-num">{dashFps(k.median_fps)}</div>
              <div class="kpi-sub">Across {plural(k.installs_reporting, "reporting install")}</div>
            </div>
            <div class="kpi">
              <div class="kpi-top">Slow-end FPS</div>
              <div class="kpi-num">{dashFps(k.slow_end_fps)}</div>
              <div class="kpi-sub">95% of frames beat this</div>
            </div>
            <div class="kpi">
              <div class="kpi-top">Slow-end under 30 FPS</div>
              <div class="kpi-num">{dashPct(k.pct_under_30)}</div>
              <div class="kpi-sub">of reporting installs</div>
            </div>
          </div>

          <Card title="By group" sub={`Last ${range} · sorted by reporting installs`} flush>
            <Table
              caption="Frame-rate performance by group"
              columns={[
                { label: GROUP_COLUMN_LABEL[groupBy] },
                { label: "Installs", num: true },
                { label: "Median FPS", num: true },
                { label: "Slow-end FPS", num: true },
                { label: "Crash rate", num: true },
              ]}
            >
              {groups.map((g) => {
                const crash = g.crash_rate_pct;
                return (
                  <tr key={g.key || "(empty)"}>
                    <td>
                      <b>{groupLabel(g)}</b>
                    </td>
                    <td class="num">{fmtNum(g.installs)}</td>
                    <td class="num">{dashFps(g.median_fps)}</td>
                    <td class="num">{dashFps(g.slow_end_fps)}</td>
                    <td
                      class={`num${
                        crash !== null && crash >= 20 ? " crit-text" : crash !== null && crash > 0 ? " warn-text" : ""
                      }`}
                    >
                      {dashPct(crash)}
                    </td>
                  </tr>
                );
              })}
            </Table>
            <div class="card-section" style={{ paddingTop: "6px" }}>
              <div class="small dim">
                Slow-end is the FPS that 95% of frames beat, typical across reporting windows.
              </div>
            </div>
          </Card>
        </>
      )}
    </>
  );
}

export interface AudienceScreenProps {
  game: NavGame;
  server: string;
  tick: number;
  now: number;
}

export function AudienceScreen({ game, tick }: AudienceScreenProps) {
  const gameId = game.game_id;
  const [tab, setTab] = useState<AudienceTab>("installs");
  const [range, setRange] = useState<AudienceRange>("30d");
  const [platform, setPlatform] = useState("");
  const [release, setRelease] = useState("");
  const [groupBy, setGroupBy] = useState<GroupBy>("platform");

  const installs = useLoad(
    () => api.getAudienceInstalls(gameId, { range, platform, release }),
    [gameId, range, platform, release, tick],
  );
  // Performance has no 90d range; on Installs 90d keep polling performance
  // with its nearest valid range so the request never fails in the background.
  const perfRange: PerformanceRange = range === "90d" ? "30d" : range;
  const perf = useLoad(
    () => api.getAudiencePerformance(gameId, { range: perfRange, platform, release, group_by: groupBy }),
    [gameId, perfRange, platform, release, groupBy, tick],
  );

  const active = tab === "installs" ? installs.data : perf.data;
  const rawPlatforms = active?.platforms || [];
  const rawReleases = active?.releases || [];
  const platforms = platform && !rawPlatforms.includes(platform) ? [platform, ...rawPlatforms] : rawPlatforms;
  const releases = release && !rawReleases.includes(release) ? [release, ...rawReleases] : rawReleases;

  const onTab = (next: AudienceTab) => {
    setTab(next);
    if (next === "performance" && range === "90d") setRange("30d");
  };

  return (
    <div class="view">
      <Card className="filter-bar">
        <div class="row between">
          <Segmented<AudienceTab> ariaLabel="Audience view" value={tab} onChange={onTab} options={TABS} />
          <div class="row">
            <span class="filter-label">Range</span>
            <Segmented<AudienceRange>
              ariaLabel="Audience range"
              value={range}
              onChange={(v) => {
                if (tab === "performance" && v === "90d") {
                  setRange("30d");
                  return;
                }
                setRange(v);
              }}
              options={tab === "installs" ? INSTALL_RANGES : PERFORMANCE_RANGES}
            />
          </div>
        </div>
        <div class="row" style={{ marginTop: "10px" }}>
          <label class="inline-select">
            <span class="filter-label">Platform</span>
            <select aria-label="Platform filter" value={platform} onChange={(e) => setPlatform(e.currentTarget.value)}>
              <option value="">All</option>
              {platforms.map((p) => (
                <option key={p} value={p}>
                  {humanizeId(p)}
                </option>
              ))}
            </select>
          </label>
          <label class="inline-select">
            <span class="filter-label">Release</span>
            <select aria-label="Release filter" value={release} onChange={(e) => setRelease(e.currentTarget.value)}>
              <option value="">All</option>
              {releases.map((r) => (
                <option key={r} value={r}>
                  {r}
                </option>
              ))}
            </select>
          </label>
        </div>
      </Card>

      {tab === "installs" ? (
        <InstallsView data={installs.data} error={installs.error} reload={installs.reload} range={range} />
      ) : (
        <PerformanceView
          data={perf.data}
          error={perf.error}
          reload={perf.reload}
          groupBy={groupBy}
          range={perfRange}
          onGroupBy={setGroupBy}
        />
      )}
    </div>
  );
}
