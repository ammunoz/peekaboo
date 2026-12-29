// Shared Commands UI: catalog hooks, role checks, arg forms, result modal and
// recent-commands table. Used by Live rooms (server/room/player scope) and the
// Players screen (player scope). See docs/reference/api-http.md "Commands".

import { useEffect, useRef, useState } from "preact/hooks";
import { api, ApiError, apiErrorMessage, errorStatus } from "./api";
import type {
  CommandArgSpec,
  CommandDef,
  CommandView,
  CommandsResponse,
  CommandState,
} from "./api";
import { Button, Card, EmptyNote, ErrorNotice, Pill, Table, useLoad } from "./ui";
import type { PillTone } from "./ui";
import { Icon } from "./icons";
import { fmtAgo, fmtDateTime, humanizeId, humanizeKey, ROLE_RANK } from "./format";
import { asRecord, valueText } from "./screens/module-kit";

export const UNCONFIRMED_TEXT = "Outcome unconfirmed — the command may or may not have happened";

// --- catalog hooks ------------------------------------------------------------

export function useCommandCatalog(gameId: string, server: string, enabled: boolean, tick: number) {
  return useLoad<CommandsResponse | null>(
    () => (enabled ? api.getCommands(gameId, server) : Promise.resolve(null)),
    [gameId, server, enabled, tick],
  );
}

// useCommandCatalogMap loads one catalog per server. Used on Players where rows
// from several servers can be visible at once (the sidebar filter is "all").
export function useCommandCatalogMap(gameId: string, servers: string[], enabled: boolean, tick: number) {
  const key = Array.from(new Set(servers.filter(Boolean))).sort().join("\u0000");
  return useLoad<Record<string, CommandsResponse>>(async () => {
    if (!enabled || !key) return {};
    const list = key.split("\u0000");
    const entries = await Promise.all(
      list.map(async (s) => {
        try {
          return [s, await api.getCommands(gameId, s)] as const;
        } catch (err) {
          if (err instanceof ApiError && err.status === 401) throw err;
          return [s, null] as const;
        }
      }),
    );
    const out: Record<string, CommandsResponse> = {};
    for (const [s, data] of entries) if (data) out[s] = data;
    return out;
  }, [gameId, key, enabled, tick]);
}

// --- command metadata ---------------------------------------------------------

export function scopesOf(def: CommandDef): string[] {
  if (def.scopes && def.scopes.length > 0) return def.scopes;
  return def.scope ? [def.scope] : [];
}

// roleAllowsCommand mirrors the server rule: commands need at least moderator,
// and at least the command's declared minimum role. The server still enforces.
export function roleAllowsCommand(role: string, def: CommandDef): boolean {
  const rank = ROLE_RANK[role] || 0;
  const needed = Math.max(ROLE_RANK.moderator, ROLE_RANK[def.role] || 0);
  return rank >= needed;
}

const UNAVAILABLE_REASON: Record<string, string> = {
  no_handler: "The server has not registered a handler for this command.",
  server_not_ok: "The server is not healthy — commands are only sent while health is ok.",
  server_required: "Select a server first.",
};

export function commandUnavailableText(reason?: string): string {
  return (reason && UNAVAILABLE_REASON[reason]) || "This command is not available right now.";
}

// commandBlockReason returns why a command button must be disabled, or "".
export function commandBlockReason(def: CommandDef, serverId: string): string {
  if (!def.available) return commandUnavailableText(def.reason || (serverId ? "" : "server_required"));
  if (!serverId) return commandUnavailableText("server_required");
  return "";
}

export function commandLabel(def: CommandDef): string {
  return def.label || humanizeId(def.name);
}

function commandIcon(def: CommandDef): string {
  switch (def.name) {
    case "message":
      return "send";
    case "kick":
      return "user";
    case "close_room":
      return "x";
    case "end_round":
      return "check";
    case "drain":
      return "activity";
    case "maintenance":
      return "alert";
    default:
      return "chevron";
  }
}

