// Alerts screen: open/recent alerts with state and severity filters, ack and
// resolve for moderators, and the alert-rule table with enable/edit for
// operators. See docs/reference/api-http.md "Alerts and alert rules".

import { useEffect, useState } from "preact/hooks";
import { api, ApiError, apiErrorMessage, errorStatus } from "../api";
import type { Alert, AlertRule, AlertState, Grant, NavGame } from "../api";
import { Button, Card, EmptyNote, EmptyState, ErrorNotice, Loading, Pill, Segmented, Table, useLoad } from "../ui";
import type { PillTone } from "../ui";
import { Icon } from "../icons";
import { effectiveRole, fmtAgo, fmtDateTime, fmtValue, humanizeId, humanizeKey, plural, ROLE_RANK } from "../format";
import { asRecord, valueText } from "./module-kit";

const KINDS: Record<string, string> = {
  server_down: "Server down",
  server_hung: "Server unresponsive",
  crash_loop: "Crash loop",
  slow_frames: "Slow frames",
  memory: "High memory",
  error_spike: "Error spike",
  ingest_silent: "Ingest silent",
};

export function alertKindLabel(kind: string): string {
  return KINDS[kind] || humanizeId(kind || "alert");
}

function severityMeta(severity: string): { tone: PillTone; label: string } {
  switch (severity) {
    case "critical":
      return { tone: "crit", label: "Critical" };
    case "warning":
      return { tone: "warn", label: "Warning" };
    case "info":
      return { tone: "info", label: "Info" };
    default:
      return { tone: "neutral", label: humanizeId(severity || "alert") };
  }
}

function alertStateMeta(state: AlertState | string): { tone: PillTone; label: string; title?: string } {
  switch (state) {
    case "pending":
      return { tone: "info", label: "Pending", title: "Condition is pending the for-duration" };
    case "firing":
      return { tone: "crit", label: "Firing" };
    case "acknowledged":
      return { tone: "warn", label: "Acknowledged", title: "Seen by a moderator; the condition is still active" };
    case "resolved":
      return { tone: "ok", label: "Resolved" };
    default:
      return { tone: "neutral", label: humanizeId(state || "unknown") };
  }
}

type StateFilter = "" | AlertState;
type SeverityFilter = "" | "critical" | "warning" | "info";

const STATE_OPTIONS: { value: StateFilter; label: string }[] = [
  { value: "", label: "All" },
  { value: "firing", label: "Firing" },
  { value: "pending", label: "Pending" },
  { value: "acknowledged", label: "Acknowledged" },
  { value: "resolved", label: "Resolved" },
];

const SEVERITY_OPTIONS: { value: SeverityFilter; label: string }[] = [
  { value: "", label: "All" },
  { value: "critical", label: "Critical" },
  { value: "warning", label: "Warning" },
];

function ruleKey(rule: AlertRule): string {
  return `${rule.server_id}\u0000${rule.kind}`;
}

function paramsText(params: Record<string, unknown> | null | undefined): string {
  const entries = Object.entries(params || {});
  if (entries.length === 0) return "—";
  return entries.map(([k, v]) => `${k}=${valueText(v)}`).join(" · ");
}

// --- rule edit modal ----------------------------------------------------------

