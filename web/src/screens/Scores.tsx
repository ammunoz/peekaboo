import { useEffect, useMemo, useState } from "preact/hooks";
import { api, apiErrorMessage } from "../api";
import type { NavGame, ScoreSeries, ScoreStat } from "../api";
import { Button, Card, EmptyNote, EmptyState, ErrorNotice, Loading, Pill, Segmented, Table, useLoad } from "../ui";
import { fmtNum, fmtPctValue, fmtValue, humanizeId, humanizeKey, plural, scoreDirectionLabel } from "../format";
import { DEFAULT_RANGE_OPTIONS, QuantileBar, SERIES_COLORS, rangeLabel, type Range } from "./module-kit";

function StatTable({ stats }: { stats: ScoreStat[] }) {
  if (!stats || stats.length === 0) return <EmptyNote>No stats were reported for this activity.</EmptyNote>;
  return (
    <Table
      caption="Stat summaries"
      columns={[
        { label: "Stat" },
        { label: "Type" },
        { label: "n", num: true },
        { label: "Rate / median", num: true },
        { label: "Spread" },
      ]}
    >
      {stats.map((st) => {
        const isFlag = st.type === "flag";
        const rate = isFlag
          ? st.rate !== undefined
            ? st.rate
            : st.n > 0 && st.sum !== undefined
              ? st.sum / st.n
              : 0
          : 0;
        return (
          <tr key={st.metric || st.key}>
            <td>
              <b>{humanizeKey(st.key)}</b>
              <div class="dim small mono">{st.key}</div>
            </td>
            <td>
              <Pill tone={isFlag ? "info" : "purple"} tiny>
                {isFlag ? "Flag" : "Number"}
              </Pill>
            </td>
            <td class="num">{fmtNum(st.n)}</td>
            <td class="num">
              {isFlag ? (
                <b>{fmtPctValue(rate * 100)}</b>
              ) : (
                <b>{fmtValue(st.p50)}</b>
              )}
            </td>
            <td class="small muted">
              {isFlag
                ? `${fmtValue(st.sum ?? 0)} of ${fmtNum(st.n)} true`
                : `p01 ${fmtValue(st.p01)} · p99 ${fmtValue(st.p99)} · min ${fmtValue(st.min)} · max ${fmtValue(st.max)}`}
            </td>
          </tr>
        );
      })}
    </Table>
  );
}

function PlayerScoresTable({ series, identity }: { series: ScoreSeries; identity: string }) {
  const players = series.players || [];
  const seat = identity !== "persistent";
  const title = seat
    ? "Per-seat players · raw data, last 90 days"
    : "Per-player scores";
  if (players.length === 0) {
    return (
      <div class="detail-section">
        <div class="subh">{title}</div>
        <EmptyNote>No per-player scores recorded for this series in this range.</EmptyNote>
      </div>
    );
  }
  return (
    <div class="detail-section">
      <div class="subh">{title}</div>
      <Table
        caption={title}
        columns={[
          { label: seat ? "Seat (player_ref)" : "Player" },
          { label: "Scores", num: true },
          { label: "Min", num: true },
          { label: "Lowest 1%", num: true },
          { label: "Median", num: true },
          { label: "Highest 1%", num: true },
          { label: "Max", num: true },
        ]}
      >
        {players.map((p) => {
          const q = p.score;
          return (
            <tr key={p.player_ref}>
              <td class="mono">{p.player_ref || "—"}</td>
              <td class="num">{fmtNum(p.n)}</td>
              {q ? (
                <>
                  <td class="num">{fmtValue(q.min)}</td>
                  <td class="num">{fmtValue(q.p01)}</td>
                  <td class="num">
                    <b>{fmtValue(q.p50)}</b>
                  </td>
                  <td class="num">{fmtValue(q.p99)}</td>
                  <td class="num">{fmtValue(q.max)}</td>
                </>
              ) : (
                <td colSpan={5} class="dim">
                  No score recorded
                </td>
              )}
            </tr>
          );
        })}
      </Table>
      {seat && (
        <div class="card-foot">
          Seat identity is per-server and never joined across servers. Per-seat figures use raw rounds and cover at most the last 90 days.
        </div>
      )}
    </div>
  );
}

