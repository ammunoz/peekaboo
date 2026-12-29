import { useEffect, useMemo, useState } from "preact/hooks";
import { api, apiErrorMessage, errorStatus } from "../api";
import type { ErrorGroup, ErrorSample, ErrorStatus, NavGame } from "../api";
import { Button, Card, EmptyNote, EmptyState, ErrorNotice, Loading, Pill, Segmented, Table, useLoad } from "../ui";
import { Icon } from "../icons";
import { fmtAgo, fmtClock, fmtDate, fmtDateTime, plural, shortHash } from "../format";

const SERIES_COLORS = ["#6b8afd", "#4db6d1", "#d9b24c", "#9a7ae6", "#2fb37a", "#e28b4f", "#5c93e8"];

function asRecord(v: unknown): Record<string, unknown> {
  return v && typeof v === "object" && !Array.isArray(v) ? (v as Record<string, unknown>) : {};
}

function asString(v: unknown): string {
  return typeof v === "string" ? v : "";
}

function valueText(v: unknown): string {
  if (typeof v === "string") return v;
  if (typeof v === "number" || typeof v === "boolean") return String(v);
  if (v === null || v === undefined) return "—";
  try {
    return JSON.stringify(v);
  } catch {
    return String(v);
  }
}

function framesFrom(v: unknown): string[] {
  if (!Array.isArray(v)) return [];
  const out: string[] = [];
  for (const item of v) {
    if (typeof item === "string" && item.trim()) {
      out.push(item);
    } else if (item && typeof item === "object") {
      const r = asRecord(item);
      const fn = asString(r.function) || asString(r.func) || asString(r.name) || asString(r.method);
      const file = asString(r.file) || asString(r.path) || asString(r.script) || asString(r.source);
      const line = typeof r.line === "number" ? r.line : typeof r.lineno === "number" ? r.lineno : 0;
      const parts: string[] = [];
      if (fn) parts.push(`${fn}()`);
      if (file) parts.push(line ? `${file}:${line}` : file);
      if (parts.length === 0) {
        const text = asString(r.text) || asString(r.raw);
        if (text) out.push(text);
      } else {
        out.push(parts.join("  in  "));
      }
    }
  }
  return out;
}

interface Crumb {
  at?: number;
  text: string;
}

function crumbsFrom(v: unknown): Crumb[] {
  let list: unknown[] = [];
  if (Array.isArray(v)) list = v;
  else if (typeof v === "string" && v.trim()) list = v.split("\n").filter((l) => l.trim());
  const out: Crumb[] = [];
  for (const item of list) {
    if (typeof item === "string") {
      if (item.trim()) out.push({ text: item });
    } else if (item && typeof item === "object") {
      const r = asRecord(item);
      const atRaw = r.at ?? r.ts ?? r.time ?? r.timestamp;
      const at = typeof atRaw === "number" && atRaw > 0 ? atRaw : undefined;
      const text =
        asString(r.text) ||
        asString(r.message) ||
        asString(r.name) ||
        asString(r.event) ||
        asString(r.label) ||
        valueText(r);
      out.push({ at, text });
    }
  }
  return out;
}

function statusTone(status: string): "crit" | "ok" | "neutral" {
  if (status === "open") return "crit";
  if (status === "resolved") return "ok";
  return "neutral";
}

function statusLabel(status: string): string {
  if (status === "open") return "Open";
  if (status === "resolved") return "Resolved";
  if (status === "ignored") return "Ignored";
  return status;
}

function scopeLabel(scope: string): string {
  return scope === "client" ? "Client error" : "Server error";
}

interface BreakdownPart {
  label: string;
  value: number;
  color: string;
}

function breakdown(samples: ErrorSample[], field: "platform" | "release"): BreakdownPart[] {
  const counts = new Map<string, number>();
  if (field === "platform") {
    for (const s of samples) {
      const key = s.platform || asString(asRecord(s.detail).platform) || "Unknown";
      counts.set(key, (counts.get(key) || 0) + 1);
    }
  } else {
    for (const s of samples) {
      const key = s.release || asString(asRecord(s.detail).release) || "Unknown";
      counts.set(key, (counts.get(key) || 0) + 1);
    }
  }
  return [...counts.entries()]
    .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
    .map(([label, value], i) => ({ label, value, color: SERIES_COLORS[i % SERIES_COLORS.length] }));
}

