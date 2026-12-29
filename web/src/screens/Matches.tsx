import { useState } from "preact/hooks";
import { api, apiErrorMessage } from "../api";
import type { NavGame } from "../api";
import { Card, EmptyState, ErrorNotice, Loading, Pill, Segmented, Table, useLoad } from "../ui";
import { fmtDateTime, fmtDuration, fmtNum, humanizeId, plural } from "../format";
import { RANGE_WITH_ALL_OPTIONS, rangeLabel, type Range } from "./module-kit";

export interface MatchesScreenProps {
  game: NavGame;
  server: string;
  tick: number;
}

export function MatchesScreen({ game, server, tick }: MatchesScreenProps) {
  const gameId = game.game_id;
  const [range, setRange] = useState<Range>("7d");
  const matches = useLoad(() => api.getMatches(gameId, { server, range }), [gameId, server, range, tick]);
  const list = matches.data?.matches || [];

  return (
    <div class="view">
      <Card className="filter-bar">
        <div class="row between">
          <div class="row">
            <span class="filter-label">Range</span>
            <Segmented<Range>
              ariaLabel="Match range"
              value={range}
              onChange={setRange}
              options={RANGE_WITH_ALL_OPTIONS}
            />
          </div>
          <span class="dim small">
            {rangeLabel(range)} · {server ? server : "all servers"} · newest first, up to 200
          </span>
        </div>
      </Card>

      {matches.error && !matches.data ? (
        <ErrorNotice message={apiErrorMessage(matches.error)} onRetry={matches.reload} />
      ) : !matches.data ? (
        <Card>
          <Loading label="Loading matches…" />
        </Card>
      ) : (
        <Card
          title={
            <>
              Matches <span class="counter">{fmtNum(list.length)}</span>
            </>
          }
          sub={`${rangeLabel(range)} · ${server ? server : "all servers"} · ${plural(list.length, "match")} shown`}
          flush
        >
          {matches.error && (
            <div class="card-inline-notice">
              <ErrorNotice title="Refresh failed" message={apiErrorMessage(matches.error)} onRetry={matches.reload} />
            </div>
          )}
          {list.length === 0 ? (
            <EmptyState
              icon="layers"
              title="No matches recorded"
              text="Matches appear here once a server reports them. Try a wider range or another server."
            />
          ) : (
            <Table
              caption="Matches"
              columns={[
                { label: "Match" },
                { label: "Server" },
                { label: "Room" },
                { label: "Rounds", num: true },
                { label: "Players", num: true },
                { label: "Started" },
                { label: "Ended" },
                { label: "Duration", num: true },
                { label: "Reason" },
              ]}
            >
              {list.map((m) => {
                const ended = m.ended_at !== null && m.ended_at !== undefined;
                const duration = ended && m.started_at ? (m.ended_at as number) - m.started_at : 0;
                return (
                  <tr key={`${m.server_id}\u0000${m.match_id}`}>
                    <td class="mono wrap-id">{m.match_id}</td>
                    <td>{m.server_id || "—"}</td>
                    <td class="mono">{m.room_id || "—"}</td>
                    <td class="num">{fmtNum(m.rounds)}</td>
                    <td class="num">{fmtNum(m.players)}</td>
                    <td class="when" title={fmtDateTime(m.started_at)}>
                      {m.started_at ? fmtDateTime(m.started_at) : "—"}
                    </td>
                    <td class="when" title={ended ? fmtDateTime(m.ended_at as number) : undefined}>
                      {ended ? (
                        fmtDateTime(m.ended_at as number)
                      ) : (
                        <Pill tone="info" tiny>
                          In progress
                        </Pill>
                      )}
                    </td>
                    <td class="num">{ended ? fmtDuration(duration) : "—"}</td>
                    <td>
                      <Pill tone={m.reason === "completed" ? "ok" : "neutral"} tiny>
                        {humanizeId(m.reason || "unknown")}
                      </Pill>
                    </td>
                  </tr>
                );
              })}
            </Table>
          )}
        </Card>
      )}
    </div>
  );
}