export function commandStateMeta(state: CommandState): { tone: PillTone; label: string; title?: string } {
  switch (state) {
    case "pending":
      return { tone: "neutral", label: "Pending", title: "Queued for delivery" };
    case "sent":
      return { tone: "info", label: "Sent", title: "Delivered; waiting for the handler result" };
    case "succeeded":
      return { tone: "ok", label: "Succeeded" };
    case "failed":
      return { tone: "crit", label: "Failed" };
    case "rejected":
      return { tone: "warn", label: "Rejected", title: "The server refused the command" };
    case "unconfirmed":
      return { tone: "warn", label: "Unconfirmed", title: UNCONFIRMED_TEXT };
    default:
      return { tone: "neutral", label: humanizeId(state || "unknown") };
  }
}

export function CommandStatePill({ state }: { state: CommandState }) {
  const meta = commandStateMeta(state);
  return (
    <Pill tone={meta.tone} tiny dot title={meta.title}>
      {meta.label}
    </Pill>
  );
}

export function commandResultText(c: CommandView): string {
  if (c.state === "unconfirmed") return UNCONFIRMED_TEXT;
  const r = asRecord(c.result);
  const bits: string[] = [];
  if (r.code) bits.push(String(r.code));
  if (r.message) bits.push(String(r.message));
  if (bits.length > 0) return bits.join(" — ");
  if (r.status) return String(r.status);
  if (c.state === "pending") return "Queued…";
  if (c.state === "sent") return "Waiting for result…";
  if (c.state === "succeeded") return "OK";
  if (c.state === "failed" || c.state === "rejected") return "No result message";
  return "—";
}

export function targetText(target: Record<string, unknown> | null | undefined): string {
  const t = target || {};
  const parts: string[] = [];
  if (typeof t.player_ref === "string" && t.player_ref) parts.push(`player ${t.player_ref}`);
  if (typeof t.room_id === "string" && t.room_id) parts.push(`room ${t.room_id}`);
  return parts.length > 0 ? parts.join(" · ") : "server";
}

export function argsText(args: Record<string, unknown> | null | undefined): string {
  const entries = Object.entries(args || {});
  if (entries.length === 0) return "";
  return entries.map(([k, v]) => `${k}=${valueText(v)}`).join(" · ");
}

export function newIdempotencyKey(): string {
  try {
    if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
      return crypto.randomUUID();
    }
  } catch {
    // fall through to the non-crypto fallback
  }
  return `ui-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 12)}`;
}

function runeLen(s: string): number {
  return Array.from(s).length;
}

// --- form helpers -------------------------------------------------------------

export function initialCommandValues(def: CommandDef): Record<string, string | boolean> {
  const out: Record<string, string | boolean> = {};
  for (const [k, spec] of Object.entries(def.args || {})) {
    out[k] = spec.type === "bool" ? false : "";
  }
  return out;
}

const INT_RE = /^-?\d+$/;

// buildCommandArgs validates the form against the command's args spec and
// returns the typed args object plus per-field errors.
export function buildCommandArgs(
  def: CommandDef,
  values: Record<string, string | boolean>,
): { args: Record<string, unknown>; errors: Record<string, string> } {
  const args: Record<string, unknown> = {};
  const errors: Record<string, string> = {};
  for (const [k, spec] of Object.entries(def.args || {})) {
    const label = spec.label || humanizeKey(k);
    const raw = values[k];
    if (spec.type === "bool") {
      const checked = raw === true;
      if (spec.optional) {
        if (checked) args[k] = true;
      } else {
        args[k] = checked;
      }
      continue;
    }
    const s = typeof raw === "string" ? raw : "";
    if (s.trim() === "") {
      if (spec.optional) continue;
      errors[k] = `${label} is required.`;
      continue;
    }
    switch (spec.type) {
      case "enum": {
        if (spec.values && spec.values.length > 0 && !spec.values.includes(s)) {
          errors[k] = `Choose one of: ${spec.values.join(", ")}.`;
          break;
        }
        args[k] = s;
        break;
      }
      case "int": {
        if (!INT_RE.test(s.trim())) {
          errors[k] = `${label} must be a whole number.`;
          break;
        }
        const n = Number(s.trim());
        if (!Number.isSafeInteger(n)) {
          errors[k] = `${label} is out of range.`;
          break;
        }
        args[k] = n;
        break;
      }
      case "float":
      case "number": {
        const n = Number(s.trim());
        if (!isFinite(n)) {
          errors[k] = `${label} must be a number.`;
          break;
        }
        args[k] = n;
        break;
      }
      case "string":
      default: {
        if (spec.max_len !== undefined && runeLen(s) > spec.max_len) {
          errors[k] = `${label} must be at most ${spec.max_len} characters.`;
          break;
        }
        args[k] = s;
        break;
      }
    }
  }
  return { args, errors };
}

