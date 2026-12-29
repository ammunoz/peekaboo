import { useEffect, useState } from "preact/hooks";
import { api, apiErrorMessage } from "../api";
import type { CommandDef, Grant, LiveRoom, LiveServer, NavGame } from "../api";
import { Card, EmptyNote, EmptyState, ErrorNotice, HealthPill, Loading, Pill, Table, useLoad } from "../ui";
import { Icon } from "../icons";
import { effectiveRole, fmtAgo, fmtDateTime, plural } from "../format";
import { asRecord, fieldLabel, valueText } from "./module-kit";
import {
  CommandButton,
  CommandModal,
  RecentCommandsCard,
  ServerActionsBar,
  commandBlockReason,
  roleAllowsCommand,
  scopesOf,
  useCommandCatalog,
} from "../commands";
import type { CommandRequest } from "../commands";

// playerRefOf finds the opaque player reference of a room-state player entry
// (an object with player_ref/ref, or a bare string in string lists).
function playerRefOf(p: unknown): string {
  if (typeof p === "string") return p;
  const row = asRecord(p);
  const ref = row.player_ref ?? row.ref;
  return typeof ref === "string" ? ref : "";
}

function RoomCard(props: {
  room: LiveRoom;
  now: number;
  roomDefs: CommandDef[];
  playerDefs: CommandDef[];
  serverId: string;
  role: string;
  onRun: (req: CommandRequest) => void;
}) {
  const { room, roomDefs, playerDefs, serverId, role, onRun } = props;
  const state = asRecord(room.state);
  const entries = Object.entries(state);
  const playersRaw = state.players;
  const players = Array.isArray(playersRaw) ? playersRaw : [];
  const playerKeys: string[] = [];
  for (const p of players) {
    if (p && typeof p === "object" && !Array.isArray(p)) {
      for (const k of Object.keys(p as Record<string, unknown>)) {
        if (!playerKeys.includes(k)) playerKeys.push(k);
      }
    }
  }
  const hasPlayerObjects = playerKeys.length > 0;
  const refs = players.map(playerRefOf);
  const showPlayerActions = playerDefs.length > 0 && refs.some(Boolean);
  const updated = typeof state.updated_at === "number" ? state.updated_at : typeof state.last_seen === "number" ? state.last_seen : 0;
  const fields = entries.filter(([k]) => k !== "players");
  const roomTarget = { room_id: room.room_id };
  return (
    <div class="room-card">
      <div class="room-head">
        <div class="room-id">
          <Icon name="users" />
          <span class="mono">{room.room_id}</span>
        </div>
        {players.length > 0 && (
          <Pill tone="info" tiny>
            {plural(players.length, "player")}
          </Pill>
        )}
        {updated > 0 && (
          <span class="dim small" title={fmtDateTime(updated)}>
            updated {fmtAgo(updated, props.now)}
          </span>
        )}
      </div>

      {roomDefs.length > 0 && (
        <div class="room-actions">
          <span class="filter-label">Room actions</span>
          <div class="row cmd-row-buttons">
            {roomDefs.map((d) => (
              <CommandButton
                key={d.name}
                def={d}
                serverId={serverId}
                role={role}
                target={roomTarget}
                context={`room ${room.room_id}`}
                onRun={onRun}
              />
            ))}
          </div>
        </div>
      )}

      {fields.length === 0 && players.length === 0 ? (
        <EmptyNote>This room has not reported any state fields.</EmptyNote>
      ) : (
        fields.length > 0 && (
          <div class="field-grid">
            {fields.map(([k, v]) => (
              <div class="field-pair" key={k}>
                <span title={k}>{fieldLabel(k)}</span>
                <b>
                  {typeof v === "boolean" ? (
                    <Pill tone={v ? "ok" : "neutral"} tiny>
                      {v ? "Yes" : "No"}
                    </Pill>
                  ) : typeof v === "object" && v !== null ? (
                    <span class="mono field-json">{valueText(v)}</span>
                  ) : (
                    valueText(v)
                  )}
                </b>
              </div>
            ))}
          </div>
        )
      )}

      {players.length > 0 && (
        <div class="room-players">
          <div class="subh">Players</div>
          {hasPlayerObjects ? (
            <Table
              caption={`Players in ${room.room_id}`}
              columns={[
                ...playerKeys.map((k) => ({ label: fieldLabel(k) })),
                ...(showPlayerActions ? [{ label: "Actions" }] : []),
              ]}
            >
              {players.map((p, i) => {
                const row = asRecord(p);
                const ref = refs[i];
                return (
                  <tr key={i}>
                    {playerKeys.map((k) => (
                      <td key={k} class={k === "player_ref" || k === "ref" ? "mono" : ""}>
                        {valueText(row[k])}
                      </td>
                    ))}
                    {showPlayerActions && (
                      <td class="cmd-cell">
                        {ref ? (
                          <div class="row cmd-row-buttons">
                            {playerDefs.map((d) => (
                              <CommandButton
                                key={d.name}
                                def={d}
                                serverId={serverId}
                                role={role}
                                target={{ player_ref: ref, room_id: room.room_id }}
                                context={`player ${ref} in room ${room.room_id}`}
                                onRun={onRun}
                              />
                            ))}
                          </div>
                        ) : (
                          <span class="dim">—</span>
                        )}
                      </td>
                    )}
                  </tr>
                );
              })}
            </Table>
          ) : (
            <div class="room-player-list">
              {players.map((p, i) => {
                const ref = refs[i];
                return (
                  <div class="room-player-row" key={i}>
                    <Pill tone="neutral" tiny>
                      {valueText(p)}
                    </Pill>
                    {showPlayerActions && ref && (
                      <div class="row cmd-row-buttons">
                        {playerDefs.map((d) => (
                          <CommandButton
                            key={d.name}
                            def={d}
                            serverId={serverId}
                            role={role}
                            target={{ player_ref: ref, room_id: room.room_id }}
                            context={`player ${ref} in room ${room.room_id}`}
                            onRun={onRun}
                          />
                        ))}
                      </div>
                    )}
                  </div>
                );
              })}
            </div>
          )}
        </div>
      )}
    </div>
  );
}