function SeriesCard(props: {
  series: ScoreSeries;
  identity: string;
  perPlayer: boolean;
  index: number;
}) {
  const { series, identity, perPlayer, index } = props;
  const higher = series.score_direction !== "lower";
  return (
    <Card
      title={
        <>
          {humanizeId(series.activity)} <span class="act-chip">{series.rules_version}</span>
        </>
      }
      sub={
        <span class="row">
          <Pill tone={higher ? "ok" : "info"} tiny>
            {scoreDirectionLabel(series.score_direction)}
          </Pill>
          <span>
            {plural(series.n, "score")}
          </span>
        </span>
      }
      actions={
        <div class="row">
          {series.low_sample && (
            <Pill tone="warn" tiny title="Fewer than 100 scores: treat these figures as directional">
              Low sample · n &lt; 100
            </Pill>
          )}
          <div class="score-count">
            <b>{fmtNum(series.n)}</b>
            <small>scores</small>
          </div>
        </div>
      }
    >
      <div class="score-block">
        <div class="subh">Score distribution</div>
        {series.score ? (
          <>
            <QuantileBar q={series.score} color={SERIES_COLORS[index % SERIES_COLORS.length]} />
            <div class="dim small">
              Range {fmtValue(series.score.min)} to {fmtValue(series.score.max)} · {plural(series.score.n, "score")}
            </div>
          </>
        ) : (
          <EmptyNote>
            No score was recorded for this series in this range{series.stats.length > 0 ? "; stats below still count rounds without a score." : "."}
          </EmptyNote>
        )}
      </div>

      <div class="detail-section">
        <div class="subh">Stats</div>
        <StatTable stats={series.stats || []} />
      </div>

      {perPlayer && <PlayerScoresTable series={series} identity={identity} />}
    </Card>
  );
}

export interface ScoresScreenProps {
  game: NavGame;
  server: string;
  tick: number;
}