function BreakdownBlock({ title, parts }: { title?: string; parts: BreakdownPart[] }) {
  if (parts.length === 0) return null;
  const total = parts.reduce((n, p) => n + p.value, 0) || 1;
  return (
    <div>
      {title && <div class="subh">{title}</div>}
      <div class="breakdown">
        <div class="bd-row">
          <span>All</span>
          <div class="bd-track" role="img" aria-label={parts.map((p) => `${p.label} ${p.value}`).join(", ")}>
            {parts.map((p) => (
              <i key={p.label} style={{ width: `${(p.value / total) * 100}%`, background: p.color }} title={`${p.label}: ${p.value}`} />
            ))}
          </div>
          <b>{total}</b>
        </div>
        <div class="legend">
          {parts.map((p) => (
            <span key={p.label}>
              <i style={{ background: p.color }} />
              {p.label} <b class="legend-val">{p.value}</b>
            </span>
          ))}
        </div>
      </div>
    </div>
  );
}

function statusLabelFor(status: ErrorStatus): string {
  return status === "resolved" ? "resolved" : status === "ignored" ? "ignored" : "open";
}

export interface CrashesScreenProps {
  game: NavGame;
  server: string;
  tick: number;
  now: number;
  canModerate: boolean;
  selectedId: string;
  onSelect: (groupdId: string) => void;
}

