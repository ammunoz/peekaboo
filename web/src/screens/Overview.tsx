import { useEffect, useMemo, useState } from "preact/hooks";
import { api, apiErrorMessage } from "../api";
import type { BackupHookStatus, ErrorGroup, NavGame, OverviewServer, ServerInfo, UpdateStatusResponse } from "../api";
import {
  Button,
  Card,
  Chart,
  EmptyNote,
  EmptyState,
  ErrorNotice,
  HealthPill,
  Loading,
  Pill,
  Segmented,
  Sparkline,
  Table,
  useLoad,
} from "../ui";
import { Icon } from "../icons";
import {
  fmtAgo,
  fmtBytes,
  fmtClock,
  fmtDate,
  fmtDateTime,
  fmtDuration,
  fmtNum,
  fmtPct,
  fmtValue,
  humanizeId,
  plural,
  shortHash,
} from "../format";

type Range = "24h" | "6h" | "1h";

const RANGE_LABEL: Record<Range, string> = { "24h": "last 24 hours", "6h": "last 6 hours", "1h": "last hour" };

function bucketLabel(bucketMs: number, source: string): string {
  if (bucketMs > 0) {
    if (bucketMs % 3600000 === 0) return `${bucketMs / 3600000} h buckets`;
    return `${Math.round(bucketMs / 60000)} min buckets`;
  }
  return source === "raw" ? "raw samples" : "aggregated";
}

function ServerHealthCard({ srv, now }: { srv: OverviewServer; now: number }) {
  const gauges = Object.entries(srv.gauges || {});
  const hb = srv.last_heartbeat || srv.last_seen_at;
  return (
    <div class="srv-card">
      <div class="srv-card-top">
        <div class="srv-name">
          <Icon name="server" />
          <span>{srv.server_id}</span>
        </div>
        <span class="pill neutral tiny">{srv.kind || "server"}</span>
        <HealthPill health={srv.health} tiny />
      </div>
      <div class="srv-meta">
        <span>
          Version <b>{srv.app_version || "—"}</b>
        </span>
        {srv.build_id && (
          <span>
            Build <b class="mono">{srv.build_id}</b>
          </span>
        )}
        {(srv.addon_version || srv.addon_commit) && (
          <span>
            Addon{" "}
            <b class="mono">
              {srv.addon_version || "—"}
              {srv.addon_commit ? ` · ${srv.addon_commit === "dev" ? "dev" : srv.addon_commit.slice(0, 7)}` : ""}
            </b>
          </span>
        )}
        <span title={hb ? fmtDateTime(hb) : undefined}>
          Last heartbeat <b>{hb ? fmtAgo(hb, now) : "never"}</b>
        </span>
        <span>
          Connection <b>{srv.connected ? "connected" : "offline"}</b>
        </span>
      </div>
      <div class="srv-foot">
        {gauges.length > 0 ? (
          <div class="gauges">
            {gauges.slice(0, 6).map(([k, v]) => (
              <span class="gauge" key={k}>
                <span class="gauge-k">{k}</span>
                <b>{fmtValue(v)}</b>
              </span>
            ))}
          </div>
        ) : (
          <span class="dim">No gauges reported.</span>
        )}
        {srv.drift && (
          <Pill tone="crit" tiny title={`Reported manifest ${srv.manifest_hash || "unknown"}`}>
            Manifest drift
          </Pill>
        )}
      </div>
    </div>
  );
}

