import { useState } from "preact/hooks";
import { api, apiErrorMessage } from "../api";
import type { CommandDef, Grant, NavGame, PlayerDetailResponse, PlayerRow } from "../api";
import { Button, Card, EmptyNote, EmptyState, ErrorNotice, Loading, Pill, Segmented, Table, useLoad } from "../ui";
import { effectiveRole, fmtAgo, fmtDateTime, fmtDuration, fmtNum, fmtValue, humanizeId, identityLabel, plural } from "../format";
import {
  DeparturesPanel,
  RANGE_WITH_ALL_OPTIONS,
  rangeLabel,
  statusColor,
  statusLabel,
  valueText,
  type Range,
} from "./module-kit";
import {
  CommandBlockedList,
  CommandButton,
  CommandModal,
  useCommandCatalogMap,
  visibleCommandDefs,
} from "../commands";
import type { CommandRequest } from "../commands";

function selectedKey(ref: string, serverId: string): string {
  return `${serverId}\u0000${ref}`;
}

function statsText(stats: Record<string, unknown> | null | undefined): string {
  const entries = Object.entries(stats || {});
  if (entries.length === 0) return "—";
  return entries.map(([k, v]) => `${k}=${valueText(v)}`).join(" · ");
}

function standingText(st: Record<string, unknown> | null | undefined): string {
  const rec = st || {};
  if (rec.placement !== undefined && rec.placement !== null) return `#${valueText(rec.placement)}`;
  const entries = Object.entries(rec);
  if (entries.length === 0) return "—";
  return entries.map(([k, v]) => `${k}=${valueText(v)}`).join(" · ");
}