function RuleEditModal(props: {
  gameId: string;
  rule: AlertRule;
  onClose: () => void;
  onSaved: () => void;
}) {
  const { gameId, rule } = props;
  const [enabled, setEnabled] = useState(rule.enabled);
  const [values, setValues] = useState<Record<string, string>>(() => {
    const out: Record<string, string> = {};
    for (const [k, v] of Object.entries(rule.params || {})) {
      out[k] = v === null || v === undefined ? "" : String(v);
    }
    if (rule.kind === "memory" && !("metric" in out)) out.metric = "";
    return out;
  });
  const [isNum] = useState<Record<string, boolean>>(() => {
    const out: Record<string, boolean> = {};
    for (const [k, v] of Object.entries(rule.params || {})) out[k] = typeof v === "number";
    if (rule.kind === "memory") out.metric = false;
    return out;
  });
  const [forS, setForS] = useState(String(rule.for_s ?? 0));
  const [holdS, setHoldS] = useState(String(rule.hold_s ?? 0));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !busy) props.onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [busy]);

  const paramEntries = Object.keys(values);

  const save = async () => {
    setError("");
    const params: Record<string, unknown> = {};
    for (const key of paramEntries) {
      const raw = (values[key] || "").trim();
      if (isNum[key]) {
        if (raw === "") {
          setError(`${humanizeKey(key)} is required.`);
          return;
        }
        const n = Number(raw);
        if (!isFinite(n)) {
          setError(`${humanizeKey(key)} must be a number.`);
          return;
        }
        params[key] = n;
      } else if (raw !== "") {
        params[key] = raw;
      }
    }
    const forNum = Number(forS.trim());
    const holdNum = Number(holdS.trim());
    if (forS.trim() === "" || !/^\d+$/.test(forS.trim()) || !Number.isSafeInteger(forNum) || forNum < 0 || forNum > 604800) {
      setError("For must be a whole number of seconds between 0 and 604800.");
      return;
    }
    if (holdS.trim() === "" || !/^\d+$/.test(holdS.trim()) || !Number.isSafeInteger(holdNum) || holdNum < 0 || holdNum > 604800) {
      setError("Hold must be a whole number of seconds between 0 and 604800.");
      return;
    }
    setBusy(true);
    try {
      await api.updateAlertRule(
        gameId,
        rule.kind,
        { enabled, params, for_s: forNum, hold_s: holdNum },
        rule.server_id,
      );
      props.onSaved();
      props.onClose();
    } catch (err) {
      if (errorStatus(err) === 401) return;
      setError(apiErrorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div
      class="overlay"
      onClick={(e) => {
        if (e.target === e.currentTarget && !busy) props.onClose();
      }}
    >
      <div class="modal" role="dialog" aria-modal="true" aria-label={`Edit ${alertKindLabel(rule.kind)} rule`}>
        <div class="modal-h">
          <div class="modal-ic">
            <Icon name="sliders" />
          </div>
          <div class="modal-head grow">
            <div class="modal-title">Edit {alertKindLabel(rule.kind)}</div>
            <div class="modal-sub">
              {rule.kind} · server {rule.server_id}
            </div>
          </div>
        </div>
        <div class="modal-body">
          <label class="check ops-force">
            <input type="checkbox" checked={enabled} disabled={busy} onChange={(e) => setEnabled(e.currentTarget.checked)} />
            <span>
              <b>Enabled</b> — evaluate this rule for the server.
            </span>
          </label>
          <div>
            <div class="subh">Parameters</div>
            {paramEntries.length === 0 ? (
              <EmptyNote>This rule has no parameters.</EmptyNote>
            ) : (
              <div class="cmd-args">
                {paramEntries.map((key) => (
                  <label class="field" for={`rule-param-${key}`} key={key}>
                    <span>{humanizeKey(key)}</span>
                    {/* Preact 11 requires list on the text branch of a dynamic input type. */}
                    <input
                      id={`rule-param-${key}`}
                      type={isNum[key] ? "number" : "text"}
                      list={undefined}
                      step={isNum[key] ? "any" : undefined}
                      value={values[key] || ""}
                      disabled={busy}
                      placeholder={isNum[key] ? "" : "Optional"}
                      onInput={(e) => setValues((prev) => ({ ...prev, [key]: e.currentTarget.value }))}
                    />
                  </label>
                ))}
              </div>
            )}
          </div>
          <div class="grid2">
            <label class="field" for="rule-for-s">
              <span>For (seconds) — must hold before firing</span>
              <input
                id="rule-for-s"
                type="number"
                min="0"
                max="604800"
                step="1"
                value={forS}
                disabled={busy}
                onInput={(e) => setForS(e.currentTarget.value)}
              />
            </label>
            <label class="field" for="rule-hold-s">
              <span>Hold (seconds) — hysteresis before clearing</span>
              <input
                id="rule-hold-s"
                type="number"
                min="0"
                max="604800"
                step="1"
                value={holdS}
                disabled={busy}
                onInput={(e) => setHoldS(e.currentTarget.value)}
              />
            </label>
          </div>
          {error && (
            <div class="notice crit" role="alert">
              <Icon name="alert" />
              <div class="grow">
                <div class="notice-title">The rule was not saved</div>
                <div class="notice-text">{error}</div>
              </div>
            </div>
          )}
        </div>
        <div class="modal-actions">
          <Button variant="ghost" disabled={busy} onClick={props.onClose}>
            Cancel
          </Button>
          <Button variant="primary" loading={busy} onClick={() => void save()}>
            Save changes
          </Button>
        </div>
      </div>
    </div>
  );
}

// --- alert card ---------------------------------------------------------------

function AlertCard(props: {
  a: Alert;
  now: number;
  canModerate: boolean;
  busy: "" | "ack" | "resolve";
  error: string;
  onAck: () => void;
  onResolve: () => void;
}) {
  const { a, now, canModerate, busy, error } = props;
  const sev = severityMeta(a.severity);
  const st = alertStateMeta(a.state);
  const ctxEntries = Object.entries(asRecord(a.context));
  const canAck = a.state === "pending" || a.state === "firing";
  const canResolve = a.state === "pending" || a.state === "firing" || a.state === "acknowledged";
  const active = a.state === "firing" || a.state === "pending";
  return (
    <div class={`alert-card ${a.state}`}>
      <div class="alert-top">
        <Pill tone={sev.tone} tiny dot>
          {sev.label}
        </Pill>
        <Pill tone={st.tone} tiny dot title={st.title}>
          {st.label}
        </Pill>
        <span class="alert-kind">{alertKindLabel(a.kind)}</span>
        <span class="mono dim small">{a.server_id}</span>
        <span class="spacer" />
        <span class="mono dim small" title="Alert id">
          {a.alert_id}
        </span>
      </div>
      <div class="alert-msg">{a.message || alertKindLabel(a.kind)}</div>
      <div class="alert-meta">
        <span>
          Opened <b title={fmtDateTime(a.opened_at)}>{fmtAgo(a.opened_at, now)}</b>
        </span>
        {a.fired_at > 0 && (
          <span>
            Fired <b title={fmtDateTime(a.fired_at)}>{fmtAgo(a.fired_at, now)}</b>
          </span>
        )}
        {a.acknowledged_at ? (
          <span>
            Acknowledged by <b>{a.acknowledged_by || "—"}</b>{" "}
            <span title={fmtDateTime(a.acknowledged_at)}>{fmtAgo(a.acknowledged_at, now)}</span>
          </span>
        ) : null}
        {a.resolved_at ? (
          <span>
            Resolved <b title={fmtDateTime(a.resolved_at)}>{fmtAgo(a.resolved_at, now)}</b>
          </span>
        ) : null}
        {typeof a.value === "number" && a.value !== 0 && (
          <span>
            Value <b>{fmtValue(a.value)}</b>
          </span>
        )}
      </div>
      {ctxEntries.length > 0 && (
        <div class="alert-context">
          {ctxEntries.map(([k, v]) => (
            <Pill key={k} tone="neutral" tiny title={k}>
              {humanizeKey(k)}: {valueText(v)}
            </Pill>
          ))}
        </div>
      )}
      {error && (
        <div class="notice crit" role="alert">
          <Icon name="alert" />
          <div class="grow">{error}</div>
        </div>
      )}
      {canModerate && (canAck || canResolve) && (
        <div class="alert-actions">
          {canAck && (
            <Button
              size="sm"
              icon="check"
              loading={busy === "ack"}
              disabled={busy !== ""}
              onClick={props.onAck}
            >
              Acknowledge
            </Button>
          )}
          {canResolve && (
            <Button
              size="sm"
              variant={active ? "danger" : "default"}
              icon="x"
              loading={busy === "resolve"}
              disabled={busy !== ""}
              onClick={props.onResolve}
            >
              Resolve
            </Button>
          )}
        </div>
      )}
    </div>
  );
}

// --- screen -------------------------------------------------------------------

export interface AlertsScreenProps {
  game: NavGame;
  server: string;
  tick: number;
  now: number;
  grants: Grant[];
}

export function AlertsScreen({ game, server, tick, now, grants }: AlertsScreenProps) {
  const gameId = game.game_id;
  const [stateFilter, setStateFilter] = useState<StateFilter>("");
  const [severityFilter, setSeverityFilter] = useState<SeverityFilter>("");
  const [busyId, setBusyId] = useState("");
  const [busyKind, setBusyKind] = useState<"" | "ack" | "resolve">("");
  const [actionError, setActionError] = useState<{ id: string; message: string } | null>(null);
  const [actionNotice, setActionNotice] = useState("");

  const role = effectiveRole(grants, gameId);
  const rank = ROLE_RANK[role] || 0;
  const canMod = rank >= ROLE_RANK.moderator;
  const canOp = rank >= ROLE_RANK.operator;

  const list = useLoad(() => api.getAlerts(gameId, { state: stateFilter, server }), [gameId, server, stateFilter, tick]);
  const rules = useLoad(
    () => (canOp ? api.getAlertRules(gameId, server) : Promise.resolve(null)),
    [gameId, server, canOp, tick],
  );
  const [editing, setEditing] = useState<AlertRule | null>(null);
  const [ruleBusy, setRuleBusy] = useState("");
  const [ruleError, setRuleError] = useState("");

  useEffect(() => {
    setActionError(null);
    setActionNotice("");
  }, [stateFilter, server, gameId]);

  const act = async (a: Alert, kind: "ack" | "resolve") => {
    setBusyId(a.alert_id);
    setBusyKind(kind);
    setActionError(null);
    setActionNotice("");
    try {
      if (kind === "ack") await api.ackAlert(gameId, a.alert_id);
      else await api.resolveAlert(gameId, a.alert_id);
      setActionNotice(
        kind === "ack"
          ? `Acknowledged ${alertKindLabel(a.kind)} on ${a.server_id}.`
          : `Resolved ${alertKindLabel(a.kind)} on ${a.server_id}.`,
      );
      list.reload();
    } catch (err) {
      if (errorStatus(err) === 401) return;
      const message =
        err instanceof ApiError && err.code === "alert_resolved"
          ? "This alert was already resolved."
          : apiErrorMessage(err);
      setActionError({ id: a.alert_id, message });
      if (errorStatus(err) === 409 || errorStatus(err) === 404) list.reload();
    } finally {
      setBusyId("");
      setBusyKind("");
    }
  };

  const toggleRule = async (rule: AlertRule) => {
    const key = ruleKey(rule);
    setRuleBusy(key);
    setRuleError("");
    try {
      await api.updateAlertRule(gameId, rule.kind, { enabled: !rule.enabled }, rule.server_id);
      rules.reload();
    } catch (err) {
      if (errorStatus(err) === 401) return;
      setRuleError(apiErrorMessage(err));
    } finally {
      setRuleBusy("");
    }
  };

  const alerts = list.data?.alerts || [];
  const severities: SeverityFilter[] = ["critical", "warning"];
  for (const a of alerts) {
    if (a.severity && a.severity !== "critical" && a.severity !== "warning" && a.severity !== "info") continue;
    if (a.severity && !severities.includes(a.severity as SeverityFilter)) severities.push(a.severity as SeverityFilter);
  }
  if (alerts.some((a) => a.severity === "info") && !severities.includes("info")) severities.push("info");
  const severityOptions = SEVERITY_OPTIONS.filter((o) => o.value === "" || severities.includes(o.value)).concat(
    severities.filter((s) => !SEVERITY_OPTIONS.some((o) => o.value === s)).map((s) => ({ value: s, label: humanizeId(s) })),
  );
  const shown = severityFilter ? alerts.filter((a) => a.severity === severityFilter) : alerts;
  const firingCount = shown.filter((a) => a.state === "firing").length;

  const ruleList = rules.data?.rules || [];
  const rulesSub = server ? `Server ${server} · checked every 10 seconds` : "All servers · checked every 10 seconds";

  return (
    <>
      <div class="view">
        <Card className="filter-bar">
          <div class="row between">
            <div class="row">
              <span class="filter-label">State</span>
              <Segmented<StateFilter>
                ariaLabel="Filter alerts by state"
                value={stateFilter}
                onChange={setStateFilter}
                options={STATE_OPTIONS}
              />
              <span class="filter-label">Severity</span>
              <Segmented<SeverityFilter>
                ariaLabel="Filter alerts by severity"
                value={severityFilter}
                onChange={setSeverityFilter}
                options={severityOptions}
              />
            </div>
            <span class="dim small">
              {server ? `Server: ${server}` : "All servers"} · {plural(shown.length, "alert")} · {firingCount} firing
            </span>
          </div>
        </Card>

        {list.error && !list.data ? (
          <Card>
            <ErrorNotice message={apiErrorMessage(list.error)} onRetry={list.reload} />
          </Card>
        ) : list.loading && !list.data ? (
          <Card>
            <Loading label="Loading alerts…" />
          </Card>
        ) : (
          <>
            {list.error && (
              <ErrorNotice title="Refresh failed" message={apiErrorMessage(list.error)} onRetry={list.reload} />
            )}
            {actionNotice && (
              <div class="notice info" role="status">
                <Icon name="check" />
                <div class="grow">
                  <div class="notice-title">{actionNotice}</div>
                </div>
              </div>
            )}
            {shown.length === 0 ? (
              <Card>
                <EmptyState
                  icon="alert"
                  title={stateFilter || severityFilter ? "No alerts match these filters" : "No alerts"}
                  text={
                    stateFilter || severityFilter
                      ? "Try another state or severity, or another server."
                      : "Alerts appear here when a server goes down, hangs, crash-loops or crosses a rule threshold."
                  }
                />
              </Card>
            ) : (
              <div class="alert-list">
                {shown.map((a) => (
                  <AlertCard
                    key={a.alert_id}
                    a={a}
                    now={now}
                    canModerate={canMod}
                    busy={busyId === a.alert_id ? busyKind : ""}
                    error={actionError && actionError.id === a.alert_id ? actionError.message : ""}
                    onAck={() => void act(a, "ack")}
                    onResolve={() => void act(a, "resolve")}
                  />
                ))}
              </div>
            )}
          </>
        )}

        {canOp && (
          <Card
            title={
              <>
                Alert rules <span class="counter">{ruleList.length}</span>
              </>
            }
            sub={rulesSub}
            flush
          >
            {rules.error && !rules.data ? (
              <div class="card-section">
                <ErrorNotice message={apiErrorMessage(rules.error)} onRetry={rules.reload} />
              </div>
            ) : !rules.data ? (
              <Loading label="Loading alert rules…" />
            ) : ruleList.length === 0 ? (
              <div class="card-section">
                <EmptyNote>No alert rules are configured for these servers.</EmptyNote>
              </div>
            ) : (
              <>
                {rules.error && (
                  <div class="card-inline-notice">
                    <ErrorNotice title="Refresh failed" message={apiErrorMessage(rules.error)} onRetry={rules.reload} />
                  </div>
                )}
                {ruleError && (
                  <div class="card-inline-notice">
                    <div class="notice crit" role="alert">
                      <Icon name="alert" />
                      <div class="grow">
                        <div class="notice-title">The rule was not updated</div>
                        <div class="notice-text">{ruleError}</div>
                      </div>
                    </div>
                  </div>
                )}
                <Table
                  caption="Alert rules"
                  columns={[
                    { label: "Server" },
                    { label: "Rule" },
                    { label: "Enabled" },
                    { label: "Parameters" },
                    { label: "For", num: true },
                    { label: "Hold", num: true },
                    { label: "" },
                  ]}
                >
                  {ruleList.map((rule) => {
                    const key = ruleKey(rule);
                    return (
                      <tr key={key}>
                        <td class="mono">{rule.server_id}</td>
                        <td>
                          <b>{alertKindLabel(rule.kind)}</b>
                          <small class="dim cmd-sub mono">{rule.kind}</small>
                        </td>
                        <td>
                          <label class="check rule-toggle">
                            <input
                              type="checkbox"
                              checked={rule.enabled}
                              disabled={ruleBusy === key}
                              aria-label={`Enable ${alertKindLabel(rule.kind)} on ${rule.server_id}`}
                              onChange={() => void toggleRule(rule)}
                            />
                            <span>{ruleBusy === key ? "Saving…" : rule.enabled ? "On" : "Off"}</span>
                          </label>
                        </td>
                        <td class="small muted rule-params">{paramsText(rule.params)}</td>
                        <td class="num">{rule.for_s} s</td>
                        <td class="num">{rule.hold_s} s</td>
                        <td class="num">
                          <Button size="sm" icon="sliders" onClick={() => setEditing(rule)}>
                            Edit
                          </Button>
                        </td>
                      </tr>
                    );
                  })}
                </Table>
              </>
            )}
          </Card>
        )}
      </div>

      {editing && (
        <RuleEditModal
          gameId={gameId}
          rule={editing}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setRuleError("");
            rules.reload();
          }}
        />
      )}
    </>
  );
}