function HostCard({ host }: { host: import("../api").Host }) {
  if (!host || !host.ok) {
    return (
      <Card title="Host health" sub="Machine running Peekaboo and the game servers">
        <EmptyNote>Host metrics are not available right now.</EmptyNote>
      </Card>
    );
  }
  const memPct = host.mem_total_bytes > 0 ? host.mem_used_bytes / host.mem_total_bytes : 0;
  const diskUsed = Math.max(0, host.disk_total_bytes - host.disk_free_bytes);
  const diskPct = host.disk_total_bytes > 0 ? diskUsed / host.disk_total_bytes : 0;
  const tone = (r: number) => (r >= 0.85 ? "crit" : r >= 0.7 ? "warn" : "");
  return (
    <Card title="Host health" sub="Machine running Peekaboo and the game servers">
      <div class="host-stat">
        <div class="fact">
          <span>Memory</span>
          <b>
            {fmtBytes(host.mem_used_bytes)} of {fmtBytes(host.mem_total_bytes)} ({fmtPct(memPct)})
          </b>
        </div>
        <div class="meter" aria-hidden="true">
          <i class={tone(memPct)} style={{ width: `${Math.min(100, Math.round(memPct * 100))}%` }} />
        </div>
      </div>
      <div class="host-stat">
        <div class="fact">
          <span>Disk</span>
          <b>
            {fmtBytes(host.disk_free_bytes)} free of {fmtBytes(host.disk_total_bytes)} ({fmtPct(diskPct)} used)
          </b>
        </div>
        <div class="meter" aria-hidden="true">
          <i class={tone(diskPct)} style={{ width: `${Math.min(100, Math.round(diskPct * 100))}%` }} />
        </div>
      </div>
      <div class="fact">
        <span>Load average</span>
        <b title="1 min · 5 min · 15 min">{`${host.load1.toFixed(2)} · ${host.load5.toFixed(2)} · ${host.load15.toFixed(2)}`}</b>
      </div>
    </Card>
  );
}

function updateResultLabel(result: string): string {
  switch (result) {
    case "updated":
      return "Updated";
    case "unchanged":
      return "Unchanged";
    case "pinned":
      return "Pinned by hand";
    case "rolled_back":
      return "Rolled back";
    case "rollback_failed":
      return "Rollback failed";
    case "failed_rolled_back":
      return "Failed and rolled back";
    case "offline":
      return "Offline";
    case "error":
      return "Update error";
    default:
      return humanizeId(result || "unknown");
  }
}

function updateResultTone(result: string): "ok" | "warn" | "crit" | "neutral" {
  if (result === "updated") return "ok";
  if (result === "unchanged" || result === "pinned") return "neutral";
  if (result === "rollback_failed" || result === "failed_rolled_back" || result === "error") return "crit";
  return "warn";
}

function BackupHookSection(props: { hook: BackupHookStatus | undefined; now: number }) {
  const { hook, now } = props;
  if (!hook || hook.status === "missing") return null;
  if (hook.status === "invalid") {
    return (
      <>
        <div class="small dim">Off-site backup copies</div>
        <div class="notice warn" role="status">
          <Icon name="alert" />
          <div class="grow">
            <div class="notice-title">Backup copy status could not be read</div>
            <div class="notice-text">{hook.error || "The backup hook status file is invalid."}</div>
          </div>
        </div>
      </>
    );
  }
  const result = hook.result || "";
  const failed = result === "failed" || result === "error";
  const lastMs = Date.parse(hook.last_success_at || "");
  const finishedMs = Date.parse(hook.finished_at || "");
  if (failed) {
    return (
      <>
        <div class="small dim">Off-site backup copies</div>
        <div class="notice crit" role="alert">
          <Icon name="alert" />
          <div class="grow">
            <div class="notice-title">Off-site backup copy failed</div>
            {hook.message && <div class="notice-text">{hook.message}</div>}
          </div>
        </div>
        {hook.last_success_at && (
          <div class="facts">
            <div class="fact">
              <span>Last copied</span>
              <b title={fmtDateTime(Number.isNaN(lastMs) ? 0 : lastMs)}>
                {!Number.isNaN(lastMs) ? fmtAgo(lastMs, now) : hook.last_success_at}
              </b>
            </div>
          </div>
        )}
      </>
    );
  }
  const tone = result === "delivered" ? "ok" : "neutral";
  const label =
    result === "delivered" ? "Copied off host" : result === "unchanged" ? "No new backup" : humanizeId(result || "unknown");
  return (
    <>
      <div class="small dim">Off-site backup copies</div>
      {hook.stale && (
        <div class="notice warn" role="status">
          <Icon name="alert" />
          <div class="grow">
            <div class="notice-title">No off-site backup copy has succeeded in over 36 hours</div>
            <div class="notice-text">Check the host backup hook and its journal.</div>
          </div>
        </div>
      )}
      <div class="row">
        <Pill tone={tone} tiny dot>
          {label}
        </Pill>
      </div>
      <div class="facts">
        {hook.archive && (
          <div class="fact">
            <span>Archive</span>
            <b class="mono fact-val">{hook.archive}</b>
          </div>
        )}
        {hook.last_success_at && (
          <div class="fact">
            <span>Last copied</span>
            <b title={fmtDateTime(Number.isNaN(lastMs) ? 0 : lastMs)}>
              {!Number.isNaN(lastMs) ? fmtAgo(lastMs, now) : hook.last_success_at}
            </b>
          </div>
        )}
        {hook.finished_at && (
          <div class="fact">
            <span>Finished</span>
            <b title={fmtDateTime(Number.isNaN(finishedMs) ? 0 : finishedMs)}>
              {!Number.isNaN(finishedMs) ? fmtAgo(finishedMs, now) : hook.finished_at}
            </b>
          </div>
        )}
      </div>
    </>
  );
}