// --- buttons ------------------------------------------------------------------

export interface CommandRequest {
  def: CommandDef;
  serverId: string;
  target: Record<string, unknown>;
  /** Human description of what the command targets, e.g. "room r_1". */
  context: string;
  role: string;
  onDone?: () => void;
}

export function CommandButton(props: {
  def: CommandDef;
  serverId: string;
  role: string;
  target: Record<string, unknown>;
  context: string;
  onRun: (req: CommandRequest) => void;
  variant?: "default" | "primary" | "danger" | "ghost";
}) {
  const { def } = props;
  if (!roleAllowsCommand(props.role, def)) return null;
  const blocked = commandBlockReason(def, props.serverId);
  const label = commandLabel(def);
  const variant = props.variant || (def.danger === "high" ? "danger" : "default");
  return (
    <Button
      size="sm"
      variant={variant}
      icon={commandIcon(def)}
      disabled={blocked !== ""}
      title={blocked || def.description || label}
      onClick={() => {
        if (blocked) return;
        props.onRun({
          def,
          serverId: props.serverId,
          target: props.target,
          context: props.context,
          role: props.role,
        });
      }}
    >
      {label}
    </Button>
  );
}

// BlockedReasons lists the visible commands that cannot run right now and why.
export function CommandBlockedList(props: { defs: CommandDef[]; serverId: string }) {
  const blocked = props.defs.filter((d) => commandBlockReason(d, props.serverId) !== "");
  if (blocked.length === 0) return null;
  return (
    <ul class="cmd-block-list">
      {blocked.map((d) => (
        <li key={d.name}>
          <Icon name="info" />
          <span>
            <b>{commandLabel(d)}</b>: {commandBlockReason(d, props.serverId)}
          </span>
        </li>
      ))}
    </ul>
  );
}

export function ServerActionsBar(props: {
  defs: CommandDef[];
  serverId: string;
  role: string;
  onRun: (req: CommandRequest) => void;
  loading?: boolean;
  error?: Error | null;
  onRetry?: () => void;
}) {
  const serverDefs = props.defs.filter((d) => scopesOf(d).includes("server") && roleAllowsCommand(props.role, d));
  if (props.error && !props.loading && serverDefs.length === 0) {
    return (
      <Card title="Server actions">
        <ErrorNotice message={apiErrorMessage(props.error)} onRetry={props.onRetry} />
      </Card>
    );
  }
  if (serverDefs.length === 0) return null;
  return (
    <Card
      className="cmd-bar"
      title="Server actions"
      sub={
        props.serverId
          ? `Server-wide commands for ${props.serverId}`
          : "Server-wide commands — select a server in the sidebar to enable them"
      }
    >
      {props.error && (
        <div class="cmd-inline-error">
          <ErrorNotice title="Refresh failed" message={apiErrorMessage(props.error)} onRetry={props.onRetry} />
        </div>
      )}
      <div class="row cmd-buttons">
        {serverDefs.map((d) => (
          <CommandButton
            key={d.name}
            def={d}
            serverId={props.serverId}
            role={props.role}
            target={{}}
            context="server"
            onRun={props.onRun}
          />
        ))}
      </div>
      <CommandBlockedList defs={serverDefs} serverId={props.serverId} />
    </Card>
  );
}

