import { useState } from "preact/hooks";
import { api, apiErrorMessage } from "../api";
import type { NavGame, ParticipationResponse } from "../api";
import { Card, EmptyNote, EmptyState, ErrorNotice, Loading, Pill, Segmented, Table, useLoad } from "../ui";
import { fmtNum, fmtPctValue, humanizeId, plural } from "../format";
import { DEFAULT_RANGE_OPTIONS, STATUS_ORDER, STATUS_META, rangeLabel, statusColor, statusLabel, type Range } from "./module-kit";

function StackedBar(props: { counts: Record<string, number>; total: number }) {
  const total = props.total || 1;
  const parts = STATUS_ORDER.map((st) => ({
    status: st,
    count: props.counts[st] || 0,
    color: statusColor(st),
  })).filter((p) => p.count > 0);
  if (parts.length === 0) return <div class="stacked stacked-empty" aria-hidden="true" />;
  return (
    <div
      class="stacked"
      role="img"
      aria-label={parts.map((p) => `${statusLabel(p.status)} ${p.count}`).join(", ")}
    >
      {parts.map((p) => (
        <i
          key={p.status}
          style={{ width: `${(p.count / total) * 100}%`, background: p.color }}
          title={`${statusLabel(p.status)}: ${fmtNum(p.count)} (${fmtPctValue((p.count / total) * 100)})`}
        />
      ))}
    </div>
  );
}

function ParticipationSummary({ data }: { data: ParticipationResponse }) {
  return (
    <>
      <div class="row between">
        <div>
          <div class="card-title">
            Round participation <span class="counter">{fmtNum(data.total)}</span>
          </div>
          <div class="card-sub">
            {plural(data.total, "player-round")} · counts by classifier status
          </div>
        </div>
        <Pill tone={data.source === "aggregate" ? "warn" : "neutral"} tiny>
          Source: {data.source}
        </Pill>
      </div>
      <div class="part-bar-wrap">
        <StackedBar counts={data.counts || {}} total={data.total} />
        <div class="legend part-legend">
          {STATUS_ORDER.map((st) => {
            const c = data.counts?.[st] || 0;
            const p = data.percentages?.[st] || 0;
            return (
              <span key={st}>
                <i style={{ background: statusColor(st) }} />
                {statusLabel(st)} <b class="legend-val">{fmtNum(c)}</b>
                <span class="dim">({fmtPctValue(p)})</span>
              </span>
            );
          })}
        </div>
      </div>
      <div class="count-grid">
        {STATUS_ORDER.map((st) => {
          const c = data.counts?.[st] || 0;
          const p = data.percentages?.[st] || 0;
          return (
            <div class="count-tile" key={st}>
              <div class="count-top">
                <i style={{ background: statusColor(st) }} />
                <span>{statusLabel(st)}</span>
              </div>
              <div class="count-num">{fmtNum(c)}</div>
              <div class="count-pct">{fmtPctValue(p)} of player-rounds</div>
            </div>
          );
        })}
      </div>
    </>
  );
}

export interface ParticipationScreenProps {
  game: NavGame;
  server: string;
  tick: number;
}

export function ParticipationScreen({ game, server, tick }: ParticipationScreenProps) {
  const gameId = game.game_id;
  const [range, setRange] = useState<Range>("30d");
  const part = useLoad(
    () => api.getParticipation(gameId, { server, range, release: "" }),
    [gameId, server, range, tick],
  );

  const data = part.data;

  return (
    <div class="view">
      <Card className="filter-bar">
        <div class="row between">
          <div class="row">
            <span class="filter-label">Range</span>
            <Segmented<Range>
              ariaLabel="Participation range"
              value={range}
              onChange={setRange}
              options={DEFAULT_RANGE_OPTIONS}
            />
          </div>
          <span class="dim small">
            {rangeLabel(range)} · {server ? server : "all servers"}
          </span>
        </div>
      </Card>

      {part.error && !data ? (
        <ErrorNotice message={apiErrorMessage(part.error)} onRetry={part.reload} />
      ) : !data ? (
        <Card>
          <Loading label="Loading participation…" />
        </Card>
      ) : (
        <>
          {part.error && <ErrorNotice title="Refresh failed" message={apiErrorMessage(part.error)} onRetry={part.reload} />}
          {data.total === 0 ? (
            <Card>
              <EmptyState
                icon="activity"
                title="No participation recorded"
                text="No player-rounds with a participation status were recorded in this range. Try a wider range or another server."
              />
            </Card>
          ) : (
            <>
              <Card>
                <ParticipationSummary data={data} />
              </Card>
              <Card title="By activity" sub="Status mix for each activity and rules version" flush>
                {(data.by_activity || []).length === 0 ? (
                  <EmptyNote>No activity breakdown was returned.</EmptyNote>
                ) : (
                  <Table
                    caption="Participation by activity"
                    columns={[
                      { label: "Activity" },
                      { label: "Rules version" },
                      { label: "Player-rounds", num: true },
                      { label: "Status mix" },
                      ...STATUS_ORDER.map((st) => ({ label: STATUS_META[st].label, num: true })),
                    ]}
                  >
                    {data.by_activity.map((a) => (
                      <tr key={`${a.activity}\u0000${a.rules_version}`}>
                        <td>
                          <b>{humanizeId(a.activity)}</b>
                        </td>
                        <td>
                          <span class="act-chip">{a.rules_version}</span>
                        </td>
                        <td class="num">{fmtNum(a.n)}</td>
                        <td class="mix-cell">
                          <div class="stacked small">
                            {STATUS_ORDER.map((st) => {
                              const c = a.counts?.[st] || 0;
                              if (c <= 0) return null;
                              return (
                                <i
                                  key={st}
                                  style={{ width: `${(c / Math.max(1, a.n)) * 100}%`, background: statusColor(st) }}
                                  title={`${statusLabel(st)}: ${c}`}
                                />
                              );
                            })}
                          </div>
                        </td>
                        {STATUS_ORDER.map((st) => {
                          const c = a.counts?.[st] || 0;
                          const p = a.percentages?.[st] || 0;
                          return (
                            <td class="num">
                              {c > 0 ? (
                                <>
                                  {fmtNum(c)} <span class="dim small">({fmtPctValue(p)})</span>
                                </>
                              ) : (
                                <span class="dim">0</span>
                              )}
                            </td>
                          );
                        })}
                      </tr>
                    ))}
                  </Table>
                )}
              </Card>
            </>
          )}
        </>
      )}
    </div>
  );
}