function UpdateCard(props: { upd: { data: UpdateStatusResponse | null; error: unknown; reload: () => void }; now: number }) {
  const { upd, now } = props;
  const data = upd.data;
  if (upd.error && !data) {
    return (
      <Card title="Image updates" sub="Last automatic Docker image update">
        <ErrorNotice message={apiErrorMessage(upd.error)} onRetry={upd.reload} />
      </Card>
    );
  }
  if (!data) {
    return (
      <Card title="Image updates" sub="Last automatic Docker image update">
        <Loading label="Loading update status…" />
      </Card>
    );
  }
  if (data.status === "missing") {
    return (
      <Card title="Image updates" sub="Last automatic Docker image update">
        <div class="stack">
          <EmptyNote>No updater is installed (or its status folder is not mounted). Automatic updates are off.</EmptyNote>
          <BackupHookSection hook={data.backup_hook} now={now} />
        </div>
      </Card>
    );
  }
  if (data.status === "invalid" || !data.result) {
    return (
      <Card title="Image updates" sub="Last automatic Docker image update">
        <div class="stack">
          <div class="notice warn" role="status">
            <Icon name="alert" />
            <div class="grow">
              <div class="notice-title">Update status could not be read</div>
              <div class="notice-text">{data.error || "The updater status file is invalid."}</div>
            </div>
          </div>
          <BackupHookSection hook={data.backup_hook} now={now} />
        </div>
      </Card>
    );
  }
  const result = data.result;
  const failure = result === "rollback_failed" || result === "failed_rolled_back" || result === "error";
  const warning = result === "rolled_back" || result === "offline";
  const finishedMs = Date.parse(data.finished_at || "");
  const ht = data.host_tools || null;
  return (
    <Card title="Image updates" sub="Last automatic Docker image update">
      <div class="stack">
        {failure && (
          <div class="notice crit" role="alert">
            <Icon name="alert" />
            <div class="grow">
              <div class="notice-title">{updateResultLabel(result)}</div>
              <div class="notice-text">
                {result === "rollback_failed"
                  ? "The new image failed and the previous image could not be restored. Inspect the stack before the next run."
                  : "The last automatic update failed. Check the updater journal and status."}
              </div>
            </div>
          </div>
        )}
        {warning && (
          <div class="notice warn" role="status">
            <Icon name="alert" />
            <div class="grow">
              <div class="notice-title">{updateResultLabel(result)}</div>
              <div class="notice-text">
                {result === "rolled_back"
                  ? "A new image failed its check and the previous image was restored."
                  : "The registry could not be reached; the running image was left unchanged."}
              </div>
            </div>
          </div>
        )}
        <div class="row">
          <Pill tone={updateResultTone(result)} tiny dot>
            {updateResultLabel(result)}
          </Pill>
          {data.tailscale && <span class="small dim">Tailscale: {data.tailscale}</span>}
        </div>
        <div class="facts">
          {data.digest && (
            <div class="fact">
              <span>Digest</span>
              <b class="mono fact-val">{data.digest}</b>
            </div>
          )}
          {data.previous_digest && (
            <div class="fact">
              <span>Previous digest</span>
              <b class="mono fact-val">{data.previous_digest}</b>
            </div>
          )}
          {data.finished_at && (
            <div class="fact">
              <span>Finished</span>
              <b title={fmtDateTime(Number.isNaN(finishedMs) ? 0 : finishedMs)}>
                {data.finished_at}
                {!Number.isNaN(finishedMs) ? ` · ${fmtAgo(finishedMs, now)}` : ""}
              </b>
            </div>
          )}
          {ht && ht.matches === true && (
            <div class="fact">
              <span>Host tools</span>
              <b>Match the service</b>
            </div>
          )}
        </div>
        {ht && ht.matches === false && (
          <div class="notice warn">
            <Icon name="alert" />
            <div class="grow">
              <div class="notice-title">Host tools are older than the service</div>
              <div class="notice-text">
                Installed {ht.version || "unknown"}
                {ht.commit ? ` (${ht.commit.slice(0, 7)})` : ""}. Update them with{" "}
                <span class="mono">peekaboo-update-host-tools VERSION</span>; see{" "}
                <a
                  href="https://github.com/ammunoz/peekaboo/blob/main/docs/guides/docker-host.md#updating-host-tools"
                  target="_blank"
                  rel="noreferrer"
                >
                  Updating host tools
                </a>
                .
              </div>
            </div>
          </div>
        )}
        <BackupHookSection hook={data.backup_hook} now={now} />
      </div>
    </Card>
  );
}