function ServerLiveCard(props: {
  srv: LiveServer;
  now: number;
  roomDefs: CommandDef[];
  playerDefs: CommandDef[];
  serverId: string;
  role: string;
  onRun: (req: CommandRequest) => void;
}) {
  const { srv, now } = props;
  const rooms = srv.rooms || [];
  return (
    <Card
      className="live-server"
      title={
        <>
          <Icon name="server" /> {srv.server_id}
        </>
      }
      sub={`${plural(rooms.length, "open room")} · ${srv.connected ? "connected" : "disconnected"}`}
      actions={
        <div class="row">
          <Pill tone={srv.connected ? "ok" : "crit"} tiny dot>
            {srv.connected ? "Connected" : "Disconnected"}
          </Pill>
          <HealthPill health={srv.health} tiny />
        </div>
      }
    >
      {rooms.length === 0 ? (
        <EmptyNote>No open rooms on this server right now.</EmptyNote>
      ) : (
        <div class="room-list">
          {rooms.map((room) => (
            <RoomCard
              key={room.room_id}
              room={room}
              now={now}
              roomDefs={props.roomDefs}
              playerDefs={props.playerDefs}
              serverId={props.serverId}
              role={props.role}
              onRun={props.onRun}
            />
          ))}
        </div>
      )}
    </Card>
  );
}

export interface LiveScreenProps {
  game: NavGame;
  server: string;
  tick: number;
  now: number;
  grants: Grant[];
}

