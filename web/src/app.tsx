import type { ComponentChildren } from "preact";
import { useCallback, useEffect, useRef, useState } from "preact/hooks";
import { api, ApiError, apiErrorMessage, openStream, setUnauthorizedHandler } from "./api";
import type { Health, Me, Nav, NavGame, StreamState } from "./api";
import { Icon, IconSprite, screenIcon } from "./icons";
import { Button, EmptyState, ErrorNotice, Loading, Pill } from "./ui";
import { canModerate, healthMeta, humanizeId, plural, summarizeServers } from "./format";
import { OverviewScreen } from "./screens/Overview";
import { CrashesScreen } from "./screens/Crashes";
import { FeedbackScreen } from "./screens/Feedback";
import { AuditScreen } from "./screens/Audit";
import { PlaceholderScreen } from "./screens/Placeholder";
import { AllGamesScreen } from "./screens/AllGames";
import { LiveScreen } from "./screens/Live";
import { ScoresScreen } from "./screens/Scores";
import { ParticipationScreen } from "./screens/Participation";
import { PlayersScreen } from "./screens/Players";
import { EngagementScreen } from "./screens/Engagement";
import { ExploreScreen } from "./screens/Explore";
import { MatchesScreen } from "./screens/Matches";
import { OperationsScreen } from "./screens/Operations";
import { AlertsScreen } from "./screens/Alerts";
import { ReleasesScreen } from "./screens/Releases";
import { AudienceScreen } from "./screens/Audience";

// --- routing ----------------------------------------------------------------

interface Route {
  gameId: string;
  screen: string;
  sub: string;
}