function RecentErrors(props: {
  errors: ErrorGroup[];
  openCount: number;
  errors24h: number;
  canOpenCrashes: boolean;
  onOpenCrash: (id?: string) => void;
}) {
  const { errors, openCount, errors24h, canOpenCrashes, onOpenCrash } = props;
  return (
    <Card
      title="Recent errors"
      sub={`${plural(openCount, "open error")} · ${plural(errors24h, "error")} in the last 24 h`}
      actions={
        canOpenCrashes ? (
          <Button size="sm" icon="bug" onClick={() => onOpenCrash()}>
            Open Crashes
          </Button>
        ) : undefined
      }
    >
      {errors.length === 0 ? (
        <EmptyNote>No open errors right now.</EmptyNote>
      ) : (
        <div class="feed">
          {errors.map((e) => (
            <div class="feed-item" key={e.group_id}>
              <span class="feed-ic crit">
                <Icon name="alert" />
              </span>
              <div class="grow">
                <div class="feed-text error-title">{e.title || e.fingerprint || e.group_id}</div>
                <div class="feed-meta">
                  {e.server_id || "server"} · {plural(e.count, "event")} · last seen{" "}
                  <span title={fmtDateTime(e.last_seen)}>{fmtAgo(e.last_seen)}</span>
                </div>
              </div>
              {canOpenCrashes && (
                <Button size="sm" variant="ghost" onClick={() => onOpenCrash(e.group_id)} aria-label={`Open details for ${e.title || e.group_id}`}>
                  Details
                </Button>
              )}
            </div>
          ))}
        </div>
      )}
    </Card>
  );
}