export function RecentCommandsCard(props: {
  data: CommandsResponse | null;
  loading: boolean;
  error: Error | null;
  onRetry: () => void;
  now: number;
}) {
  const { data } = props;
  if (!data) {
    if (props.error) {
      return (
        <Card title="Recent commands">
          <ErrorNotice message={apiErrorMessage(props.error)} onRetry={props.onRetry} />
        </Card>
      );
    }
    return null;
  }
  const recent = data.recent || [];
  return (
    <Card
      title={
        <>
          Recent commands <span class="counter">{recent.length}</span>
        </>
      }
      sub={data.server_id ? `Newest first for ${data.server_id}` : "Newest first across all servers"}
      flush
    >
      {props.error && (
        <div class="card-inline-notice">
          <ErrorNotice title="Refresh failed" message={apiErrorMessage(props.error)} onRetry={props.onRetry} />
        </div>
      )}
      {recent.length === 0 ? (
        <div class="card-section">
          <EmptyNote>No commands have been sent yet.</EmptyNote>
        </div>
      ) : (
        <Table
          caption="Recent commands"
          columns={[
            { label: "When" },
            { label: "Command" },
            { label: "Target" },
            { label: "Requested by" },
            { label: "State" },
            { label: "Result" },
          ]}
        >
          {recent.map((c) => {
            const args = argsText(c.args);
            return (
              <tr key={c.command_id}>
                <td class="when" title={fmtDateTime(c.requested_at)}>
                  {fmtAgo(c.requested_at, props.now)}
                  <small>{fmtDateTime(c.requested_at)}</small>
                </td>
                <td>
                  <b>{humanizeId(c.name)}</b>
                  <small class="dim cmd-sub">
                    {c.server_id}
                    {args ? ` · ${args}` : ""}
                  </small>
                </td>
                <td class="mono cmd-target">{targetText(c.target)}</td>
                <td class="who">{c.requested_by || "—"}</td>
                <td>
                  <CommandStatePill state={c.state} />
                </td>
                <td class={c.state === "unconfirmed" ? "cmd-result warn-text" : "cmd-result"}>{commandResultText(c)}</td>
              </tr>
            );
          })}
        </Table>
      )}
    </Card>
  );
}

// --- modal --------------------------------------------------------------------

function ArgsField(props: {
  name: string;
  spec: CommandArgSpec;
  value: string | boolean;
  error?: string;
  onChange: (value: string | boolean) => void;
}) {
  const { name, spec, value, error } = props;
  const label = spec.label || humanizeKey(name);
  const inputId = `cmd-arg-${name}`;
  const optional = spec.optional === true;
  return (
    <label class="field cmd-field" for={inputId}>
      <span>
        {label}
        {optional ? " (optional)" : ""}
      </span>
      {spec.type === "bool" ? (
        <span class="check cmd-check">
          <input
            id={inputId}
            type="checkbox"
            checked={value === true}
            onChange={(e) => props.onChange(e.currentTarget.checked)}
          />
          <span>{value === true ? "Enabled" : "Disabled"}</span>
        </span>
      ) : spec.type === "enum" ? (
        <select id={inputId} value={typeof value === "string" ? value : ""} onChange={(e) => props.onChange(e.currentTarget.value)}>
          <option value="">{optional ? "Not set" : "Choose…"}</option>
          {(spec.values || []).map((v) => (
            <option key={v} value={v}>
              {v}
            </option>
          ))}
        </select>
      ) : spec.type === "int" || spec.type === "float" || spec.type === "number" ? (
        <input
          id={inputId}
          type="number"
          step={spec.type === "int" ? "1" : "any"}
          value={typeof value === "string" ? value : ""}
          placeholder={optional ? "Optional" : ""}
          onInput={(e) => props.onChange(e.currentTarget.value)}
        />
      ) : (
        <input
          id={inputId}
          type="text"
          value={typeof value === "string" ? value : ""}
          maxLength={spec.max_len}
          placeholder={optional ? "Optional" : ""}
          onInput={(e) => props.onChange(e.currentTarget.value)}
        />
      )}
      {error && (
        <small class="cmd-field-error" role="alert">
          {error}
        </small>
      )}
      {!optional && spec.type !== "bool" && spec.max_len !== undefined && !error && (
        <small class="dim">Required · at most {spec.max_len} characters</small>
      )}
    </label>
  );
}