export function CrashesScreen(props: CrashesScreenProps) {
  const { game, server, tick, now, canModerate, selectedId, onSelect } = props;
  const gameId = game.game_id;
  const [statusFilter, setStatusFilter] = useState<"" | ErrorStatus>("");
  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState("");
  const [actionNotice, setActionNotice] = useState("");

  const list = useLoad(
    () => api.getErrors(gameId, { status: statusFilter, server, range: "" }),
    [gameId, tick, statusFilter, server],
  );
  const detail = useLoad(
    () => (selectedId ? api.getErrorDetail(gameId, selectedId) : Promise.resolve(null)),
    [gameId, tick, selectedId],
  );

  const groups = list.data?.errors || [];

  // Keep a valid selection when the list changes (filter, server, new errors).
  useEffect(() => {
    if (!list.data) return;
    const errors = list.data.errors || [];
    if (errors.length === 0) {
      if (selectedId) onSelect("");
      return;
    }
    if (!selectedId || !errors.some((e) => e.group_id === selectedId)) {
      onSelect(errors[0].group_id);
    }
  }, [list.data, selectedId]);

  useEffect(() => {
    setActionError("");
    setActionNotice("");
  }, [selectedId, statusFilter, server]);

  const changeStatus = async (next: ErrorStatus) => {
    if (!selectedId) return;
    setBusy(true);
    setActionError("");
    setActionNotice("");
    try {
      await api.setErrorStatus(gameId, selectedId, next);
      setActionNotice(`Marked as ${statusLabelFor(next)}.`);
      list.reload();
      detail.reload();
    } catch (err) {
      if (errorStatus(err) === 401) return;
      setActionError(apiErrorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const group: ErrorGroup | null = detail.data?.error || null;
  const samples = detail.data?.samples || [];

  const extracted = useMemo(() => {
    const groupSample = asRecord(group?.sample);
    const firstSample = samples[0];
    const firstDetail = asRecord(firstSample?.detail);
    // Latest report wins for overlapping keys; group sample fills gaps.
    const merged: Record<string, unknown> = { ...groupSample, ...firstDetail };
    const message = asString(merged.message) || asString(merged.error) || asString(merged.reason);
    const frames = [...framesFrom(merged.stack), ...framesFrom(merged.frames)];
    const crumbs = crumbsFrom(merged.breadcrumbs ?? merged.crumbs);
    const contextVal = merged.context ?? merged.extra ?? merged.meta;
    const contextRecord = contextVal && typeof contextVal === "object" && !Array.isArray(contextVal) ? asRecord(contextVal) : null;
    const contextText = typeof contextVal === "string" ? contextVal : "";
    return { message, frames, crumbs, contextRecord, contextText };
  }, [group, samples]);

  const platformParts = useMemo(() => breakdown(samples, "platform"), [samples]);
  const releaseParts = useMemo(() => breakdown(samples, "release"), [samples]);

  const playersAffected = useMemo(() => {
    const set = new Set<string>();
    for (const s of samples) if (s.player_ref) set.add(s.player_ref);
    return set.size;
  }, [samples]);

  const detailFacts = useMemo(() => {
    const first = samples[0];
    if (!first) return [] as [string, string][];
    const facts: [string, string][] = [];
    if (first.platform) facts.push(["Platform", first.platform]);
    if (first.release) facts.push(["Release", first.release]);
    if (first.player_ref) facts.push(["Player", first.player_ref]);
    if (first.install_id) facts.push(["Install", first.install_id]);
    if (first.run_id) facts.push(["Run", first.run_id]);
    facts.push(["Server", first.server_id || group?.server_id || "—"]);
    facts.push(["Received", `${fmtClock(first.received_at)} · ${fmtDate(first.received_at)}`]);
    if (extracted.contextRecord) {
      for (const [k, v] of Object.entries(extracted.contextRecord)) {
        facts.push([k, valueText(v)]);
      }
    }
    return facts;
  }, [samples, group, extracted.contextRecord]);

  const detailError = detail.error && !detail.data ? apiErrorMessage(detail.error) : "";
  const listError = list.error && !list.data ? apiErrorMessage(list.error) : "";

  return (
    <div class="view">
      <Card className="filter-bar" >
        <div class="row between">
          <div class="row">
            <span class="filter-label">Status</span>
            <Segmented<"" | ErrorStatus>
              ariaLabel="Filter by status"
              value={statusFilter}
              onChange={setStatusFilter}
              options={[
                { value: "", label: "All" },
                { value: "open", label: "Open" },
                { value: "resolved", label: "Resolved" },
                { value: "ignored", label: "Ignored" },
              ]}
            />
          </div>
          <span class="dim small">
            {server ? `Server: ${server}` : "All servers"} · {plural(groups.length, "group")}
          </span>
        </div>
      </Card>

      <div class="crash-grid">
        <div>
          <div class="subh">
            Errors · {groups.length} shown
          </div>
          {listError ? (
            <ErrorNotice message={listError} onRetry={list.reload} />
          ) : list.loading && !list.data ? (
            <Card>
              <Loading label="Loading errors…" />
            </Card>
          ) : groups.length === 0 ? (
            <Card>
              <EmptyState
                icon="bug"
                title={statusFilter ? `No ${statusFilter} errors` : "No errors recorded"}
                text={
                  statusFilter
                    ? "Try another status filter or another server."
                    : "Errors reported by the server and game clients will appear here."
                }
              />
            </Card>
          ) : (
            <div class="issue-list">
              {groups.map((g) => {
                const selected = g.group_id === selectedId;
                return (
                  <button
                    key={g.group_id}
                    type="button"
                    class={`issue${selected ? " sel" : ""}${g.status === "resolved" ? " resolved" : ""}`}
                    aria-pressed={selected}
                    onClick={() => onSelect(g.group_id)}
                  >
                    <div class="issue-top">
                      <span class="issue-kind">{scopeLabel(g.scope)}</span>
                      <span class="issue-server">{g.server_id || "server"}</span>
                      <Pill tone={statusTone(g.status)} tiny>
                        {statusLabel(g.status)}
                      </Pill>
                    </div>
                    <div class="issue-title">{g.title || g.fingerprint || g.group_id}</div>
                    <div class="issue-meta">
                      <span>{plural(g.count, "event")}</span>
                      <span>·</span>
                      <span title={fmtDateTime(g.last_seen)}>last seen {fmtAgo(g.last_seen, now)}</span>
                    </div>
                  </button>
                );
              })}
            </div>
          )}
        </div>

        <div class="card issue-detail">
          {!selectedId ? (
            <EmptyState icon="bug" title="No error selected" text="Pick an error from the list to see its details." />
          ) : detailError ? (
            <ErrorNotice message={detailError} onRetry={detail.reload} />
          ) : detail.loading && !group ? (
            <Loading label="Loading error details…" />
          ) : group ? (
            <>
              <div class="issue-top detail-top">
                <span class="issue-kind">{scopeLabel(group.scope)}</span>
                <Pill tone={statusTone(group.status)} tiny>
                  {statusLabel(group.status)}
                </Pill>
                <span class="issue-kind">{group.server_id || "server"}</span>
                <span class="fingerprint mono" title={group.fingerprint}>
                  {shortHash(group.fingerprint)}
                </span>
              </div>
              <h2 class="detail-title">{group.title || group.fingerprint || group.group_id}</h2>

              <div class="row detail-actions">
                {canModerate && (
                  <>
                    {group.status !== "resolved" && (
                      <Button variant="primary" size="sm" icon="check" loading={busy} onClick={() => changeStatus("resolved")}>
                        Mark resolved
                      </Button>
                    )}
                    {group.status !== "open" && (
                      <Button size="sm" icon="refresh" loading={busy} onClick={() => changeStatus("open")}>
                        Reopen
                      </Button>
                    )}
                    {group.status !== "ignored" && (
                      <Button size="sm" icon="x" loading={busy} onClick={() => changeStatus("ignored")}>
                        Ignore
                      </Button>
                    )}
                  </>
                )}
                {actionNotice && (
                  <span class="action-ok" role="status">
                    {actionNotice}
                  </span>
                )}
              </div>
              {actionError && (
                <div class="notice crit" role="alert">
                  <Icon name="alert" />
                  <div class="grow">{actionError}</div>
                </div>
              )}

              <div class="meta-line">
                First seen <b title={fmtDateTime(group.first_seen)}>{fmtAgo(group.first_seen, now)}</b> · Last seen{" "}
                <b title={fmtDateTime(group.last_seen)}>{fmtAgo(group.last_seen, now)}</b>
              </div>

              <div class="mini-stats">
                <div class="mstat">
                  <small>Events</small>
                  <b>{group.count.toLocaleString("en-US")}</b>
                </div>
                <div class="mstat">
                  <small>Players affected</small>
                  <b>{samples.length ? (playersAffected ? String(playersAffected) : "—") : "—"}</b>
                </div>
                <div class="mstat">
                  <small>Recent samples</small>
                  <b>{samples.length}</b>
                </div>
                <div class="mstat">
                  <small>Last seen</small>
                  <b class="mstat-time">{fmtAgo(group.last_seen, now)}</b>
                </div>
              </div>

              <div class="detail-section">
                <div class="subh">Message and stack trace</div>
                {extracted.message || extracted.frames.length > 0 ? (
                  <div class="traces">
                    {extracted.message && <div class="msg">{extracted.message}</div>}
                    {extracted.frames.length === 0 && extracted.message && (
                      <div class="dim">No stack frames were included in this report.</div>
                    )}
                    {extracted.frames.map((f, i) => (
                      <div key={i}>
                        <span class="dim">at </span>
                        <span class="fn">{f}</span>
                      </div>
                    ))}
                  </div>
                ) : (
                  <EmptyNote>This report has no message or stack trace.</EmptyNote>
                )}
              </div>

              <div class="detail-section">
                <div class="subh">Breadcrumbs</div>
                {extracted.crumbs.length > 0 ? (
                  <div class="crumbs">
                    {extracted.crumbs.map((c, i) => (
                      <div class="crumb" key={i}>
                        <span class="ct">{c.at ? fmtClock(c.at) : i + 1}</span>
                        <span class="crd" />
                        <span class="cmsg">{c.text}</span>
                      </div>
                    ))}
                  </div>
                ) : (
                  <EmptyNote>No breadcrumbs were included in this report.</EmptyNote>
                )}
              </div>

              <div class="grid2 detail-section">
                <div>
                  <div class="subh">Platform breakdown</div>
                  {platformParts.length > 0 ? (
                    <BreakdownBlock parts={platformParts} />
                  ) : (
                    <EmptyNote>No samples to break down.</EmptyNote>
                  )}
                </div>
                <div>
                  <div class="subh">Release breakdown</div>
                  {releaseParts.length > 0 ? (
                    <BreakdownBlock parts={releaseParts} />
                  ) : (
                    <EmptyNote>No samples to break down.</EmptyNote>
                  )}
                </div>
              </div>

              <div class="detail-section">
                <div class="subh">Context</div>
                {extracted.contextText && <div class="context">{extracted.contextText}</div>}
                {detailFacts.length > 0 ? (
                  <div class="facts">
                    {detailFacts.map(([k, v], i) => (
                      <div class="fact" key={`${k}-${i}`}>
                        <span>{k}</span>
                        <b class="mono fact-val">{v}</b>
                      </div>
                    ))}
                  </div>
                ) : (
                  !extracted.contextText && <EmptyNote>No context was included in this report.</EmptyNote>
                )}
              </div>

              <div class="detail-section">
                <div class="subh">Samples · newest first, up to 50</div>
                {samples.length === 0 ? (
                  <EmptyNote>No recent samples were stored for this error.</EmptyNote>
                ) : (
                  <Table
                    caption="Recent samples for this error"
                    columns={[
                      { label: "When" },
                      { label: "Platform" },
                      { label: "Release" },
                      { label: "Player" },
                      { label: "Run" },
                      { label: "Details" },
                    ]}
                  >
                    {samples.map((s) => {
                      const detailText = s.detail && typeof s.detail === "object" && Object.keys(asRecord(s.detail)).length > 0
                        ? JSON.stringify(s.detail, null, 2)
                        : "";
                      return (
                        <tr key={s.id}>
                          <td class="when">
                            {fmtClock(s.at)}
                            <small>
                              {fmtDate(s.at)} · {fmtAgo(s.at, now)}
                            </small>
                          </td>
                          <td>{s.platform || "—"}</td>
                          <td>{s.release || "—"}</td>
                          <td class="mono">{s.player_ref || "—"}</td>
                          <td class="mono wrap-id">{s.run_id || "—"}</td>
                          <td>
                            {detailText ? (
                              <details class="sample-details">
                                <summary>View report</summary>
                                <pre class="json">{detailText}</pre>
                              </details>
                            ) : (
                              <span class="dim">No details</span>
                            )}
                          </td>
                        </tr>
                      );
                    })}
                  </Table>
                )}
              </div>
            </>
          ) : (
            <EmptyState icon="bug" title="No error selected" text="Pick an error from the list to see its details." />
          )}
        </div>
      </div>
    </div>
  );
}