function ServersTable({ servers, now }: { servers: ServerInfo[]; now: number }) {
  // Keep the baseline capabilities column readable: negotiated protocol flags.
  if (servers.length === 0) {
    return (
      <Card title="Servers" sub="Registered server processes and what they report">
        <EmptyNote>No servers are registered for this game yet.</EmptyNote>
      </Card>
    );
  }
  return (
    <Card title="Servers" sub="Registered server processes, negotiated capabilities and manifest state" flush>
      <Table
        caption="Servers"
        columns={[
          { label: "Server" },
          { label: "Kind" },
          { label: "Health" },
          { label: "Version" },
          { label: "Build" },
          { label: "Addon" },
          { label: "Capabilities" },
          { label: "Manifest drift" },
          { label: "Last heartbeat" },
        ]}
      >
        {servers.map((s) => {
          const hb = s.last_heartbeat || s.last_seen_at;
          const caps = s.capabilities || [];
          const addonCommit = s.addon_commit ? (s.addon_commit === "dev" ? "dev" : s.addon_commit.slice(0, 7)) : "";
          return (
            <tr key={s.server_id}>
              <td>
                <b>{s.server_id}</b>
              </td>
              <td>{s.kind || "—"}</td>
              <td>
                <HealthPill health={s.health} tiny />
              </td>
              <td>{s.app_version || "—"}</td>
              <td class="mono">{s.build_id || "—"}</td>
              <td>
                {s.addon_version || addonCommit ? (
                  <span title={s.addon_commit || undefined}>
                    <span class="mono">{s.addon_version || "—"}</span>
                    {addonCommit && <span class="dim"> · {addonCommit}</span>}
                  </span>
                ) : (
                  <span class="dim">—</span>
                )}
              </td>
              <td>
                {caps.length === 0 ? (
                  <span class="dim">None</span>
                ) : (
                  <div class="cap-list">
                    {caps.map((c) => (
                      <Pill key={c} tone="neutral" tiny>
                        {c}
                      </Pill>
                    ))}
                  </div>
                )}
              </td>
              <td>
                {s.drift ? (
                  <Pill tone="crit" tiny title={`Server ${s.manifest_hash || "unknown"} · current ${s.current_manifest_hash || "unknown"}`}>
                    Drift
                  </Pill>
                ) : (
                  <Pill tone="ok" tiny>
                    In sync
                  </Pill>
                )}
              </td>
              <td class="nowrap" title={hb ? fmtDateTime(hb) : undefined}>
                {hb ? fmtAgo(hb, now) : "Never"}
              </td>
            </tr>
          );
        })}
      </Table>
    </Card>
  );
}

export interface OverviewScreenProps {
  game: NavGame;
  server: string;
  tick: number;
  now: number;
  onOpenCrash: (groupId?: string) => void;
}