export function CommandModal(props: {
  gameId: string;
  req: CommandRequest;
  onClose: () => void;
}) {
  const { gameId, req } = props;
  const { def } = req;
  const [values, setValues] = useState<Record<string, string | boolean>>(() => initialCommandValues(def));
  const [reason, setReason] = useState("");
  const [showErrors, setShowErrors] = useState(false);
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});
  const [reasonError, setReasonError] = useState("");
  const [submitError, setSubmitError] = useState<{ status: number; code: string; message: string } | null>(null);
  const [result, setResult] = useState<CommandView | null>(null);
  const [busy, setBusy] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [key] = useState(() => newIdempotencyKey());
  const onDoneRef = useRef(req.onDone);
  onDoneRef.current = req.onDone;

  const high = def.danger === "high";
  const title = commandLabel(def);
  const argEntries = Object.entries(def.args || {});
  const needsReason = high;
  const reasonTrim = reason.trim();
  const reasonLen = runeLen(reasonTrim);

  const validateReason = (): string => {
    if (needsReason && reasonTrim === "") return "A reason is required for this command.";
    if (reasonLen > 500) return "Reason must be at most 500 characters.";
    return "";
  };

  // Poll the command view while the outcome is not terminal.
  useEffect(() => {
    if (!result) return;
    if (result.state !== "pending" && result.state !== "sent") return;
    const id = result.command_id;
    let cancelled = false;
    let attempts = 0;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const poll = async () => {
      if (cancelled) return;
      attempts += 1;
      try {
        const res = await api.getCommand(gameId, id);
        if (cancelled) return;
        setResult(res.command);
        if (res.command.state !== "pending" && res.command.state !== "sent") {
          onDoneRef.current?.();
          return;
        }
      } catch {
        // keep polling until the attempt budget is used up
      }
      if (!cancelled && attempts < 12) timer = setTimeout(poll, 1500);
    };
    timer = setTimeout(poll, 1200);
    return () => {
      cancelled = true;
      if (timer) clearTimeout(timer);
    };
  }, [gameId, result?.command_id, result?.state]);

  // Escape closes the modal unless a request is in flight.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !busy) props.onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [busy]);

  const submit = async () => {
    const errs: Record<string, string> = {};
    if (!req.serverId) errs._server = commandUnavailableText("server_required");
    const builtNow = buildCommandArgs(def, values);
    Object.assign(errs, builtNow.errors);
    const rErr = validateReason();
    setFieldErrors(errs);
    setReasonError(rErr);
    setShowErrors(true);
    if (Object.keys(errs).length > 0 || rErr !== "") return;
    setBusy(true);
    setSubmitError(null);
    try {
      const res = await api.postCommand(gameId, {
        server_id: req.serverId,
        name: def.name,
        target: req.target,
        args: builtNow.args,
        ...(reasonTrim ? { reason: reasonTrim } : {}),
        idempotency_key: key,
      });
      setResult(res.command);
      onDoneRef.current?.();
    } catch (err) {
      if (errorStatus(err) === 401) return;
      setSubmitError({
        status: errorStatus(err),
        code: err instanceof ApiError ? err.code : "",
        message: apiErrorMessage(err),
      });
      onDoneRef.current?.();
    } finally {
      setBusy(false);
    }
  };

  const refreshStatus = async () => {
    if (!result) return;
    setRefreshing(true);
    try {
      const res = await api.getCommand(gameId, result.command_id);
      setResult(res.command);
    } catch (err) {
      if (errorStatus(err) === 401) return;
      setSubmitError({ status: errorStatus(err), code: err instanceof ApiError ? err.code : "", message: apiErrorMessage(err) });
    } finally {
      setRefreshing(false);
    }
  };

  let body;
  if (result) {
    const stateMeta = commandStateMeta(result.state);
    const r = asRecord(result.result);
    const dataVal = r.data;
    const hasData = dataVal !== undefined && dataVal !== null && !(typeof dataVal === "object" && Object.keys(asRecord(dataVal)).length === 0);
    const waiting = result.state === "pending" || result.state === "sent";
    body = (
      <>
        <div class="cmd-result-panel" role="status">
          <div class="row">
            <CommandStatePill state={result.state} />
            <span class="mono dim small">{result.command_id}</span>
            {result.state === "succeeded" && (
              <span class="action-ok">
                {r.message ? String(r.message) : "The server confirmed the command."}
              </span>
            )}
          </div>
          {result.state === "unconfirmed" ? (
            <div class="notice warn cmd-unconfirmed" role="alert">
              <Icon name="alert" />
              <div class="grow">
                <div class="notice-title">{UNCONFIRMED_TEXT}</div>
                <div class="notice-text">
                  The server did not confirm whether the command ran before its deadline. Check the game and the
                  recent commands list before sending it again.
                </div>
              </div>
            </div>
          ) : result.state === "succeeded" ? null : waiting ? (
            <div class="notice info">
              <Icon name="clock" />
              <div class="grow">
                <div class="notice-title">Waiting for the game server to report a result…</div>
                <div class="notice-text">This panel updates automatically when the result arrives.</div>
              </div>
            </div>
          ) : (
            <div class="notice crit">
              <Icon name="alert" />
              <div class="grow">
                <div class="notice-title">
                  {result.state === "rejected" ? "Command rejected by the server" : "Command failed"}
                </div>
                <div class="notice-text">{commandResultText(result)}</div>
              </div>
            </div>
          )}
          <div class="facts">
            <div class="fact">
              <span>State</span>
              <b>{stateMeta.label}</b>
            </div>
            {r.status !== undefined && r.status !== "" && (
              <div class="fact">
                <span>Status</span>
                <b class="mono fact-val">{String(r.status)}</b>
              </div>
            )}
            {r.code !== undefined && r.code !== "" && (
              <div class="fact">
                <span>Code</span>
                <b class="mono fact-val">{String(r.code)}</b>
              </div>
            )}
            {r.message !== undefined && r.message !== "" && (
              <div class="fact">
                <span>Message</span>
                <b>{String(r.message)}</b>
              </div>
            )}
            {result.completed_at ? (
              <div class="fact">
                <span>Completed</span>
                <b>{fmtDateTime(result.completed_at)}</b>
              </div>
            ) : null}
          </div>
          {hasData && <pre class="json cmd-json">{JSON.stringify(dataVal, null, 2)}</pre>}
          {result.state === "failed" || result.state === "rejected" ? (
            <div class="hint">The server did not carry out the command as requested.</div>
          ) : null}
        </div>
        {submitError && (
          <div class="notice crit" role="alert">
            <Icon name="alert" />
            <div class="grow">
              <div class="notice-title">Status check failed</div>
              <div class="notice-text">{submitError.message}</div>
            </div>
          </div>
        )}
        <div class="modal-actions">
          {waiting && (
            <Button icon="refresh" loading={refreshing} onClick={refreshStatus}>
              Check status
            </Button>
          )}
          <Button variant="primary" onClick={props.onClose}>
            Close
          </Button>
        </div>
      </>
    );
  } else {
    body = (
      <>
        <div class="modal-body">
          <div class="cmd-context">
            <span class="dim">Command</span> <b>{title}</b> <span class="mono dim small">{def.name}</span>
            <span class="dim"> · </span>
            <span class="dim">Target</span> <b>{req.context}</b>
            <span class="dim"> · </span>
            <span class="dim">Server</span> <b class="mono">{req.serverId || "—"}</b>
          </div>
          {def.description && <p class="cmd-desc">{def.description}</p>}
          {high && (
            <div class="notice crit" role="alert">
              <Icon name="alert" />
              <div class="grow">
                <div class="notice-title">High-impact action</div>
                <div class="notice-text">
                  This immediately affects players or the room. Check the target, enter a reason, and review the impact
                  before sending.
                </div>
              </div>
            </div>
          )}
          {def.danger === "medium" && (
            <div class="notice warn" role="note">
              <Icon name="info" />
              <div class="grow">
                <div class="notice-title">Changes server or room state</div>
                <div class="notice-text">Make sure this is what you want before sending.</div>
              </div>
            </div>
          )}
          {argEntries.length > 0 && (
            <div class="cmd-args">
              {argEntries.map(([name, spec]) => (
                <ArgsField
                  key={name}
                  name={name}
                  spec={spec}
                  value={values[name]}
                  error={showErrors ? fieldErrors[name] : undefined}
                  onChange={(v) => setValues((prev) => ({ ...prev, [name]: v }))}
                />
              ))}
            </div>
          )}
          <label class="field" for="cmd-reason">
            <span>
              Reason {needsReason ? "(required)" : "(optional)"} — recorded in the audit log
            </span>
            <textarea
              id="cmd-reason"
              class="inp"
              maxLength={500}
              rows={2}
              placeholder={needsReason ? "Why are you doing this?" : "Optional context for the audit log"}
              value={reason}
              onInput={(e) => {
                setReason(e.currentTarget.value);
                if (showErrors) setReasonError(validateReason());
              }}
            />
            {showErrors && reasonError && (
              <small class="cmd-field-error" role="alert">
                {reasonError}
              </small>
            )}
          </label>
          {showErrors && fieldErrors._server && (
            <div class="notice crit" role="alert">
              <Icon name="alert" />
              <div class="grow">{fieldErrors._server}</div>
            </div>
          )}
          {submitError && (
            <div class="notice crit" role="alert">
              <Icon name="alert" />
              <div class="grow">
                <div class="notice-title">
                  Command not sent{submitError.status ? ` (HTTP ${submitError.status})` : ""}
                  {submitError.code ? ` · ${submitError.code}` : ""}
                </div>
                <div class="notice-text">{submitError.message}</div>
              </div>
            </div>
          )}
        </div>
        <div class="modal-actions">
          <Button variant="ghost" disabled={busy} onClick={props.onClose}>
            Cancel
          </Button>
          <Button
            variant={high ? "danger" : "primary"}
            icon={commandIcon(def)}
            loading={busy}
            onClick={submit}
          >
            {busy ? "Sending…" : `Send ${title}`}
          </Button>
        </div>
      </>
    );
  }

  return (
    <div
      class="overlay"
      onClick={(e) => {
        if (e.target === e.currentTarget && !busy) props.onClose();
      }}
    >
      <div class="modal" role="dialog" aria-modal="true" aria-label={title}>
        <div class="modal-h">
          <div class={`modal-ic${high ? " danger" : def.danger === "medium" ? " warn" : ""}`}>
            <Icon name={commandIcon(def)} />
          </div>
          <div class="modal-head grow">
            <div class="modal-title">{result ? title : `${title}?`}</div>
            <div class="modal-sub">
              {req.context === "server" ? "server-wide" : req.context} · server {req.serverId}
            </div>
          </div>
        </div>
        {body}
      </div>
    </div>
  );
}

// CommandCatalogView is a small helper for screens that want role filtering for
// a single catalog (e.g. Players rows). It returns the defs the role can run.
export function visibleCommandDefs(defs: CommandDef[] | undefined, role: string, scope?: "server" | "room" | "player"): CommandDef[] {
  return (defs || []).filter((d) => roleAllowsCommand(role, d) && (!scope || scopesOf(d).includes(scope)));
}