export function ScoresScreen({ game, server, tick }: ScoresScreenProps) {
  const gameId = game.game_id;
  const [range, setRange] = useState<Range>("30d");
  const [activity, setActivity] = useState("");
  const [rulesVersion, setRulesVersion] = useState("");
  const [releaseInput, setReleaseInput] = useState("");
  const [release, setRelease] = useState("");
  const [seatPlayers, setSeatPlayers] = useState(false);

  // Facet query: unfiltered by activity/rules, used only to populate selectors.
  const facet = useLoad(
    () => api.getScores(gameId, { server, range, metric: "score" }),
    [gameId, server, range, tick],
  );
  const [identity, setIdentity] = useState("seat");
  const perPlayer = identity === "persistent" ? true : seatPlayers;

  const res = useLoad(
    () => api.getScores(gameId, { server, range, activity, rules_version: rulesVersion, release, per_player: perPlayer }),
    [gameId, server, range, activity, rulesVersion, release, perPlayer, tick],
  );

  useEffect(() => {
    const id = facet.data?.identity || res.data?.identity;
    if (id && id !== identity) setIdentity(id);
  }, [facet.data, res.data, identity]);

  const facetSeries = facet.data?.series || [];
  const activityOptions = useMemo(() => {
    const set = new Set<string>();
    for (const s of facetSeries) set.add(s.activity);
    return [...set].sort();
  }, [facetSeries]);
  const rulesOptions = useMemo(() => {
    const set = new Set<string>();
    for (const s of facetSeries) {
      if (!activity || s.activity === activity) set.add(s.rules_version);
    }
    return [...set].sort();
  }, [facetSeries, activity]);

  useEffect(() => {
    if (activity && activityOptions.length > 0 && !activityOptions.includes(activity)) setActivity("");
  }, [activityOptions, activity]);

  useEffect(() => {
    if (rulesVersion && !rulesOptions.includes(rulesVersion)) setRulesVersion("");
  }, [rulesOptions, rulesVersion]);

  const series = res.data?.series || [];
  const source = res.data?.source || "";
  const loadingFirst = !res.data && !res.error;

  return (
    <div class="view">
      <Card className="filter-bar">
        <div class="row between">
          <div class="row">
            <span class="filter-label">Range</span>
            <Segmented<Range>
              ariaLabel="Score range"
              value={range}
              onChange={setRange}
              options={DEFAULT_RANGE_OPTIONS}
            />
            <span class="filter-label">Activity</span>
            <label class="inline-select">
              <span class="sr-only">Activity</span>
              <select value={activity} onChange={(e) => setActivity(e.currentTarget.value)}>
                <option value="">All activities</option>
                {activityOptions.map((a) => (
                  <option key={a} value={a}>
                    {humanizeId(a)}
                  </option>
                ))}
              </select>
            </label>
            <span class="filter-label">Rules</span>
            <label class="inline-select">
              <span class="sr-only">Rules version</span>
              <select value={rulesVersion} onChange={(e) => setRulesVersion(e.currentTarget.value)}>
                <option value="">All rules versions</option>
                {rulesOptions.map((r) => (
                  <option key={r} value={r}>
                    {r}
                  </option>
                ))}
              </select>
            </label>
            <form
              class="row"
              onSubmit={(e) => {
                e.preventDefault();
                setRelease(releaseInput.trim());
              }}
            >
              <label class="inline-input">
                <span class="sr-only">Release</span>
                <input
                  type="text"
                  value={releaseInput}
                  placeholder="All releases"
                  aria-label="Release filter"
                  onInput={(e) => setReleaseInput(e.currentTarget.value)}
                />
              </label>
              <Button size="sm" type="submit">
                Apply
              </Button>
              {release && (
                <Button size="sm" variant="ghost" onClick={() => { setReleaseInput(""); setRelease(""); }}>
                  Clear
                </Button>
              )}
            </form>
          </div>
          <div class="row">
            {identity === "persistent" ? (
              <span class="dim small">Persistent identity · per-player table included</span>
            ) : (
              <label class="check-row" title="Seat figures are raw only and clamped to the last 90 days">
                <input
                  type="checkbox"
                  checked={seatPlayers}
                  onChange={(e) => setSeatPlayers(e.currentTarget.checked)}
                />
                <span>Show per-seat players (90 days)</span>
              </label>
            )}
          </div>
        </div>
        <div class="row between filter-foot">
          <span class="dim small">
            {rangeLabel(range)}
            {server ? ` · ${server}` : " · all servers"}
            {release ? ` · release ${release}` : ""}
            {res.data ? ` · source: ${source}` : ""}
          </span>
          <span class="row">
            <Pill tone={identity === "persistent" ? "info" : "neutral"} tiny>
              {identity === "persistent" ? "Persistent identity" : "Seat identity"}
            </Pill>
            {res.data?.source === "aggregate" && (
              <Pill tone="warn" tiny title="Quantiles come from aggregated histograms for ranges over 90 days">
                Aggregated quantiles
              </Pill>
            )}
          </span>
        </div>
      </Card>

      {res.error && !res.data ? (
        <ErrorNotice message={apiErrorMessage(res.error)} onRetry={res.reload} />
      ) : loadingFirst ? (
        <Card>
          <Loading label="Loading scores…" />
        </Card>
      ) : (
        <>
          {res.error && <ErrorNotice title="Refresh failed" message={apiErrorMessage(res.error)} onRetry={res.reload} />}
          {series.length === 0 ? (
            <Card>
              <EmptyState
                icon="gamepad"
                title="No scores recorded"
                text="No scores match these filters. Try a wider range, another activity or another server."
              />
            </Card>
          ) : (
            <div class="stack">
              {series.map((s, i) => (
                <SeriesCard key={`${s.activity}\u0000${s.rules_version}`} series={s} identity={identity} perPlayer={perPlayer} index={i} />
              ))}
            </div>
          )}
        </>
      )}
    </div>
  );
}
