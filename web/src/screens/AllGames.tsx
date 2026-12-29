import { api, apiErrorMessage } from "../api";
import type { NavGame, Overview } from "../api";
import { Card, EmptyState, ErrorNotice, HealthPill, Loading, useLoad } from "../ui";
import { Icon } from "../icons";
import { fmtNum, summarizeServers } from "../format";
import type { Health } from "../api";

export interface AllGamesProps {
  games: NavGame[];
  tick: number;
  now: number;
  onOpen: (gameId: string) => void;
}

export function AllGamesScreen({ games, tick, now, onOpen }: AllGamesProps) {
  const key = games.map((g) => g.game_id).join(",");
  const overviews = useLoad(async () => {
    const results = await Promise.all(
      games.map((g) =>
        api
          .getOverview(g.game_id)
          .then((o) => [g.game_id, o] as const)
          .catch(() => {
            throw new Error(`Could not load overview for ${g.game_id}`);
          }),
      ),
    );
    return new Map<string, Overview | null>(results);
  }, [key, tick]);

  if (games.length === 0) {
    return (
      <div class="view">
        <Card>
          <EmptyState
            icon="server"
            title="No games yet"
            text="Games appear here once they are added to Peekaboo and you have access to them."
          />
        </Card>
      </div>
    );
  }

  return (
    <div class="view">
      {overviews.error && !overviews.data && (
        <ErrorNotice message={apiErrorMessage(overviews.error)} onRetry={overviews.reload} />
      )}
      <div class="game-grid">
        {games.map((g) => {
          const ov = overviews.data?.get(g.game_id) || null;
          const summary = summarizeServers(g.servers);
          const healthy = g.servers.filter((s) => s.health === "ok").length;
          return (
            <button key={g.game_id} type="button" class="game-tile" onClick={() => onOpen(g.game_id)}>
              <div class="game-tile-top">
                <div class="grow">
                  <div class="game-tile-name">{g.display_name || g.game_id}</div>
                  <div class="game-tile-id mono">{g.game_id}</div>
                </div>
                <HealthPill health={summary.health} tiny />
              </div>

              <div class="game-tile-servers">
                {g.servers.length === 0 ? (
                  <span class="dim">No servers registered</span>
                ) : (
                  g.servers.map((s) => {
                    const h = s.health as Health;
                    return (
                      <span class="game-tile-srv" key={s.server_id}>
                        <Icon name="server" />
                        <span>{s.server_id}</span>
                        <HealthPill health={h} tiny />
                      </span>
                    );
                  })
                )}
              </div>

              {overviews.data && (
                <div class="game-tile-stats">
                  {ov ? (
                    <>
                      <div class="gt-stat">
                        <small>Runs · 24 h</small>
                        <b>{fmtNum(ov.counts?.runs_24h ?? 0)}</b>
                      </div>
                      <div class="gt-stat">
                        <small>Errors · 24 h</small>
                        <b class={(ov.counts?.errors_24h ?? 0) > 0 ? "warn" : ""}>{fmtNum(ov.counts?.errors_24h ?? 0)}</b>
                      </div>
                      <div class="gt-stat">
                        <small>Open errors</small>
                        <b class={(ov.counts?.open_errors ?? 0) > 0 ? "crit" : ""}>{fmtNum(ov.counts?.open_errors ?? 0)}</b>
                      </div>
                      <div class="gt-stat">
                        <small>Servers healthy</small>
                        <b>
                          {healthy}/{g.servers.length}
                        </b>
                      </div>
                    </>
                  ) : (
                    <span class="dim">Overview unavailable</span>
                  )}
                </div>
              )}
              <div class="game-tile-foot">
                <span>Open dashboard</span>
                <Icon name="chevron" />
              </div>
            </button>
          );
        })}
      </div>
      {overviews.loading && !overviews.data && <Loading label="Loading game summaries…" />}
    </div>
  );
}