function PlayerDetailPanel(props: {
  playerRef: string;
  serverId: string;
  data: PlayerDetailResponse | null;
  error: Error | null;
  loading: boolean;
  onRetry: () => void;
  onClose: () => void;
  playerDefs: CommandDef[];
  role: string;
  onRun: (req: CommandRequest) => void;
}) {
  const { data, error, loading, onRetry, onClose, playerDefs, serverId, role, onRun } = props;
  return (
    <Card
      title={
        <>
          Player <span class="mono">{props.playerRef}</span>
        </>
      }
      sub={
        data
          ? `${identityLabel(data.identity)} · ${data.range === "all" ? "all time" : `last ${data.range}`} · server ${props.serverId || "all"} · source: ${data.source}`
          : `Server ${props.serverId || "all"}`
      }
      actions={
        <Button size="sm" variant="ghost" icon="x" onClick={onClose}>
          Close
        </Button>
      }
    >
      {error && !data ? (
        <ErrorNotice message={apiErrorMessage(error)} onRetry={onRetry} />
      ) : loading && !data ? (
        <Loading label="Loading player…" />
      ) : data ? (
        <>
          {error && (
            <div class="card-inline-notice">
              <ErrorNotice title="Refresh failed" message={apiErrorMessage(error)} onRetry={onRetry} />
            </div>
          )}

          {(data.players || []).length > 0 && (
            <div class="facts player-seen">
              {data.players.map((p) => (
                <div class="fact" key={p.server_id}>
                  <span>Server {p.server_id}</span>
                  <b>
                    first {fmtDateTime(p.first_seen)} · last {fmtDateTime(p.last_seen)}
                  </b>
                </div>
              ))}
            </div>
          )}

          <div class="mini-stats">
            <div class="mstat">
              <small>Rounds</small>
              <b>{fmtNum((data.rounds || []).length)}</b>
            </div>
            <div class="mstat">
              <small>Scores</small>
              <b>{fmtNum((data.scores || []).length)}</b>
            </div>
            <div class="mstat">
              <small>Departures</small>
              <b>{fmtNum((data.departures || []).length)}</b>
            </div>
            <div class="mstat">
              <small>Participation rows</small>
              <b>{fmtNum((data.participation || []).length)}</b>
            </div>
          </div>

          {playerDefs.length > 0 && (
            <div class="detail-section player-actions">
              <div class="subh">Player actions</div>
              <div class="row cmd-buttons">
                {playerDefs.map((d) => (
                  <CommandButton
                    key={d.name}
                    def={d}
                    serverId={serverId}
                    role={role}
                    target={{ player_ref: props.playerRef }}
                    context={`player ${props.playerRef}`}
                    onRun={onRun}
                  />
                ))}
              </div>
              <CommandBlockedList defs={playerDefs} serverId={serverId} />
            </div>
          )}

          <div class="detail-section">
            <div class="subh">Participation</div>
            {(data.participation || []).length === 0 ? (
              <EmptyNote>No participation statuses recorded for this player in range.</EmptyNote>
            ) : (
              <Table
                caption="Player participation"
                columns={[
                  { label: "Activity" },
                  { label: "Rules version" },
                  { label: "Status" },
                  { label: "Count", num: true },
                ]}
              >
                {data.participation.map((p, i) => (
                  <tr key={`${p.activity}-${p.rules_version}-${p.status}-${i}`}>
                    <td>
                      <b>{humanizeId(p.activity)}</b>
                    </td>
                    <td>
                      <span class="act-chip">{p.rules_version}</span>
                    </td>
                    <td>
                      <Pill tone="neutral" tiny dot>
                        <i class="dot" style={{ background: statusColor(p.status) }} />
                        {statusLabel(p.status)}
                      </Pill>
                    </td>
                    <td class="num">{fmtNum(p.count)}</td>
                  </tr>
                ))}
              </Table>
            )}
          </div>

          <div class="detail-section">
            <div class="subh">Recent rounds</div>
            {(data.rounds || []).length === 0 ? (
              <EmptyNote>No rounds recorded for this player in range.</EmptyNote>
            ) : (
              <Table
                caption="Recent rounds for this player"
                columns={[
                  { label: "When" },
                  { label: "Server" },
                  { label: "Match" },
                  { label: "Round", num: true },
                  { label: "Activity" },
                  { label: "Rules version" },
                  { label: "Score", num: true },
                  { label: "Place", num: true },
                  { label: "Status" },
                  { label: "Active / possible", num: true },
                  { label: "Actions", num: true },
                  { label: "Stats" },
                ]}
              >
                {data.rounds.map((r, i) => (
                  <tr key={`${r.server_id}-${r.match_id}-${r.round}-${i}`}>
                    <td class="when" title={fmtDateTime(r.recorded_at)}>
                      {fmtDateTime(r.recorded_at)}
                    </td>
                    <td>{r.server_id || "—"}</td>
                    <td class="mono wrap-id">{r.match_id || "—"}</td>
                    <td class="num">{r.round}</td>
                    <td>{humanizeId(r.activity)}</td>
                    <td>
                      <span class="act-chip">{r.rules_version}</span>
                    </td>
                    <td class="num">{r.score !== null && r.score !== undefined ? fmtValue(r.score) : "—"}</td>
                    <td class="num">{r.placement !== null && r.placement !== undefined ? `#${r.placement}` : "—"}</td>
                    <td>{r.status ? statusLabel(r.status) : "—"}</td>
                    <td class="num nowrap">
                      {r.active_ms !== null && r.active_ms !== undefined ? fmtDuration(r.active_ms) : "—"}
                      {r.possible_ms !== null && r.possible_ms !== undefined ? ` / ${fmtDuration(r.possible_ms)}` : ""}
                    </td>
                    <td class="num">{r.actions !== null && r.actions !== undefined ? fmtNum(r.actions) : "—"}</td>
                    <td class="small muted">{statsText(r.stats)}</td>
                  </tr>
                ))}
              </Table>
            )}
          </div>

          <div class="detail-section">
            <div class="subh">Scores</div>
            {(data.scores || []).length === 0 ? (
              <EmptyNote>No scores recorded for this player in range.</EmptyNote>
            ) : (
              <Table
                caption="Recent scores for this player"
                columns={[
                  { label: "When" },
                  { label: "Server" },
                  { label: "Match" },
                  { label: "Round", num: true },
                  { label: "Activity" },
                  { label: "Rules version" },
                  { label: "Release" },
                  { label: "Score", num: true },
                  { label: "Place", num: true },
                  { label: "Stats" },
                ]}
              >
                {data.scores.map((s, i) => (
                  <tr key={`${s.server_id}-${s.match_id}-${s.round}-${s.recorded_at}-${i}`}>
                    <td class="when" title={fmtDateTime(s.recorded_at)}>
                      {fmtDateTime(s.recorded_at)}
                    </td>
                    <td>{s.server_id || "—"}</td>
                    <td class="mono wrap-id">{s.match_id || "—"}</td>
                    <td class="num">{s.round}</td>
                    <td>{humanizeId(s.activity)}</td>
                    <td>
                      <span class="act-chip">{s.rules_version}</span>
                    </td>
                    <td>{s.release || "—"}</td>
                    <td class="num">
                      <b>{fmtValue(s.score)}</b>
                    </td>
                    <td class="num">{s.placement !== null && s.placement !== undefined ? `#${s.placement}` : "—"}</td>
                    <td class="small muted">{statsText(s.stats)}</td>
                  </tr>
                ))}
              </Table>
            )}
          </div>

          <div class="detail-section">
            <div class="subh">Departures</div>
            {(data.departures || []).length === 0 ? (
              <EmptyNote>No departures recorded for this player in range.</EmptyNote>
            ) : (
              <Table
                caption="Recent departures for this player"
                columns={[
                  { label: "When" },
                  { label: "Server" },
                  { label: "Room" },
                  { label: "Match" },
                  { label: "Round", num: true },
                  { label: "Reason" },
                  { label: "Standing" },
                  { label: "Away", num: true },
                ]}
              >
                {data.departures.map((d, i) => (
                  <tr key={`${d.server_id}-${d.at}-${i}`}>
                    <td class="when" title={fmtDateTime(d.at)}>
                      {fmtDateTime(d.at)}
                    </td>
                    <td>{d.server_id || "—"}</td>
                    <td class="mono">{d.room_id || "—"}</td>
                    <td class="mono wrap-id">{d.match_id || "—"}</td>
                    <td class="num">{d.round ?? "—"}</td>
                    <td>
                      <Pill tone="neutral" tiny>
                        {humanizeId(d.reason || "unknown")}
                      </Pill>
                    </td>
                    <td>{standingText(d.standing)}</td>
                    <td class="num">{d.away_ms !== null && d.away_ms !== undefined ? fmtDuration(d.away_ms) : "—"}</td>
                  </tr>
                ))}
              </Table>
            )}
          </div>
        </>
      ) : (
        <EmptyNote>This player has no data in the selected range.</EmptyNote>
      )}
    </Card>
  );
}