export function LiveScreen({ game, server, tick, now, grants }: LiveScreenProps) {
  const gameId = game.game_id;
  const [liveTick, setLiveTick] = useState(0);
  const [cmdReq, setCmdReq] = useState<CommandRequest | null>(null);
  const openCommand = (req: CommandRequest) => setCmdReq({ ...req, onDone: () => cmds.reload() });

  // Rooms can change without a matching SSE event; poll every 10 seconds.
  useEffect(() => {
    const id = setInterval(() => setLiveTick((t) => t + 1), 10000);
    return () => clearInterval(id);
  }, []);

  const live = useLoad(() => api.getLive(gameId, server), [gameId, server, tick, liveTick]);
  const role = effectiveRole(grants, gameId);
  const hasCommands = (game.capabilities || []).includes("commands");
  const cmds = useCommandCatalog(gameId, server, hasCommands, tick);

  if (live.error && !live.data) {
    return (
      <div class="view">
        <ErrorNotice message={apiErrorMessage(live.error)} onRetry={live.reload} />
      </div>
    );
  }
  if (!live.data) {
    return (
      <div class="view">
        <Card>
          <Loading label="Loading live rooms…" />
        </Card>
      </div>
    );
  }

  const servers = live.data.servers || [];
  const roomCount = servers.reduce((n, s) => n + (s.rooms?.length || 0), 0);
  const playerCount = servers.reduce(
    (n, s) => n + (s.rooms || []).reduce((m, r) => m + (Array.isArray(asRecord(r.state).players) ? (asRecord(r.state).players as unknown[]).length : 0), 0),
    0,
  );

  // Command catalog for the selected server. An empty server_id means the
  // server could not be resolved (multiple servers, none selected): buttons
  // stay visible for the role but disabled with the server_required reason.
  const defs = cmds.data?.commands || [];
  const cmdServerId = cmds.data?.server_id || "";
  const visibleDefs = defs.filter((d) => roleAllowsCommand(role, d));
  const serverDefs = visibleDefs.filter((d) => scopesOf(d).includes("server"));
  const roomDefs = visibleDefs.filter((d) => scopesOf(d).includes("room"));
  const playerDefs = visibleDefs.filter((d) => scopesOf(d).includes("player"));
  const blockedReasons: string[] = [];
  for (const d of visibleDefs) {
    const r = commandBlockReason(d, cmdServerId);
    if (r && !blockedReasons.includes(r)) blockedReasons.push(r);
  }
  const onlyNonServerBlocked = serverDefs.length === 0 && blockedReasons.length > 0;

  return (
    <>
      <div class="view">
        {live.error && <ErrorNotice title="Refresh failed" message={apiErrorMessage(live.error)} onRetry={live.reload} />}

        <div class="row between">
          <div class="legend">
            <span>
              <i class="dot" style={{ background: roomCount > 0 ? "var(--green)" : "var(--dim)" }} />
              {plural(roomCount, "open room")}
            </span>
            <span>{plural(servers.length, "server")} reporting</span>
            {playerCount > 0 && <span>{plural(playerCount, "player")} in rooms</span>}
          </div>
          <span class="dim small">Updates live and refreshes every 10 s</span>
        </div>

        {hasCommands && (
          <ServerActionsBar
            defs={defs}
            serverId={cmdServerId}
            role={role}
            onRun={openCommand}
            loading={cmds.loading}
            error={cmds.error}
            onRetry={cmds.reload}
          />
        )}

        {hasCommands && onlyNonServerBlocked && (
          <div class="notice warn" role="note">
            <Icon name="info" />
            <div class="grow">
              <div class="notice-title">Commands are disabled</div>
              <div class="notice-text">{blockedReasons.join(" ")}</div>
            </div>
          </div>
        )}

        {servers.length === 0 ? (
          <Card>
            <EmptyState
              icon="users"
              title="No live rooms"
              text={
                server
                  ? `Server ${server} is not reporting live rooms. Pick another server or check its connection.`
                  : "Rooms appear here once a server connects and reports its open rooms."
              }
            />
          </Card>
        ) : (
          <div class="stack">
            {servers.map((s) => (
              <ServerLiveCard
                key={s.server_id}
                srv={s}
                now={now}
                roomDefs={roomDefs}
                playerDefs={playerDefs}
                serverId={cmdServerId}
                role={role}
                onRun={openCommand}
              />
            ))}
          </div>
        )}

        {hasCommands && (
          <RecentCommandsCard data={cmds.data} loading={cmds.loading} error={cmds.error} onRetry={cmds.reload} now={now} />
        )}
      </div>

      {cmdReq && <CommandModal gameId={gameId} req={cmdReq} onClose={() => setCmdReq(null)} />}
    </>
  );
}