export function OverviewScreen({ game, server, tick, now, onOpenCrash }: OverviewScreenProps) {
  const gameId = game.game_id;
  const [metric, setMetric] = useState("errors");
  const [range, setRange] = useState<Range>("24h");

  const ov = useLoad(() => api.getOverview(gameId), [gameId, tick]);
  const sv = useLoad(() => api.getServers(gameId), [gameId, tick]);
  const ts = useLoad(() => api.getTimeseries(gameId, { metric, server, range }), [gameId, tick, metric, server, range]);
  const upd = useLoad(() => api.getUpdateStatus(), [tick]);

  const metrics = ov.data?.metrics || [];
  useEffect(() => {
    if (metric !== "errors" && !metrics.includes(metric)) setMetric("errors");
  }, [metric, metrics]);

  const chartSeries = useMemo(() => {
    const pts = ts.data?.points || [];
    const color = metric === "errors" ? "#e5484d" : "#6b8afd";
    const label = metric === "errors" ? "Errors" : metric;
    return {
      xs: pts.map((p) => p.ts),
      series: [{ label, color, area: true, data: pts.map((p) => p.value) }],
    };
  }, [ts.data, metric]);

  const canOpenCrashes = game.screens.includes("crashes");

  if (ov.error && !ov.data) {
    return <ErrorNotice message={apiErrorMessage(ov.error)} onRetry={ov.reload} />;
  }
  if (!ov.data) {
    return <Loading label="Loading overview…" />;
  }

  const data = ov.data;
  const shownServers = server ? data.servers.filter((s) => s.server_id === server) : data.servers;
  const allServers = data.servers || [];
  const healthy = allServers.filter((s) => s.health === "ok").length;
  const rel = data.release || ({} as import("../api").Release);
  const releaseDrift = !!(rel.manifest_hash && data.manifest_hash && rel.manifest_hash !== data.manifest_hash);
  const uptime = rel.started_at ? now - rel.started_at : 0;
  const tsError = ts.error ? apiErrorMessage(ts.error) : "";

  return (
    <div class="view">
      {ov.error && <ErrorNotice title="Refresh failed" message={apiErrorMessage(ov.error)} onRetry={ov.reload} />}

      <div class="kpis kpis-4">
        <div class="kpi">
          <div class="kpi-top">
            <span>Runs · last 24 h</span>
          </div>
          <div class="kpi-row">
            <div class="kpi-num">{fmtNum(data.counts?.runs_24h ?? 0)}</div>
            <Sparkline values={(data.series?.points || []).map((p) => p.value)} color="#4db6d1" />
          </div>
          <div class="kpi-sub">Server and client sessions started in the last 24 hours</div>
        </div>
        <div class={`kpi${(data.counts?.errors_24h ?? 0) > 0 ? " warn" : ""}`}>
          <div class="kpi-top">
            <span>Errors · last 24 h</span>
          </div>
          <div class="kpi-row">
            <div class="kpi-num">{fmtNum(data.counts?.errors_24h ?? 0)}</div>
            <Sparkline values={(data.series?.points || []).map((p) => p.value)} color="#e28b4f" />
          </div>
          <div class="kpi-sub">Error events recorded across all servers</div>
        </div>
        <div class={`kpi${(data.counts?.open_errors ?? 0) > 0 ? " crit" : ""}`}>
          <div class="kpi-top">
            <span>Open errors</span>
          </div>
          <div class="kpi-row">
            <div class="kpi-num">{fmtNum(data.counts?.open_errors ?? 0)}</div>
          </div>
          <div class="kpi-sub">
            {(data.counts?.open_errors ?? 0) > 0 ? "Error groups waiting for triage" : "Nothing needs triage"}
          </div>
        </div>
        <div class={`kpi${allServers.length > 0 && healthy < allServers.length ? " warn" : ""}`}>
          <div class="kpi-top">
            <span>Servers healthy</span>
          </div>
          <div class="kpi-row">
            <div class="kpi-num">
              {healthy}
              <small>/ {allServers.length}</small>
            </div>
          </div>
          <div class="kpi-sub">
            {allServers.length === 0
              ? "No servers registered yet"
              : healthy === allServers.length
                ? "Every server is reporting heartbeats"
                : "At least one server is not healthy"}
          </div>
        </div>
      </div>

      <section aria-label="Server health">
        {shownServers.length === 0 ? (
          <Card title="Server health">
            <EmptyState
              icon="server"
              title={allServers.length === 0 ? "No servers yet" : "Server not found"}
              text={
                allServers.length === 0
                  ? "Servers appear here once the game connects to Peekaboo."
                  : "The selected server is not reporting for this game. Pick another server or All servers."
              }
            />
          </Card>
        ) : (
          <div class="srv-grid">
            {shownServers.map((s) => (
              <ServerHealthCard key={s.server_id} srv={s} now={now} />
            ))}
          </div>
        )}
      </section>

      <div class="grid-main">
        <div class="stack">
          <Card>
            <div class="chart-head">
              <div class="grow">
                <h2 class="card-title">{metric === "errors" ? "Errors over time" : `Gauge · ${metric}`}</h2>
                <div class="card-sub">
                  {RANGE_LABEL[range]}
                  {ts.data ? ` · ${bucketLabel(ts.data.bucket_ms, ts.data.source)}` : ""}
                  {server ? ` · ${server}` : " · all servers"}
                </div>
              </div>
              <div class="chart-controls">
                {metrics.length > 0 && (
                  <label class="inline-select">
                    <span class="sr-only">Metric</span>
                    <select value={metric} onChange={(e) => setMetric((e.currentTarget as HTMLSelectElement).value)}>
                      <option value="errors">Errors</option>
                      {metrics.map((m) => (
                        <option key={m} value={m}>
                          {m}
                        </option>
                      ))}
                    </select>
                  </label>
                )}
                <Segmented<Range>
                  ariaLabel="Chart range"
                  value={range}
                  onChange={setRange}
                  options={[
                    { value: "24h", label: "24 h" },
                    { value: "6h", label: "6 h" },
                    { value: "1h", label: "1 h" },
                  ]}
                />
              </div>
            </div>
            {tsError && !ts.data ? (
              <ErrorNotice message={tsError} onRetry={ts.reload} />
            ) : (
              <>
                <div class="legend">
                  <span>
                    <i class="line" style={{ background: metric === "errors" ? "#e5484d" : "#6b8afd" }} />
                    {metric === "errors" ? "Error events" : metric}
                  </span>
                </div>
                <Chart
                  xs={chartSeries.xs}
                  series={chartSeries.series}
                  height={220}
                  ariaLabel={metric === "errors" ? "Error events over time" : `${metric} over time`}
                  yFormat={fmtValue}
                  emptyText={metric === "errors" ? "No errors recorded in this range." : "No samples for this gauge in this range."}
                  loading={ts.loading}
                />
              </>
            )}
          </Card>

          <RecentErrors
            errors={data.recent_errors || []}
            openCount={data.counts?.open_errors ?? 0}
            errors24h={data.counts?.errors_24h ?? 0}
            canOpenCrashes={canOpenCrashes}
            onOpenCrash={onOpenCrash}
          />
        </div>

        <div class="stack rail">
          <HostCard host={data.host} />
          <UpdateCard upd={upd} now={now} />
          <Card title="Release" sub="Build the most recent run is using">
            {!rel.started_at && !rel.app_version ? (
              <EmptyNote>No server has reported a build yet.</EmptyNote>
            ) : (
              <>
                <div class="row release-row">
                  <span class="release-ver">{rel.app_version ? `v${rel.app_version}` : "Unknown version"}</span>
                  {rel.build_id && <span class="rel-tag">build {rel.build_id}</span>}
                  {releaseDrift ? (
                    <Pill tone="crit" tiny>
                      Manifest behind current
                    </Pill>
                  ) : (
                    <Pill tone="ok" tiny>
                      Matches manifest
                    </Pill>
                  )}
                </div>
                <div class="facts">
                  <div class="fact">
                    <span>Server</span>
                    <b>{rel.server_id || "—"}</b>
                  </div>
                  <div class="fact">
                    <span>Started</span>
                    <b title={fmtDateTime(rel.started_at)}>
                      {rel.started_at ? `${fmtClock(rel.started_at)} · ${fmtDate(rel.started_at)}` : "—"}
                    </b>
                  </div>
                  <div class="fact">
                    <span>Uptime</span>
                    <b>{rel.started_at ? fmtDuration(uptime) : "—"}</b>
                  </div>
                  <div class="fact">
                    <span>Manifest hash</span>
                    <b class="mono" title={rel.manifest_hash || undefined}>
                      {shortHash(rel.manifest_hash)}
                    </b>
                  </div>
                  <div class="fact">
                    <span>Current manifest</span>
                    <b class="mono" title={data.manifest_hash || undefined}>
                      {shortHash(data.manifest_hash)}
                    </b>
                  </div>
                </div>
              </>
            )}
          </Card>
          {game.capabilities.length > 0 && (
            <Card title="Game capabilities" sub="Modules declared by this game's manifest">
              <div class="cap-list">
                {game.capabilities.map((c) => (
                  <Pill key={c} tone="purple" tiny>
                    {c}
                  </Pill>
                ))}
              </div>
            </Card>
          )}
        </div>
      </div>

      {sv.error && !sv.data ? (
        <ErrorNotice title="Could not load servers" message={apiErrorMessage(sv.error)} onRetry={sv.reload} />
      ) : !sv.data ? (
        <Card title="Servers">
          <Loading label="Loading servers…" />
        </Card>
      ) : (
        <ServersTable servers={sv.data.servers || []} now={now} />
      )}
    </div>
  );
}