export interface PlayersScreenProps {
  game: NavGame;
  server: string;
  tick: number;
  now: number;
  grants: Grant[];
}

export function PlayersScreen({ game, server, tick, now, grants }: PlayersScreenProps) {
  const gameId = game.game_id;
  const [range, setRange] = useState<Range>("30d");
  const [selected, setSelected] = useState<{ ref: string; server_id: string } | null>(null);
  const [cmdReq, setCmdReq] = useState<CommandRequest | null>(null);

  const list = useLoad(() => api.getPlayers(gameId, { server, range }), [gameId, server, range, tick]);
  const deps = useLoad(() => api.getDepartures(gameId, { server, range }), [gameId, server, range, tick]);
  const detail = useLoad(
    () =>
      selected
        ? api.getPlayerDetail(gameId, selected.ref, { server: selected.server_id, range })
        : Promise.resolve(null),
    [gameId, selected ? selectedKey(selected.ref, selected.server_id) : "", range, tick],
  );

  const identity = list.data?.identity || "seat";
  const players: PlayerRow[] = list.data?.players || [];
  const selKey = selected ? selectedKey(selected.ref, selected.server_id) : "";
  const role = effectiveRole(grants, gameId);
  const hasCommands = (game.capabilities || []).includes("commands");
  const serverIds = Array.from(new Set(players.map((p) => p.server_id).filter(Boolean)));
  const catalogs = useCommandCatalogMap(gameId, serverIds, hasCommands, tick);
  const catalogMap = catalogs.data || {};

  // Player-scope commands the role can run for one player row's server.
  const defsForServer = (serverId: string): { defs: CommandDef[]; cmdServerId: string } => {
    const cat = catalogMap[serverId];
    return {
      defs: visibleCommandDefs(cat?.commands, role, "player"),
      cmdServerId: cat?.server_id || serverId,
    };
  };
  const anyRowCommands = players.some((p) => defsForServer(p.server_id).defs.length > 0);

  const openCommand = (req: CommandRequest) =>
    setCmdReq({
      ...req,
      onDone: () => {
        catalogs.reload();
        list.reload();
        detail.reload();
      },
    });

  return (
    <>
      <div class="view">
      <Card className="filter-bar">
        <div class="row between">
          <div class="row">
            <span class="filter-label">Range</span>
            <Segmented<Range>
              ariaLabel="Player range"
              value={range}
              onChange={(r) => {
                setRange(r);
              }}
              options={RANGE_WITH_ALL_OPTIONS}
            />
          </div>
          <span class="dim small">
            {rangeLabel(range)} · {server ? server : "all servers"}
          </span>
        </div>
        <div class="row identity-note">
          <Pill tone={identity === "persistent" ? "info" : "neutral"} tiny>
            {identityLabel(identity)}
          </Pill>
          <span class="small muted">
            {identity === "persistent"
              ? "Players keep the same ref across sessions and servers."
              : "Seat identity: each row is one seat on one server; refs are not joined across servers."}
          </span>
        </div>
      </Card>

      {list.error && !list.data ? (
        <ErrorNotice message={apiErrorMessage(list.error)} onRetry={list.reload} />
      ) : !list.data ? (
        <Card>
          <Loading label="Loading players…" />
        </Card>
      ) : (
        <Card
          title={
            <>
              Players <span class="counter">{fmtNum(players.length)}</span>
            </>
          }
          sub={`${plural(players.length, "player")} seen in ${rangeLabel(range)} · newest activity first`}
          flush
        >
          {list.error && (
            <div class="card-inline-notice">
              <ErrorNotice title="Refresh failed" message={apiErrorMessage(list.error)} onRetry={list.reload} />
            </div>
          )}
          {players.length === 0 ? (
            <EmptyState
              icon="user"
              title="No players recorded"
              text="Players appear here after they are seen in a round. Try a wider range or another server."
            />
          ) : (
            <Table
              caption="Players"
              columns={[
                { label: identity === "persistent" ? "Player" : "Seat (player_ref)" },
                { label: "Server" },
                { label: "First seen" },
                { label: "Last seen" },
                { label: "Rounds", num: true },
                { label: "Active time", num: true },
                { label: "Score summary" },
                ...(anyRowCommands ? [{ label: "Actions" }] : []),
              ]}
            >
              {players.map((p) => {
                const key = selectedKey(p.player_ref, p.server_id);
                const isSel = key === selKey;
                const q = p.score_summary;
                return (
                  <tr
                    key={key}
                    class={`clickable${isSel ? " sel" : ""}`}
                    onClick={() => setSelected({ ref: p.player_ref, server_id: p.server_id })}
                  >
                    <td>
                      <button
                        type="button"
                        class="link-btn mono"
                        aria-pressed={isSel}
                        onClick={(e) => {
                          e.stopPropagation();
                          setSelected({ ref: p.player_ref, server_id: p.server_id });
                        }}
                      >
                        {p.player_ref || "—"}
                      </button>
                    </td>
                    <td>{p.server_id || "—"}</td>
                    <td class="when" title={fmtDateTime(p.first_seen)}>
                      {fmtDateTime(p.first_seen)}
                    </td>
                    <td class="when" title={fmtDateTime(p.last_seen)}>
                      {fmtAgo(p.last_seen, now)}
                      <small>{fmtDateTime(p.last_seen)}</small>
                    </td>
                    <td class="num">{fmtNum(p.rounds)}</td>
                    <td class="num" title={p.possible_ms > 0 ? `${fmtNum(p.active_ms)} ms of ${fmtNum(p.possible_ms)} ms possible` : undefined}>
                      {fmtDuration(p.active_ms)}
                      {p.possible_ms > 0 && <small class="dim"> / {fmtDuration(p.possible_ms)}</small>}
                    </td>
                    <td class="nowrap">
                      {q ? (
                        <>
                          <b>{fmtValue(q.p50)}</b>
                          <span class="dim small">
                            {" "}
                            median · {fmtValue(q.min)}–{fmtValue(q.max)} · n {fmtNum(q.n)}
                          </span>
                        </>
                      ) : (
                        <span class="dim">No scores</span>
                      )}
                    </td>
                    {anyRowCommands && (
                      <td class="cmd-cell" onClick={(e) => e.stopPropagation()}>
                        {(() => {
                          const { defs, cmdServerId } = defsForServer(p.server_id);
                          if (defs.length === 0) return <span class="dim">—</span>;
                          return (
                            <div class="row cmd-row-buttons">
                              {defs.map((d) => (
                                <CommandButton
                                  key={d.name}
                                  def={d}
                                  serverId={cmdServerId}
                                  role={role}
                                  target={{ player_ref: p.player_ref }}
                                  context={`player ${p.player_ref}`}
                                  onRun={openCommand}
                                />
                              ))}
                            </div>
                          );
                        })()}
                      </td>
                    )}
                  </tr>
                );
              })}
            </Table>
          )}
        </Card>
      )}

      {selected && (
        <PlayerDetailPanel
          playerRef={selected.ref}
          serverId={selected.server_id}
          data={detail.data}
          error={detail.error}
          loading={detail.loading}
          onRetry={detail.reload}
          onClose={() => setSelected(null)}
          playerDefs={defsForServer(selected.server_id).defs}
          role={role}
          onRun={openCommand}
        />
      )}

      <DeparturesPanel
        data={deps.data}
        loading={deps.loading}
        error={deps.error}
        onRetry={deps.reload}
        now={now}
        sub={`${rangeLabel(range)} · ${server ? server : "all servers"} · source: ${deps.data?.source || "—"}`}
      />
      </div>
      {cmdReq && <CommandModal gameId={gameId} req={cmdReq} onClose={() => setCmdReq(null)} />}
    </>
  );
}