function parseHash(): Route {
  const raw = location.hash.replace(/^#\/?/, "");
  const parts = raw.split("/").filter(Boolean).map((p) => {
    try {
      return decodeURIComponent(p);
    } catch {
      return p;
    }
  });
  if (parts[0] === "g" && parts[1]) {
    return { gameId: parts[1], screen: parts[2] || "overview", sub: parts[3] || "" };
  }
  return { gameId: "", screen: "", sub: "" };
}

function hrefFor(gameId: string, screen = "overview", sub = ""): string {
  if (!gameId) return "#/";
  let h = `#/g/${encodeURIComponent(gameId)}/${encodeURIComponent(screen)}`;
  if (sub) h += `/${encodeURIComponent(sub)}`;
  return h;
}

function navigate(hash: string): void {
  if (location.hash === hash) return;
  // Let the browser update the hash so hashchange fires and back/refresh work.
  location.hash = hash;
}

function replaceHash(hash: string): void {
  if (location.hash === hash) return;
  location.replace(hash);
}

function defaultScreen(game: NavGame): string {
  if (game.screens.includes("overview")) return "overview";
  return game.screens[0] || "";
}

// --- copy -------------------------------------------------------------------

const SCREEN_TITLES: Record<string, string> = {
  overview: "Overview",
  crashes: "Crashes & errors",
  audit: "Audit log",
  live: "Live rooms",
  matches: "Matches",
  scores: "Scores",
  participation: "Participation",
  departures: "Departures",
  players: "Players",
  engagement: "Engagement",
  feedback: "Feedback",
  explore: "Explore",
  operations: "Operations",
  alerts: "Alerts",
  releases: "Releases",
  audience: "Audience",
};

function screenTitle(id: string): string {
  return SCREEN_TITLES[id] || humanizeId(id);
}

function screenSubtitle(screen: string, game: NavGame, server: string): string {
  const scope = server ? `${server}` : "all servers";
  switch (screen) {
    case "overview":
      return `${game.display_name || game.game_id} · ${scope}`;
    case "crashes":
      return "Grouped errors from the server and game clients. Select a group to inspect and triage it.";
    case "audit":
      return "Admin actions and denied attempts recorded for this game, newest first.";
    case "live":
      return "Open rooms reported by connected servers, refreshed live.";
    case "scores":
      return "Score distributions and stats per activity and rules version.";
    case "participation":
      return "How player-rounds break down by participation status.";
    case "players":
      return "Players and seats seen in range, with per-player detail and departures.";
    case "engagement":
      return "Funnel, departures and active time over the selected range.";
    case "feedback":
      return `What players told ${game.display_name || game.game_id}, by form. Select any bar to filter everything on the page.`;
    case "explore":
      return "Query events by measure, split and filters.";
    case "matches":
      return "Recent matches reported by servers, newest first.";
    case "operations":
      return "Restart, apply or roll back releases, manage the hold and read logs. Every action shows its impact first and is recorded in the audit log.";
    case "alerts":
      return "Active and recent alerts for this game. Acknowledge or resolve them, and tune the rules that raise them.";
    case "releases":
      return "Health metrics per release and a side-by-side comparison of two releases.";
    case "audience":
      return "Installs, activity and frame rate across players. Covers all servers.";
    default:
      return `${game.display_name || game.game_id} · ${scope}`;
  }
}

const CONN_LABEL: Record<StreamState, string> = {
  connecting: "Connecting…",
  live: "Live",
  reconnecting: "Reconnecting…",
  offline: "Offline",
};

function pad2(n: number): string {
  return String(n).padStart(2, "0");
}

function localClock(ms: number): string {
  const d = new Date(ms);
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
}

function initials(login: string): string {
  const base = login.split("@")[0] || login;
  const parts = base.split(/[._-]+/).filter(Boolean);
  if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase();
  return base.slice(0, 2).toUpperCase() || "?";
}

function shortName(login: string): string {
  return login.split("@")[0] || login;
}

// --- app --------------------------------------------------------------------

type Boot = "loading" | "ready" | "signed-out" | "error";

export function App() {
  const [boot, setBoot] = useState<Boot>("loading");
  const [bootError, setBootError] = useState("");
  const [bootNonce, setBootNonce] = useState(0);
  const [me, setMe] = useState<Me | null>(null);
  const [nav, setNav] = useState<Nav | null>(null);
  const [route, setRoute] = useState<Route>(() => parseHash());
  const [serverSel, setServerSel] = useState("");
  const [tick, setTick] = useState(0);
  const [feedbackTick, setFeedbackTick] = useState(0);
  const [now, setNow] = useState(() => Date.now());
  const [streamState, setStreamState] = useState<StreamState>("connecting");
  const refreshTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const feedbackFirstTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const feedbackTrailingTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const feedbackLastRaise = useRef(0);
  const mainRef = useRef<HTMLElement>(null);

  // Boot: identity, CSRF token and navigation come from /me and /nav.
  useEffect(() => {
    setUnauthorizedHandler(() => {
      setBoot("signed-out");
      setMe(null);
    });
    let cancelled = false;
    (async () => {
      try {
        const m = await api.getMe();
        if (cancelled) return;
        setMe(m);
        const n = await api.getNav();
        if (cancelled) return;
        setNav(n);
        setBoot("ready");
      } catch (err) {
        if (cancelled) return;
        if (err instanceof ApiError && err.status === 401) {
          setBoot("signed-out");
          return;
        }
        setBootError(apiErrorMessage(err));
        setBoot("error");
      }
    })();
    return () => {
      cancelled = true;
      setUnauthorizedHandler(null);
    };
  }, [bootNonce]);

  // Hash routing: back/forward and refresh both resolve through location.hash.
  useEffect(() => {
    const onHash = () => setRoute(parseHash());
    window.addEventListener("hashchange", onHash);
    return () => window.removeEventListener("hashchange", onHash);
  }, []);

  // Live clock (also drives relative timestamps in screens).
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(id);
  }, []);

  // Periodic safety refresh in case the stream is quiet or unavailable.
  useEffect(() => {
    if (boot !== "ready") return;
    const id = setInterval(() => setTick((t) => t + 1), 30000);
    return () => clearInterval(id);
  }, [boot]);

  // Refresh nav (server health, screens) on every refresh tick.
  useEffect(() => {
    if (boot !== "ready") return;
    let cancelled = false;
    api.getNav().then(
      (n) => {
        if (!cancelled) setNav(n);
      },
      () => {
        /* 401 is handled globally; other failures keep the last known nav */
      },
    );
    return () => {
      cancelled = true;
    };
  }, [boot, tick]);

  const scheduleRefresh = useCallback(() => {
    if (refreshTimer.current) clearTimeout(refreshTimer.current);
    refreshTimer.current = setTimeout(() => {
      refreshTimer.current = undefined;
      setTick((t) => t + 1);
    }, 500);
  }, []);

  const clearFeedbackTimers = useCallback(() => {
    if (feedbackFirstTimer.current) {
      clearTimeout(feedbackFirstTimer.current);
      feedbackFirstTimer.current = undefined;
    }
    if (feedbackTrailingTimer.current) {
      clearTimeout(feedbackTrailingTimer.current);
      feedbackTrailingTimer.current = undefined;
    }
  }, []);

  const raiseFeedbackNow = useCallback(() => {
    clearFeedbackTimers();
    feedbackLastRaise.current = Date.now();
    setFeedbackTick((t) => t + 1);
  }, [clearFeedbackTimers]);

  const scheduleFeedbackRefresh = useCallback(() => {
    const now = Date.now();
    if (feedbackFirstTimer.current || feedbackTrailingTimer.current) return;
    const since = now - feedbackLastRaise.current;
    if (feedbackLastRaise.current === 0 || since >= 10000) {
      feedbackFirstTimer.current = setTimeout(() => {
        feedbackFirstTimer.current = undefined;
        feedbackLastRaise.current = Date.now();
        setFeedbackTick((t) => t + 1);
      }, 500);
    } else {
      const delay = Math.max(0, feedbackLastRaise.current + 10000 - now);
      feedbackTrailingTimer.current = setTimeout(() => {
        feedbackTrailingTimer.current = undefined;
        feedbackLastRaise.current = Date.now();
        setFeedbackTick((t) => t + 1);
      }, delay);
    }
  }, []);

  const games = nav?.games || [];
  const routeGame = route.gameId ? games.find((g) => g.game_id === route.gameId) || null : null;
  const streamGameId = routeGame ? routeGame.game_id : "";

  // SSE subscription, re-created when the selected game changes.
  useEffect(() => {
    if (boot !== "ready") return;
    setStreamState("connecting");
    let previousState: StreamState | "" = "";
    const close = openStream(streamGameId, {
      onEvent: (event) => {
        scheduleRefresh();
        if (event === "feedback") scheduleFeedbackRefresh();
      },
      onState: (s) => {
        setStreamState(s);
        if (s === "live") {
          if (previousState === "reconnecting" || previousState === "offline") raiseFeedbackNow();
          scheduleRefresh();
        }
        previousState = s;
      },
    });
    return () => {
      close();
      if (refreshTimer.current) {
        clearTimeout(refreshTimer.current);
        refreshTimer.current = undefined;
      }
      clearFeedbackTimers();
      feedbackLastRaise.current = 0;
    };
  }, [boot, streamGameId, scheduleRefresh, scheduleFeedbackRefresh, raiseFeedbackNow, clearFeedbackTimers]);

  // Feedback summary is capped, so it refreshes on its own slower cadence.
  useEffect(() => {
    if (boot !== "ready" || !streamGameId) return;
    const id = setInterval(() => raiseFeedbackNow(), 5 * 60 * 1000);
    return () => clearInterval(id);
  }, [boot, streamGameId, raiseFeedbackNow]);

  // Route normalisation: '#/' with one game enters it; unknown games/screens
  // are redirected to something routable so nothing unknown is rendered.
  useEffect(() => {
    if (boot !== "ready" || !nav) return;
    const list = nav.games || [];
    if (!route.gameId) {
      if (list.length === 1) {
        const s = defaultScreen(list[0]);
        if (s) navigate(hrefFor(list[0].game_id, s));
      }
      return;
    }
    const g = list.find((x) => x.game_id === route.gameId);
    if (!g) {
      if (list.length > 0) {
        const s = defaultScreen(list[0]);
        if (s) navigate(hrefFor(list[0].game_id, s));
      }
      return;
    }
    if (!g.screens.includes(route.screen)) {
      const fallback = defaultScreen(g);
      if (fallback) {
        navigate(hrefFor(g.game_id, fallback));
      }
    }
  }, [boot, nav, route.gameId, route.screen]);

  // Reset the server filter when it no longer exists for the current game.
  useEffect(() => {
    if (!routeGame) {
      if (serverSel) setServerSel("");
      return;
    }
    if (serverSel && !routeGame.servers.some((s) => s.server_id === serverSel)) {
      setServerSel("");
    }
  }, [routeGame, serverSel]);

  // Start each screen at the top.
  useEffect(() => {
    mainRef.current?.scrollTo({ top: 0 });
  }, [route.gameId, route.screen]);

  // --- derived shell state --------------------------------------------------

  const screenValid = !!routeGame && routeGame.screens.includes(route.screen);
  const activeScreen = screenValid ? route.screen : "";

  let healthSummary: { health: Health; label: string };
  if (routeGame) {
    healthSummary = summarizeServers(routeGame.servers.filter((s) => !serverSel || s.server_id === serverSel));
  } else if (games.length > 0) {
    healthSummary = summarizeServers(games.flatMap((g) => g.servers));
  } else {
    healthSummary = { health: "unknown", label: "No servers" };
  }
  const healthTone = healthMeta(healthSummary.health).tone;

  let title = "All games";
  let subtitle = "";
  let page: ComponentChildren = null;

  if (boot === "ready" && nav) {
    if (!route.gameId) {
      title = "All games";
      subtitle = games.length > 0 ? `${plural(games.length, "game")} · choose one to open its dashboard` : "";
      page = (
        <AllGamesScreen
          games={games}
          tick={tick}
          now={now}
          onOpen={(id) => {
            const g = games.find((x) => x.game_id === id);
            if (!g) return;
            setServerSel("");
            navigate(hrefFor(g.game_id, defaultScreen(g) || "overview"));
          }}
        />
      );
    } else if (!routeGame) {
      title = "Overview";
      page = nav.games.length === 0
        ? <EmptyState title="No games yet" text="Register a game and connect a server to see it here." />
        : <Loading label="Opening…" />;
    } else if (!screenValid) {
      title = routeGame.display_name || routeGame.game_id;
      if (routeGame.screens.length === 0) {
        page = (
          <div class="view">
            <div class="card">
              <EmptyState
                icon="layers"
                title="No screens available"
                text="There are no screens you can view for this game yet."
              />
            </div>
          </div>
        );
      } else {
        page = <Loading label="Opening…" />;
      }
    } else {
      const g = routeGame;
      title = screenTitle(route.screen);
      subtitle = screenSubtitle(route.screen, g, serverSel);
      if (route.screen === "overview") {
        page = (
          <OverviewScreen
            key={g.game_id}
            game={g}
            server={serverSel}
            tick={tick}
            now={now}
            onOpenCrash={(id) => navigate(hrefFor(g.game_id, "crashes", id || ""))}
          />
        );
      } else if (route.screen === "crashes") {
        page = (
          <CrashesScreen
            key={g.game_id}
            game={g}
            server={serverSel}
            tick={tick}
            now={now}
            canModerate={me ? canModerate(me.grants, g.game_id) : false}
            selectedId={route.sub}
            onSelect={(id) => {
              const h = hrefFor(g.game_id, "crashes", id);
              if (route.sub !== id) {
                replaceHash(h);
                setRoute(parseHash());
              }
            }}
          />
        );
      } else if (route.screen === "audit") {
        page = <AuditScreen key={g.game_id} gameId={g.game_id} tick={tick} now={now} />;
      } else if (route.screen === "live") {
        page = (
          <LiveScreen
            key={`${g.game_id}:live`}
            game={g}
            server={serverSel}
            tick={tick}
            now={now}
            grants={me?.grants || []}
          />
        );
      } else if (route.screen === "matches") {
        page = <MatchesScreen key={`${g.game_id}:matches`} game={g} server={serverSel} tick={tick} />;
      } else if (route.screen === "scores") {
        page = <ScoresScreen key={`${g.game_id}:scores`} game={g} server={serverSel} tick={tick} />;
      } else if (route.screen === "participation") {
        page = <ParticipationScreen key={`${g.game_id}:participation`} game={g} server={serverSel} tick={tick} />;
      } else if (route.screen === "players") {
        page = (
          <PlayersScreen
            key={`${g.game_id}:players`}
            game={g}
            server={serverSel}
            tick={tick}
            now={now}
            grants={me?.grants || []}
          />
        );
      } else if (route.screen === "operations") {
        page = <OperationsScreen key={`${g.game_id}:operations`} game={g} server={serverSel} tick={tick} now={now} />;
      } else if (route.screen === "alerts") {
        page = (
          <AlertsScreen
            key={`${g.game_id}:alerts`}
            game={g}
            server={serverSel}
            tick={tick}
            now={now}
            grants={me?.grants || []}
          />
        );
      } else if (route.screen === "releases") {
        page = <ReleasesScreen key={`${g.game_id}:releases`} game={g} server={serverSel} tick={tick} now={now} />;
      } else if (route.screen === "audience") {
        page = <AudienceScreen key={`${g.game_id}:audience`} game={g} server={serverSel} tick={tick} now={now} />;
      } else if (route.screen === "engagement") {
        page = <EngagementScreen key={`${g.game_id}:engagement`} game={g} server={serverSel} tick={tick} />;
      } else if (route.screen === "feedback") {
        page = (
          <FeedbackScreen
            key={`${g.game_id}:feedback`}
            game={g}
            server={serverSel}
            tick={feedbackTick}
            now={now}
            canModerate={me ? canModerate(me.grants, g.game_id) : false}
            selectedId={route.sub}
            onSelect={(id) => {
              const h = hrefFor(g.game_id, "feedback", id);
              if (route.sub !== id) {
                replaceHash(h);
                setRoute(parseHash());
              }
            }}
          />
        );
      } else if (route.screen === "explore") {
        page = <ExploreScreen key={`${g.game_id}:explore`} game={g} />;
      } else {
        page = <PlaceholderScreen key={`${g.game_id}:${route.screen}`} screen={route.screen} title={screenTitle(route.screen)} />;
      }
    }
  }

  useEffect(() => {
    document.title = boot === "ready" ? `${title} · Peekaboo` : "Peekaboo";
  }, [boot, title]);

  // --- non-shell states -----------------------------------------------------

  if (boot === "loading") {
    return (
      <>
        <IconSprite />
        <div class="splash">
          <div class="brand-mark" aria-hidden="true">
            P
          </div>
          <Loading label="Loading Peekaboo…" />
        </div>
      </>
    );
  }

  if (boot === "signed-out") {
    return (
      <>
        <IconSprite />
        <div class="splash" role="alert">
          <div class="brand-mark" aria-hidden="true">
            P
          </div>
          <h1>Not signed in</h1>
          <p>You are not signed in to Peekaboo. Reload the page to try again.</p>
          <Button icon="refresh" onClick={() => location.reload()}>
            Reload
          </Button>
        </div>
      </>
    );
  }

  if (boot === "error") {
    return (
      <>
        <IconSprite />
        <div class="splash">
          <div class="brand-mark" aria-hidden="true">
            P
          </div>
          <h1>Peekaboo could not start</h1>
          <ErrorNotice
            message={bootError}
            onRetry={() => {
              setBoot("loading");
              setBootNonce((n) => n + 1);
            }}
          />
        </div>
      </>
    );
  }

  // --- shell ----------------------------------------------------------------

  const login = me?.login || "";
  const connClass = streamState === "live" ? "" : streamState === "connecting" ? "warn" : "crit";

  return (
    <>
      <IconSprite />
      <div class="shell">
        <aside class="sidebar">
          <div class="brand">
            <div class="brand-mark" aria-hidden="true">
              P
            </div>
            <div>
              <div class="brand-name">Peekaboo</div>
              <div class="brand-sub">LIVEOPS</div>
            </div>
          </div>

          <div class="side-pickers">
            {games.length > 1 ? (
              <label class="side-pick">
                <span class="side-pick-label">Game</span>
                <select
                  value={routeGame ? routeGame.game_id : ""}
                  onChange={(e) => {
                    const id = e.currentTarget.value;
                    setServerSel("");
                    if (!id) {
                      navigate("#/");
                      return;
                    }
                    const g = games.find((x) => x.game_id === id);
                    if (g) navigate(hrefFor(g.game_id, defaultScreen(g) || "overview"));
                  }}
                >
                  <option value="">All games</option>
                  {games.map((g) => (
                    <option key={g.game_id} value={g.game_id}>
                      {g.display_name || g.game_id}
                    </option>
                  ))}
                </select>
              </label>
            ) : games.length === 1 ? (
              <div class="game-card">
                <div class={`game-dot${games[0].servers.some((s) => s.health !== "ok") ? " bad" : ""}`} />
                <div class="game-meta">
                  <div class="game-title">{games[0].display_name || games[0].game_id}</div>
                  <div class="game-sub">
                    {games[0].game_id} · {plural(games[0].servers.length, "server")}
                  </div>
                </div>
              </div>
            ) : null}

            {routeGame && routeGame.servers.length > 0 && (
              <label class="side-pick">
                <span class="side-pick-label">Server</span>
                <select value={serverSel} onChange={(e) => setServerSel(e.currentTarget.value)}>
                  <option value="">All servers</option>
                  {routeGame.servers.map((s) => (
                    <option key={s.server_id} value={s.server_id}>
                      {s.server_id} · {healthMeta(s.health).label}
                    </option>
                  ))}
                </select>
              </label>
            )}
          </div>

          {routeGame && routeGame.screens.length > 0 && (
            <nav class="nav" aria-label="Dashboard sections">
              {routeGame.screens.map((id) => {
                const active = activeScreen === id;
                const badge = routeGame.badges?.[id] || 0;
                return (
                  <button
                    key={id}
                    type="button"
                    class={`nav-item${active ? " active" : ""}`}
                    aria-current={active ? "page" : undefined}
                    onClick={() => navigate(hrefFor(routeGame.game_id, id))}
                  >
                    <Icon name={screenIcon(id)} />
                    <span>{screenTitle(id)}</span>
                    {badge > 0 && (
                      <span class="fb-badge" title="Comments to review">
                        {badge}
                      </span>
                    )}
                  </button>
                );
              })}
            </nav>
          )}

          {login && (
            <div class="side-foot">
              <div class="user">
                <div class="avatar" aria-hidden="true">
                  {initials(login)}
                </div>
                <div class="user-name" title={login}>
                  {shortName(login)}
                </div>
              </div>
            </div>
          )}
        </aside>

        <div class="mainwrap">
          <header class="topbar">
            <div class="tb-left">
              <div class="tb-title-row">
                <h1>{title}</h1>
                <Pill tone={healthTone === "neutral" ? "neutral" : healthTone} dot title="Server health">
                  {healthSummary.label}
                </Pill>
              </div>
              {subtitle && <div class="tb-sub">{subtitle}</div>}
            </div>
            <div class="tb-right">
              <div class="conn" title="Live updates">
                <span class={`live-dot ${connClass}`} aria-hidden="true" />
                <span>{CONN_LABEL[streamState]}</span>
              </div>
              <div class="clock">
                <Icon name="clock" />
                <span class="mono">{localClock(now)}</span>
                <span>local</span>
              </div>
            </div>
          </header>

          <main class="content" id="main" ref={mainRef} tabIndex={-1}>
            {page}
          </main>
        </div>
      </div>
    </>
  );
}
