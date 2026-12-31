// Operations screen: server control (restart, apply pending, rollback, discard
// pending, probe, logs, hold) with impact previews, job results, recent jobs
// and the operations audit trail. See docs/reference/api-http.md "Operations".

import { useCallback, useEffect, useRef, useState } from "preact/hooks";
import type { ComponentChildren } from "preact";
import { api, ApiError, apiErrorMessage, errorStatus } from "../api";
import type {
  AuditEntry,
  NavGame,
  OpsExecResult,
  OpsJob,
  OpsOverview,
  OpsPreview,
  OpsProbe,
  OpsRunResponse,
} from "../api";
import { Button, Card, EmptyNote, ErrorNotice, HealthPill, Loading, Pill, Table, useLoad } from "../ui";
import type { PillTone } from "../ui";
import { Icon } from "../icons";
import { fmtAgo, fmtDateTime, fmtDuration, humanizeId } from "../format";
import { asRecord } from "./module-kit";
import { newIdempotencyKey } from "../commands";

// --- metadata -----------------------------------------------------------------

interface ActionMeta {
  title: string;
  question: string;
  icon: string;
  tone: "" | "pink" | "warn" | "danger" | "green";
  desc: string;
  button: string;
  variant: "danger" | "default" | "primary";
}

const ACTION_META: Record<string, ActionMeta> = {
  restart: {
    title: "Restart server",
    question: "Restart the server?",
    icon: "power",
    tone: "danger",
    desc: "Restarts the server service. Connected players are disconnected and the server is briefly unavailable.",
    button: "Restart now",
    variant: "danger",
  },
  apply_pending: {
    title: "Apply pending release",
    question: "Apply the pending release?",
    icon: "layers",
    tone: "pink",
    desc: "Applies the pending release content to the server. This restarts the service and disconnects running sessions.",
    button: "Apply pending",
    variant: "danger",
  },
  rollback: {
    title: "Roll back",
    question: "Roll back to the previous release?",
    icon: "undo",
    tone: "pink",
    desc: "Swaps the server back to the previous release. Use when a deploy breaks the live server; running sessions end.",
    button: "Roll back now",
    variant: "danger",
  },
  discard_pending: {
    title: "Discard pending release",
    question: "Discard the pending release?",
    icon: "x",
    tone: "warn",
    desc: "Discards pending release content so it is not applied. The running version is unchanged.",
    button: "Discard pending",
    variant: "danger",
  },
  probe: {
    title: "Probe",
    question: "Probe the server?",
    icon: "activity",
    tone: "green",
    desc: "Asks the server for its unit, version, drain and pending state. Read-only.",
    button: "Run probe",
    variant: "default",
  },
  logs: {
    title: "Logs",
    question: "Show server logs?",
    icon: "layers",
    tone: "",
    desc: "Collects recent service logs. Read-only.",
    button: "Show logs",
    variant: "default",
  },
  hold_set: {
    title: "Set hold",
    question: "Set the maintenance hold?",
    icon: "lock",
    tone: "warn",
    desc: "Creates a hold so automatic deploys wait. Drain and restart or roll back while the hold is in place, then clear it when the server is healthy.",
    button: "Set hold",
    variant: "default",
  },
  hold_clear: {
    title: "Clear hold",
    question: "Clear the maintenance hold?",
    icon: "lock",
    tone: "",
    desc: "Removes the hold so automatic deploys can resume. Only clear it when nothing is pending and the server is healthy.",
    button: "Clear hold",
    variant: "default",
  },
};

function actionMeta(action: string): ActionMeta {
  return (
    ACTION_META[action] || {
      title: humanizeId(action),
      question: `${humanizeId(action)}?`,
      icon: "sliders",
      tone: "warn",
      desc: "Run this server operation.",
      button: "Confirm",
      variant: "danger",
    }
  );
}

const FORCE_ACTIONS = new Set(["restart", "apply_pending", "rollback", "discard_pending"]);

const CAP_LABELS: { key: keyof OpsOverview["capabilities"]; label: string }[] = [
  { key: "restart", label: "Restart" },
  { key: "apply_pending", label: "Apply pending" },
  { key: "rollback", label: "Rollback" },
  { key: "discard_pending", label: "Discard pending" },
  { key: "logs", label: "Logs" },
  { key: "probe", label: "Probe" },
  { key: "hold", label: "Hold" },
];

const BLOCKER_TEXT: Record<string, string> = {
  unsupported: "This action is not configured by the adapter.",
  hold_unsupported: "This adapter does not support maintenance holds.",
  hold_not_set: "Set a maintenance hold before running this action.",
  hold_unknown: "The hold state is unknown because its folder is not visible.",
  probe_required: "The adapter has no probe configured, so preconditions cannot be checked.",
  pending: "A release is pending. Apply or discard it first.",
  not_drained: "The server is not drained — active sessions are still running.",
  force_not_allowed: "Force is not allowed for this action.",
  probe_failed: "The server probe failed, so its state is unknown.",
};

function blockerText(code: string): string {
  return BLOCKER_TEXT[code] || humanizeId(code);
}

// --- value helpers ------------------------------------------------------------

function pendingText(p: unknown): string {
  if (p === null || p === undefined) return "None";
  if (typeof p === "string") return p.trim() === "" ? "None" : p;
  if (typeof p === "boolean") return p ? "Yes" : "None";
  if (typeof p === "number") return p === 0 ? "None" : String(p);
  if (Array.isArray(p)) return p.length === 0 ? "None" : JSON.stringify(p);
  if (typeof p === "object") return Object.keys(asRecord(p)).length === 0 ? "None" : JSON.stringify(p);
  return String(p);
}

function holdNode(hold: boolean | null | undefined, unknown = false, holdError = ""): ComponentChildren {
  if (hold === true) {
    return (
      <Pill tone="warn" tiny dot title="Automatic deploys are paused">
        On
      </Pill>
    );
  }
  if (hold === false) {
    return (
      <Pill tone="neutral" tiny dot title="Automatic deploys can run">
        Off
      </Pill>
    );
  }
  if (unknown) {
    return (
      <Pill tone="warn" tiny title={holdError || "The hold folder is not visible, so the hold state is unknown"}>
        Unknown
      </Pill>
    );
  }
  return (
    <Pill tone="neutral" tiny title="This adapter does not configure a hold file">
      Not supported
    </Pill>
  );
}

function jobStateTone(state: string): PillTone {
  switch (state) {
    case "succeeded":
      return "ok";
    case "failed":
      return "crit";
    case "running":
    case "pending":
      return "info";
    default:
      return "neutral";
  }
}

function JobStatePill({ state }: { state: string }) {
  return (
    <Pill tone={jobStateTone(state)} tiny dot>
      {humanizeId(state || "unknown")}
    </Pill>
  );
}

function jobExec(job: OpsJob | null): OpsExecResult | null {
  if (!job) return null;
  const r = asRecord(job.result);
  const inner = r.result;
  if (inner && typeof inner === "object" && !Array.isArray(inner)) return inner as OpsExecResult;
  return null;
}

function jobErrorText(job: OpsJob | null): string {
  if (!job) return "";
  const r = asRecord(job.result);
  if (r.ok === false) {
    const bits: string[] = [];
    if (r.error) bits.push(String(r.error));
    if (r.message) bits.push(String(r.message));
    if (Array.isArray(r.blockers) && r.blockers.length > 0) {
      bits.push(`Blockers: ${r.blockers.map((b) => blockerText(String(b))).join(" ")}`);
    }
    return bits.join(" — ");
  }
  if (job.error) return job.error;
  return "";
}

interface ReleaseRefView {
  id: string;
  commit?: string;
  metadata?: string;
  staged_at?: string;
}

interface ReleaseResultView {
  schema?: number;
  result: string;
  reason?: string;
  message?: string;
  current?: ReleaseRefView | null;
  previous?: ReleaseRefView | null;
  waiting?: ReleaseRefView | null;
}

const RELEASE_RESULT_NAMES = new Set([
  "staged",
  "applied",
  "rolled_back",
  "restarted",
  "discarded",
  "idle",
  "status",
  "started",
  "error",
  "refused",
  "waiting",
  "failed_rolled_back",
  "rollback_failed",
  "rejected",
  "busy",
]);

// parseReleaseResult recognizes the one-line release result printed by the
// release adapter's trigger command.
function parseReleaseResult(job: OpsJob | null): ReleaseResultView | null {
  const exec = jobExec(job);
  const stdout = typeof exec?.stdout === "string" ? exec.stdout.trim() : "";
  if (!stdout.startsWith("{")) return null;
  try {
    const raw = asRecord(JSON.parse(stdout));
    if (raw.schema !== 1 || typeof raw.result !== "string" || !RELEASE_RESULT_NAMES.has(raw.result)) return null;
    return raw as unknown as ReleaseResultView;
  } catch {
    return null;
  }
}

function releaseReasonWait(reason: string | undefined): string {
  switch (reason) {
    case "game_running":
      return "Waiting: a game is running";
    case "unknown_state":
      return "Waiting: the game state is unknown";
    case "drain_unconfirmed":
      return "Waiting: the game has not confirmed it is drained";
    case "held":
      return "Waiting: a maintenance hold is set";
    case "release_waiting":
      return "Waiting: a release is already pending";
    default:
      return "Waiting";
  }
}

function releaseDetailFinished(detail: string, baseline: string, requestedAt: number): boolean {
  if (!detail.includes("last result:")) return false;
  const m = detail.match(/ at (\S+)/);
  const at = m ? Date.parse(m[1]) : Number.NaN;
  if (!Number.isNaN(at) && requestedAt > 0) return at >= requestedAt - 1000;
  return detail !== baseline;
}

function releaseResultLabel(rr: ReleaseResultView): string {
  switch (rr.result) {
    case "waiting":
      return releaseReasonWait(rr.reason);
    case "started":
      return "In progress";
    case "staged":
      return "Staged";
    case "applied":
      return "Applied";
    case "rolled_back":
      return "Rolled back";
    case "restarted":
      return "Restarted";
    case "discarded":
      return "Discarded";
    case "idle":
      return "Idle";
    case "status":
      return "Status";
    case "error":
      return "Error";
    case "refused":
      return rr.reason ? `Refused: ${humanizeId(rr.reason)}` : "Refused";
    case "failed_rolled_back":
      return "Failed and rolled back";
    case "rollback_failed":
      return "Rollback failed";
    case "rejected":
      return "Rejected";
    case "busy":
      return "Release lock busy";
    default:
      return humanizeId(rr.result);
  }
}

function releaseResultTone(rr: ReleaseResultView): PillTone {
  switch (rr.result) {
    case "waiting":
      return "warn";
    case "started":
      return "info";
    case "error":
    case "failed_rolled_back":
    case "rollback_failed":
    case "rejected":
      return "crit";
    case "refused":
    case "busy":
      return "warn";
    case "rolled_back":
      return "warn";
    default:
      return "ok";
  }
}

function releaseResultIsFailure(rr: ReleaseResultView): boolean {
  return ["error", "failed_rolled_back", "rollback_failed", "rejected"].includes(rr.result);
}

function releaseCommitText(ref: ReleaseRefView | null | undefined): string {
  const commit = (ref?.commit || "").trim();
  if (!commit || commit === "unknown") return "unknown commit";
  return commit.slice(0, 7);
}

function releaseRefText(ref: ReleaseRefView | null | undefined, now: number): string {
  if (!ref) return "None";
  const parts = [releaseCommitText(ref)];
  const at = Date.parse(ref.staged_at || "");
  if (!Number.isNaN(at)) parts.push(fmtAgo(at, now));
  return parts.join(" · ");
}

function ReleaseResultFacts({ rr, now }: { rr: ReleaseResultView; now: number }) {
  return (
    <div class="facts">
      <div class="fact">
        <span>Release result</span>
        <b>
          <Pill tone={releaseResultTone(rr)} tiny dot>
            {releaseResultLabel(rr)}
          </Pill>
        </b>
      </div>
      {rr.waiting && (
        <div class="fact">
          <span>Waiting release</span>
          <b title={rr.waiting.id}>{releaseRefText(rr.waiting, now)}</b>
        </div>
      )}
      {rr.current && (
        <div class="fact">
          <span>Current release</span>
          <b title={rr.current.id}>{releaseRefText(rr.current, now)}</b>
        </div>
      )}
      {rr.previous && (
        <div class="fact">
          <span>Previous release</span>
          <b title={rr.previous.id}>{releaseRefText(rr.previous, now)}</b>
        </div>
      )}
      {rr.message && (
        <div class="fact">
          <span>Message</span>
          <b>{rr.message}</b>
        </div>
      )}
    </div>
  );
}

function jobSummary(job: OpsJob, now: number): string {
  const r = asRecord(job.result);
  if (r.ok === false) {
    const bits: string[] = [];
    if (r.error) bits.push(String(r.error));
    if (r.message) bits.push(String(r.message));
    if (Array.isArray(r.blockers) && r.blockers.length > 0) bits.push(`blockers: ${r.blockers.join(", ")}`);
    return bits.length > 0 ? bits.join(" — ") : job.error || "Failed";
  }
  if (job.error) return job.error;
  const rr = parseReleaseResult(job);
  if (rr) {
    const parts = [releaseResultLabel(rr)];
    if (rr.waiting) parts.push(`waiting ${releaseRefText(rr.waiting, now)}`);
    if (rr.previous) parts.push(`previous ${releaseRefText(rr.previous, now)}`);
    return parts.join(" · ");
  }
  const exec = jobExec(job);
  if (r.ok === true) {
    const parts: string[] = [];
    if (typeof exec?.exit_code === "number") parts.push(`exit ${exec.exit_code}`);
    if (typeof exec?.duration_ms === "number") parts.push(`${exec.duration_ms} ms`);
    if (typeof exec?.hold === "boolean") parts.push(`hold ${exec.hold ? "on" : "off"}`);
    if (exec?.probe && typeof exec.probe === "object") {
      const p = asRecord(exec.probe);
      if (p.version) parts.push(`v${String(p.version)}`);
    }
    return parts.length > 0 ? parts.join(" · ") : "OK";
  }
  if (job.state === "succeeded") return "OK";
  if (job.state === "failed") return "Failed";
  if (job.state === "running" || job.state === "pending") return "In progress…";
  return job.state || "—";
}

function outputText(exec: OpsExecResult | null): string {
  if (!exec) return "";
  const out = typeof exec.stdout === "string" ? exec.stdout : "";
  const err = typeof exec.stderr === "string" ? exec.stderr : "";
  if (out && err) return `${out}\n--- stderr ---\n${err}`;
  return out || err;
}

// --- error mapping ------------------------------------------------------------

function opsErrorText(err: unknown): string {
  const status = errorStatus(err);
  const code = err instanceof ApiError ? err.code : "";
  const detail = err instanceof ApiError ? err.detail : "";
  if (code === "helper_unavailable" || status === 503) {
    return "Helper unavailable — operations are disabled until the helper is reachable." + (detail ? ` (${detail})` : "");
  }
  if (code === "helper_timeout" || status === 504) {
    return "The helper did not respond in time; the job was marked failed." + (detail ? ` (${detail})` : "");
  }
  if (code === "rate_limited" || status === 429) {
    return "Rate limited: too many restarts in a short time. Wait a few minutes and try again." + (detail ? ` (${detail})` : "");
  }
  if (status === 403) {
    return "You do not have permission to run operations on this game." + (detail ? ` (${detail})` : "");
  }
  if (code === "adapter_not_registered") {
    return detail || "No adapter is registered for this server.";
  }
  if (code === "adapter_untrusted") {
    return detail || "The adapter file is not trusted. Check its owner and permissions.";
  }
  if (code === "adapter_invalid") {
    return detail || "The adapter file is invalid. Check its syntax and settings.";
  }
  if (code === "not_dedicated") {
    return detail || "Operations require a dedicated server.";
  }
  if (code === "preconditions_failed") {
    return "Preconditions failed" + (detail ? `: ${detail}` : ".");
  }
  return apiErrorMessage(err);
}

function opsErrorOutcome(err: unknown): Outcome {
  const body = err instanceof ApiError ? err.body : null;
  const blockersRaw = body?.blockers;
  const blockers = Array.isArray(blockersRaw) ? blockersRaw.map((b) => String(b)) : [];
  const jobRaw = body?.job;
  const job = jobRaw && typeof jobRaw === "object" ? (jobRaw as OpsJob) : undefined;
  return {
    kind: "error",
    status: errorStatus(err),
    code: err instanceof ApiError ? err.code : "",
    message: opsErrorText(err),
    blockers,
    job,
  };
}

// --- shared bits --------------------------------------------------------------

function SummaryCell({ label, children }: { label: string; children: ComponentChildren }) {
  return (
    <div class="sumcell">
      <small>{label}</small>
      <b>{children}</b>
    </div>
  );
}

function ProbeFacts({ probe, at, now }: { probe: OpsProbe | null | undefined; at?: number; now?: number }) {
  if (!probe) return <EmptyNote>No probe result was returned.</EmptyNote>;
  const pending = pendingText(probe.pending);
  return (
    <div class="facts probe-facts">
      <div class="fact">
        <span>Unit</span>
        <b>{probe.unit || "—"}</b>
      </div>
      <div class="fact">
        <span>Version</span>
        <b>{probe.version || "—"}</b>
      </div>
      <div class="fact">
        <span>Previous version</span>
        <b>{probe.previous || "—"}</b>
      </div>
      <div class="fact">
        <span>Drained</span>
        <b>
          <Pill tone={probe.drained ? "ok" : "warn"} tiny dot>
            {probe.drained ? "Drained" : "Not drained"}
          </Pill>
        </b>
      </div>
      <div class="fact">
        <span>Pending release</span>
        <b class={pending === "None" ? "" : "warn-text"}>{pending}</b>
      </div>
      {at !== undefined && at > 0 && (
        <div class="fact">
          <span>Checked</span>
          <b title={fmtDateTime(at)}>
            {fmtDateTime(at)}
            {now !== undefined ? ` · ${fmtAgo(at, now)}` : ""}
          </b>
        </div>
      )}
      {probe.detail && (
        <div class="fact">
          <span>Detail</span>
          <b>{probe.detail}</b>
        </div>
      )}
    </div>
  );
}

function OpsOutput({ job, error }: { job: OpsJob | null; error: string }) {
  const exec = jobExec(job);
  const text = outputText(exec);
  const r = asRecord(job?.result);
  const failMsg = error || (job && job.state !== "succeeded" ? jobErrorText(job) || (r.ok === false ? "The action failed." : "") : jobErrorText(job));
  return (
    <div class="ops-output">
      {job && (
        <div class="row">
          <JobStatePill state={job.state} />
          <span class="mono dim small">{job.job_id}</span>
          {typeof exec?.exit_code === "number" && <span class="dim small">exit {exec.exit_code}</span>}
          {typeof exec?.duration_ms === "number" && <span class="dim small">{exec.duration_ms} ms</span>}
          {exec?.truncated === true && <Pill tone="warn" tiny>Output truncated</Pill>}
        </div>
      )}
      {failMsg && (
        <div class="notice crit" role="alert">
          <Icon name="alert" />
          <div class="grow">
            <div class="notice-title">The action did not complete successfully</div>
            <div class="notice-text">{failMsg}</div>
          </div>
        </div>
      )}
      {exec?.probe && <ProbeFacts probe={exec.probe} />}
      {typeof exec?.hold === "boolean" && (
        <div class="small muted">
          Hold is now <b>{exec.hold ? "on" : "off"}</b>.
        </div>
      )}
      {text ? (
        <pre class="ops-output-pre">{text}</pre>
      ) : job && !exec?.probe ? (
        <EmptyNote>No output was returned.</EmptyNote>
      ) : null}
    </div>
  );
}

function auditParams(params: Record<string, unknown> | null): string {
  if (!params) return "—";
  const parts: string[] = [];
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null || v === "" || (Array.isArray(v) && v.length === 0)) continue;
    parts.push(`${k}=${typeof v === "object" ? JSON.stringify(v) : String(v)}`);
  }
  return parts.length > 0 ? parts.join(" · ") : "—";
}

function auditResultTone(result: string): PillTone {
  if (result === "ok") return "ok";
  if (result === "denied") return "warn";
  if (result === "error") return "crit";
  return "neutral";
}

function tileState(action: string, data: OpsOverview): string {
  const p = data.last_probe;
  switch (action) {
    case "restart":
      return p
        ? `Unit ${p.unit || "unknown"} · version ${p.version || "unknown"} · ${p.drained ? "drained" : "not drained"}`
        : "No probe result yet.";
    case "rollback":
      return p ? `Current ${p.version || "unknown"} → previous ${p.previous || "unknown"}` : "No probe result yet.";
    case "apply_pending":
    case "discard_pending":
      return `Pending release: ${pendingText(p?.pending)}`;
    case "hold_set":
      if (data.hold_unknown) return "Hold state is unknown — the hold folder is not visible.";
      return data.hold === true ? "Hold is already set." : "Hold is off — automatic deploys can run.";
    case "hold_clear":
      if (data.hold_unknown) return "Hold state is unknown — the hold folder is not visible.";
      return data.hold === true ? "Hold is on — automatic deploys are paused." : "Hold is off — nothing to clear.";
    case "probe":
      return "Read-only check of unit, version, drain and pending state.";
    case "logs":
      return "Read-only; returns recent service log lines.";
    default:
      return "";
  }
}

// --- modal --------------------------------------------------------------------

type Outcome =
  | { kind: "job"; job: OpsJob; ok: boolean; message: string; blockers: string[] }
  | { kind: "error"; status: number; code: string; message: string; blockers: string[]; job?: OpsJob };

function OpsActionModal(props: {
  gameId: string;
  serverId: string;
  action: string;
  now: number;
  probeDetail: string;
  onClose: () => void;
  onDone: () => void;
}) {
  const { gameId, serverId, action } = props;
  const meta = actionMeta(action);
  const [force, setForce] = useState(false);
  const [preview, setPreview] = useState<OpsPreview | null>(null);
  const [previewLoading, setPreviewLoading] = useState(true);
  const [previewError, setPreviewError] = useState("");
  const [reason, setReason] = useState("");
  const [phrase, setPhrase] = useState("");
  const [busy, setBusy] = useState(false);
  const [outcome, setOutcome] = useState<Outcome | null>(null);
  const [refreshing, setRefreshing] = useState(false);
  const [refreshError, setRefreshError] = useState("");
  const [key] = useState(() => newIdempotencyKey());
  const [releaseFinishedDetail, setReleaseFinishedDetail] = useState("");
  const doneRef = useRef(props.onDone);
  doneRef.current = props.onDone;
  const seqRef = useRef(0);
  const releaseModalBaseline = useRef<{ jobId: string; detail: string } | null>(null);
  const supportsForce = FORCE_ACTIONS.has(action);

  const loadPreview = useCallback(
    async (forceVal: boolean) => {
      const seq = ++seqRef.current;
      setPreviewLoading(true);
      setPreviewError("");
      try {
        const p = await api.previewOps(gameId, { server_id: serverId, action, force: forceVal, reason: "" });
        if (seq === seqRef.current) setPreview(p);
      } catch (err) {
        if (seq === seqRef.current) {
          setPreview(null);
          setPreviewError(opsErrorText(err));
        }
      } finally {
        if (seq === seqRef.current) setPreviewLoading(false);
      }
    },
    [gameId, serverId, action],
  );

  useEffect(() => {
    if (!outcome) void loadPreview(force);
  }, [force, loadPreview, outcome]);

  // Escape closes the modal unless a request is in flight.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !busy) props.onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [busy]);

  // Poll a job that is still pending or running.
  useEffect(() => {
    if (!outcome || outcome.kind !== "job") return;
    if (outcome.job.state !== "pending" && outcome.job.state !== "running") return;
    const jobId = outcome.job.job_id;
    let cancelled = false;
    let attempts = 0;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const poll = async () => {
      if (cancelled) return;
      attempts += 1;
      try {
        const job = await api.getOpsJob(gameId, jobId);
        if (cancelled) return;
        setOutcome((prev) =>
          prev && prev.kind === "job" && prev.job.job_id === jobId ? { ...prev, job, ok: job.state === "succeeded" } : prev,
        );
        doneRef.current();
        if (job.state !== "pending" && job.state !== "running") return;
      } catch {
        // keep polling until the attempt budget is used up
      }
      if (!cancelled && attempts < 20) timer = setTimeout(poll, 1000);
    };
    timer = setTimeout(poll, 600);
    return () => {
      cancelled = true;
      if (timer) clearTimeout(timer);
    };
  }, [gameId, outcome?.kind === "job" ? outcome.job.job_id : "", outcome?.kind === "job" ? outcome.job.state : ""]);

  const releaseResult = outcome?.kind === "job" ? parseReleaseResult(outcome.job) : null;

  // When release trigger reports "started", poll the Operations overview until
  // the release probe's detail reports the final result. Stops on unmount.
  useEffect(() => {
    if (!releaseResult || releaseResult.result !== "started" || outcome?.kind !== "job" || releaseFinishedDetail) return;
    const jobId = outcome.job.job_id;
    if (!releaseModalBaseline.current || releaseModalBaseline.current.jobId !== jobId) {
      releaseModalBaseline.current = { jobId, detail: props.probeDetail };
    }
    const baseline = releaseModalBaseline.current.detail;
    const startedAt = outcome.job.requested_at;
    let cancelled = false;
    let attempts = 0;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const poll = async () => {
      if (cancelled) return;
      attempts += 1;
      try {
        const fresh = await api.getOps(gameId, serverId);
        if (cancelled) return;
        const detail = fresh.last_probe?.detail || "";
        if (releaseDetailFinished(detail, baseline, startedAt)) {
          setReleaseFinishedDetail(detail);
          doneRef.current();
          return;
        }
      } catch {
        // keep polling within the attempt budget
      }
      if (!cancelled && attempts < 150) timer = setTimeout(poll, 2000);
    };
    timer = setTimeout(poll, 2000);
    return () => {
      cancelled = true;
      if (timer) clearTimeout(timer);
    };
  }, [gameId, serverId, releaseResult?.result, outcome?.kind === "job" ? outcome.job.job_id : "", releaseFinishedDetail]);

  const reasonTrim = reason.trim();
  const reasonLen = Array.from(reasonTrim).length;
  const reasonError = reasonTrim === "" ? "A reason is required for this action." : reasonLen > 200 ? "Reason must be at most 200 characters." : "";
  const needsPhrase = preview?.requires_confirmation === "typed" && !!preview.confirm_phrase;
  const phraseValid = !needsPhrase || phrase === preview?.confirm_phrase;
  const canConfirm = !!preview && preview.allowed && !previewLoading && reasonError === "" && phraseValid && !busy && !outcome;

  const refreshJob = async (jobId: string) => {
    setRefreshing(true);
    setRefreshError("");
    try {
      const job = await api.getOpsJob(gameId, jobId);
      setOutcome((prev) =>
        prev && prev.kind === "job" && prev.job.job_id === jobId ? { ...prev, job, ok: job.state === "succeeded" } : prev,
      );
      doneRef.current();
    } catch (err) {
      if (errorStatus(err) !== 401) setRefreshError(opsErrorText(err));
    } finally {
      setRefreshing(false);
    }
  };

  const confirm = async () => {
    if (!canConfirm || !preview) return;
    setBusy(true);
    setReleaseFinishedDetail("");
    try {
      const res: OpsRunResponse = await api.runOps(gameId, {
        server_id: serverId,
        action,
        force,
        reason: reasonTrim,
        confirm_phrase: needsPhrase ? phrase : "",
        idempotency_key: key,
      });
      if (res.job) {
        setOutcome({
          kind: "job",
          job: res.job,
          ok: res.ok === true && res.job.state === "succeeded",
          message: res.message || res.error || "",
          blockers: res.blockers || [],
        });
      } else {
        setOutcome({
          kind: "error",
          status: 0,
          code: res.error || "",
          message: res.message || "The action did not return a job.",
          blockers: res.blockers || [],
        });
      }
    } catch (err) {
      if (errorStatus(err) === 401) return;
      setOutcome(opsErrorOutcome(err));
    } finally {
      setBusy(false);
      doneRef.current();
    }
  };

  const title = meta.question;
  const iconTone = meta.tone ? ` ${meta.tone}` : "";

  // --- result view ---
  if (outcome) {
    let resultBody: ComponentChildren;
    if (outcome.kind === "job") {
      const job = outcome.job;
      const exec = jobExec(job);
      const r = asRecord(job.result);
      const rr = parseReleaseResult(job);
      const releaseWaiting = rr?.result === "waiting";
      const releaseStarted = rr?.result === "started";
      const failed = job.state !== "succeeded" && !releaseWaiting && !releaseStarted;
      const text = outputText(exec);
      const unconfirmed = job.state === "pending" || job.state === "running";
      const failMsg =
        jobErrorText(job) ||
        (r.ok === false && outcome.message ? outcome.message : "") ||
        (outcome.blockers.length > 0 ? `Blockers: ${outcome.blockers.map(blockerText).join(" ")}` : "");
      resultBody = (
        <div class="cmd-result-panel" role="status">
          <div class="row">
            {rr ? (
              <Pill tone={releaseResultTone(rr)} tiny dot>
                {releaseResultLabel(rr)}
              </Pill>
            ) : (
              <JobStatePill state={job.state} />
            )}
            <span class="mono dim small">{job.job_id}</span>
            {outcome.ok && !rr && <span class="action-ok">The helper reported success.</span>}
            {rr && !releaseWaiting && !releaseStarted && !releaseResultIsFailure(rr) && (
              <span class="action-ok">The release command finished.</span>
            )}
          </div>
          {unconfirmed ? (
            <div class="notice info">
              <Icon name="clock" />
              <div class="grow">
                <div class="notice-title">The job is still running…</div>
                <div class="notice-text">This panel updates automatically when the job finishes.</div>
              </div>
            </div>
          ) : releaseWaiting && rr ? (
            <div class="notice warn">
              <Icon name="clock" />
              <div class="grow">
                <div class="notice-title">{releaseResultLabel(rr)}</div>
                <div class="notice-text">
                  {rr.message || "The release is staged and waits until the game drains or the hold is cleared."}
                </div>
              </div>
            </div>
          ) : releaseStarted && rr ? (
            <div class="notice info">
              <Icon name={releaseFinishedDetail ? "info" : "clock"} />
              <div class="grow">
                <div class="notice-title">{releaseFinishedDetail ? "Release finished" : "Release in progress"}</div>
                <div class="notice-text">
                  {releaseFinishedDetail ||
                    "The release command is still running. Refreshing until the probe detail reports the result."}
                </div>
              </div>
            </div>
          ) : rr && releaseResultIsFailure(rr) ? (
            <div class="notice crit" role="alert">
              <Icon name="alert" />
              <div class="grow">
                <div class="notice-title">{releaseResultLabel(rr)}</div>
                <div class="notice-text">{rr.message || failMsg || "The release command failed."}</div>
              </div>
            </div>
          ) : rr?.result === "rolled_back" ? (
            <div class="notice warn">
              <Icon name="alert" />
              <div class="grow">
                <div class="notice-title">{releaseResultLabel(rr)}</div>
                <div class="notice-text">{rr.message || "The previous release was restored."}</div>
              </div>
            </div>
          ) : failed ? (
            <div class="notice crit" role="alert">
              <Icon name="alert" />
              <div class="grow">
                <div class="notice-title">The action failed</div>
                <div class="notice-text">{failMsg || "The helper did not complete the action successfully."}</div>
              </div>
            </div>
          ) : null}
          <div class="facts">
            <div class="fact">
              <span>Action</span>
              <b>
                {meta.title}
                {job.force ? " · force" : ""}
              </b>
            </div>
            <div class="fact">
              <span>State</span>
              <b>{humanizeId(job.state || "unknown")}</b>
            </div>
            <div class="fact">
              <span>Requested by</span>
              <b>{job.requested_by || "—"}</b>
            </div>
            <div class="fact">
              <span>Requested</span>
              <b>{fmtDateTime(job.requested_at)}</b>
            </div>
            {job.completed_at ? (
              <div class="fact">
                <span>Completed</span>
                <b>
                  {fmtDateTime(job.completed_at)}
                  {job.completed_at >= job.requested_at ? ` · ${fmtDuration(job.completed_at - job.requested_at)}` : ""}
                </b>
              </div>
            ) : null}
            {job.reason && (
              <div class="fact">
                <span>Reason</span>
                <b>{job.reason}</b>
              </div>
            )}
            {typeof exec?.exit_code === "number" && (
              <div class="fact">
                <span>Exit code</span>
                <b class="mono fact-val">{exec.exit_code}</b>
              </div>
            )}
            {typeof exec?.duration_ms === "number" && (
              <div class="fact">
                <span>Helper duration</span>
                <b>{exec.duration_ms} ms</b>
              </div>
            )}
            {typeof exec?.hold === "boolean" && (
              <div class="fact">
                <span>Hold</span>
                <b>{exec.hold ? "On" : "Off"}</b>
              </div>
            )}
          </div>
          {exec?.probe && (
            <div>
              <div class="subh">Probe result</div>
              <ProbeFacts probe={exec.probe} />
            </div>
          )}
          {rr && (
            <div>
              <div class="subh">Release result</div>
              <ReleaseResultFacts rr={rr} now={props.now} />
            </div>
          )}
          {exec?.truncated === true && <Pill tone="warn" tiny>Output truncated</Pill>}
          {!rr && text ? (
            <pre class="ops-output-pre">{text}</pre>
          ) : !rr && !exec?.probe && !unconfirmed ? (
            <EmptyNote>No output was returned.</EmptyNote>
          ) : null}
          {refreshError && (
            <div class="notice crit" role="alert">
              <Icon name="alert" />
              <div class="grow">{refreshError}</div>
            </div>
          )}
        </div>
      );
    } else {
      const job = outcome.job;
      resultBody = (
        <div class="cmd-result-panel" role="alert">
          <div class="notice crit">
            <Icon name="alert" />
            <div class="grow">
              <div class="notice-title">
                {outcome.code === "preconditions_failed"
                  ? "Preconditions failed — the action was not run"
                  : outcome.code === "rate_limited"
                    ? "Rate limited"
                    : outcome.code === "helper_timeout"
                      ? "Helper timed out"
                      : outcome.status === 403
                        ? "Not allowed"
                        : "The action could not be started"}
                {outcome.status > 0 ? ` (HTTP ${outcome.status})` : ""}
                {outcome.code ? ` · ${outcome.code}` : ""}
              </div>
              <div class="notice-text">{outcome.message}</div>
            </div>
          </div>
          {outcome.blockers.length > 0 && (
            <div>
              <div class="subh">Blockers</div>
              <ul class="ops-blockers">
                {outcome.blockers.map((b) => (
                  <li key={b}>
                    <Icon name="alert" />
                    <span>
                      <b>{blockerText(b)}</b> <span class="mono dim small">{b}</span>
                    </span>
                  </li>
                ))}
              </ul>
            </div>
          )}
          {job && (
            <div class="facts">
              <div class="fact">
                <span>Job</span>
                <b class="mono fact-val">{job.job_id}</b>
              </div>
              <div class="fact">
                <span>State</span>
                <b>
                  <JobStatePill state={job.state} />
                </b>
              </div>
              {jobErrorText(job) && (
                <div class="fact">
                  <span>Result</span>
                  <b>{jobErrorText(job)}</b>
                </div>
              )}
              {job.reason && (
                <div class="fact">
                  <span>Reason</span>
                  <b>{job.reason}</b>
                </div>
              )}
            </div>
          )}
          {outcome.code === "helper_unavailable" && (
            <div class="hint">The failed job and recent jobs remain listed on the Operations screen.</div>
          )}
        </div>
      );
    }
    const job = outcome.job;
    const running = !!job && (job.state === "pending" || job.state === "running");
    return (
      <div
        class="overlay"
        onClick={(e) => {
          if (e.target === e.currentTarget && !busy) props.onClose();
        }}
      >
        <div class="modal" role="dialog" aria-modal="true" aria-label={title}>
          <div class="modal-h">
            <div class={`modal-ic${iconTone}`}>
              <Icon name={meta.icon} />
            </div>
            <div class="modal-head grow">
              <div class="modal-title">{meta.title}</div>
              <div class="modal-sub">
                Server {serverId} · {job ? job.job_id : "not started"}
              </div>
            </div>
          </div>
          {resultBody}
          <div class="modal-actions">
            {job && running && (
              <Button icon="refresh" loading={refreshing} onClick={() => void refreshJob(job.job_id)}>
                Refresh job
              </Button>
            )}
            <Button variant="primary" onClick={props.onClose}>
              Close
            </Button>
          </div>
        </div>
      </div>
    );
  }

  // --- preview view ---
  let previewBody: ComponentChildren;
  if (previewError && !preview) {
    previewBody = (
      <div class="notice crit" role="alert">
        <Icon name="alert" />
        <div class="grow">
          <div class="notice-title">Impact preview unavailable</div>
          <div class="notice-text">{previewError}</div>
        </div>
      </div>
    );
  } else if (!preview) {
    previewBody = <Loading label="Checking preconditions…" />;
  } else {
    const will = preview.will;
    const timeoutSec = will.timeout_ms > 0 ? Math.round(will.timeout_ms / 1000) : 0;
    previewBody = (
      <>
        <div class="modal-body">
          <ul class="impact">
            <li>
              <Icon name="info" />
              <span>{meta.desc}</span>
            </li>
            {will.needs_hold && (
              <li>
                <Icon name="lock" />
                <span>
                  Requires a <b>maintenance hold</b> to be set.
                </span>
              </li>
            )}
            {will.needs_drained && (
              <li class={will.force ? "" : "warn"}>
                <Icon name="info" />
                <span>
                  Requires the server to be <b>drained</b> (no active sessions)
                  {will.force ? " — bypassed because Force is on." : "."}
                </span>
              </li>
            )}
            {will.requires_no_pending && (
              <li>
                <Icon name="layers" />
                <span>
                  Requires <b>no pending release</b> content.
                </span>
              </li>
            )}
            {will.requires_probe && action !== "probe" && (
              <li>
                <Icon name="activity" />
                <span>Checks the server state with a probe first.</span>
              </li>
            )}
            {timeoutSec > 0 && (
              <li>
                <Icon name="clock" />
                <span>Times out after {timeoutSec} s.</span>
              </li>
            )}
            {will.mutating && (
              <li class="warn">
                <Icon name="info" />
                <span>This changes the running server or release files.</span>
              </li>
            )}
          </ul>

          {force && preview.allowed && (
            <div class="notice crit" role="alert">
              <Icon name="alert" />
              <div class="grow">
                <div class="notice-title">Force is enabled</div>
                <div class="notice-text">
                  Drain and pending-release safety checks are bypassed. Running sessions may be interrupted and a
                  deployment may be lost.
                </div>
              </div>
            </div>
          )}

          <div>
            <div class="subh">Preconditions</div>
            {previewLoading ? (
              <div class="dim small">Updating preview…</div>
            ) : preview.allowed ? (
              <div class="row">
                <Pill tone="ok" tiny dot>
                  Allowed
                </Pill>
                <span class="small muted">All preconditions are met.</span>
              </div>
            ) : (
              <ul class="ops-blockers">
                {preview.blockers.map((b) => (
                  <li key={b}>
                    <Icon name="alert" />
                    <span>
                      <b>{blockerText(b)}</b> <span class="mono dim small">{b}</span>
                    </span>
                  </li>
                ))}
              </ul>
            )}
          </div>

          <div>
            <div class="subh">Server state at preview</div>
            <ProbeFacts probe={preview.probe} />
          </div>

          {supportsForce && (
            <label class="check ops-force">
              <input
                type="checkbox"
                checked={force}
                disabled={busy}
                onChange={(e) => {
                  const checked = e.currentTarget.checked;
                  setForce(checked);
                }}
              />
              <span>
                <b>Force</b> — run even when the server is not drained or a release is pending. Only works if the
                adapter allows force, and is recorded in the audit log.
              </span>
            </label>
          )}

          <label class="field" for="ops-reason">
            <span>Reason (required) — goes to the audit log</span>
            <textarea
              id="ops-reason"
              class="inp"
              rows={2}
              maxLength={200}
              placeholder={`Why are you running ${meta.title.toLowerCase()}?`}
              value={reason}
              disabled={busy}
              onInput={(e) => setReason(e.currentTarget.value)}
            />
            {reasonError ? (
              <small class={reason.length > 0 ? "cmd-field-error" : "dim"}>{reasonError}</small>
            ) : (
              <small class="dim">Required · at most 200 characters</small>
            )}
          </label>

          {needsPhrase && (
            <label class="field" for="ops-phrase">
              <span>
                Type <span class="mono ops-phrase">{preview.confirm_phrase}</span> to confirm
              </span>
              <input
                id="ops-phrase"
                type="text"
                value={phrase}
                disabled={busy}
                autoComplete="off"
                spellcheck={false}
                placeholder="Type the phrase here"
                onInput={(e) => setPhrase(e.currentTarget.value)}
              />
              {phrase.length > 0 && !phraseValid ? (
                <small class="cmd-field-error" role="alert">
                  Enter exactly {preview.confirm_phrase} (exactly as shown).
                </small>
              ) : (
                <small class="dim">Type the phrase exactly as shown.</small>
              )}
            </label>
          )}

          <div class="hint">
            Every action is recorded in the audit log with your name, the reason and the outcome.
          </div>
        </div>

        <div class="modal-actions">
          <Button variant="ghost" disabled={busy} onClick={props.onClose}>
            Cancel
          </Button>
          <Button
            variant={meta.variant}
            loading={busy}
            disabled={!canConfirm}
            title={
              !preview.allowed
                ? "Resolve the blockers before confirming."
                : reasonError
                  ? reasonError
                  : !phraseValid
                    ? "Type the confirmation phrase exactly."
                    : undefined
            }
            onClick={() => void confirm()}
          >
            {busy ? "Running…" : meta.button}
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
          <div class={`modal-ic${iconTone}`}>
            <Icon name={meta.icon} />
          </div>
          <div class="modal-head grow">
            <div class="modal-title">{title}</div>
            <div class="modal-sub">
              Server {serverId} · preview before running
            </div>
          </div>
        </div>
        {previewBody}
        {(previewError && !preview) && (
          <div class="modal-actions">
            <Button variant="ghost" onClick={props.onClose}>
              Cancel
            </Button>
            <Button icon="refresh" onClick={() => void loadPreview(force)}>
              Retry preview
            </Button>
          </div>
        )}
      </div>
    </div>
  );
}

// --- screen -------------------------------------------------------------------

export interface OperationsScreenProps {
  game: NavGame;
  server: string;
  tick: number;
  now: number;
}

export function OperationsScreen({ game, server, tick, now }: OperationsScreenProps) {
  const gameId = game.game_id;
  const [sel, setSel] = useState(server);
  useEffect(() => {
    setSel(server);
  }, [server]);

  const ops = useLoad(() => api.getOps(gameId, sel), [gameId, sel, tick]);
  const audit = useLoad(() => api.getAudit(gameId, 100), [gameId, tick]);

  const [modalAction, setModalAction] = useState<string | null>(null);
  const [releaseWatchDone, setReleaseWatchDone] = useState("");
  const releaseWatchBaseline = useRef<string | null>(null);
  const releaseWatchSeen = useRef("");
  const [output, setOutput] = useState<{ action: string; job: OpsJob | null; error: string } | null>(null);
  const [busyDirect, setBusyDirect] = useState<string | null>(null);

  const refresh = () => {
    ops.reload();
    audit.reload();
  };

  const data = ops.data;
  const eff = data?.server_id || sel;
  const navSrv = eff ? game.servers.find((s) => s.server_id === eff) : undefined;

  // Server selector options: dedicated servers plus the effective/selected one.
  const optionIds: string[] = [];
  for (const s of game.servers) {
    if (s.kind === "dedicated" && !optionIds.includes(s.server_id)) optionIds.push(s.server_id);
  }
  if (data?.server_id && !optionIds.includes(data.server_id)) optionIds.push(data.server_id);
  if (sel && !optionIds.includes(sel)) optionIds.push(sel);
  const selectedValue = sel || data?.server_id || optionIds[0] || "";

  const runDirect = async (action: "logs" | "probe") => {
    const serverId = data?.server_id || sel;
    if (!serverId) return;
    setBusyDirect(action);
    setOutput(null);
    try {
      const res = await api.runOps(gameId, { server_id: serverId, action });
      if (res.job) {
        const failedMsg = res.ok === false ? [res.error, res.message].filter(Boolean).join(" — ") : "";
        setOutput({ action, job: res.job, error: failedMsg });
      } else {
        setOutput({ action, job: null, error: res.message || res.error || "The action did not return a job." });
      }
    } catch (err) {
      if (errorStatus(err) === 401) return;
      const info = opsErrorOutcome(err);
      setOutput({ action, job: info.kind === "error" ? info.job || null : null, error: info.message });
    } finally {
      setBusyDirect(null);
      ops.reload();
      audit.reload();
    }
  };

  const dedicated = game.servers.filter((s) => s.kind === "dedicated");
  const probe = data?.last_probe || null;
  const helperOk = data?.helper_available === true;

  const actionKeys: string[] = [];
  if (data) {
    const cap = data.capabilities;
    if (cap.restart) actionKeys.push("restart");
    if (cap.apply_pending) actionKeys.push("apply_pending");
    if (cap.rollback) actionKeys.push("rollback");
    if (cap.discard_pending) actionKeys.push("discard_pending");
    if (cap.probe) actionKeys.push("probe");
    if (cap.logs) actionKeys.push("logs");
    if (cap.hold) actionKeys.push(data.hold === true ? "hold_clear" : "hold_set");
  }

  const jobs = data?.recent_jobs || [];
  const auditEntries: AuditEntry[] = (audit.data?.entries || [])
    .filter((e) => e.action.startsWith("ops.") && (!eff || !e.server_id || e.server_id === eff))
    .slice(0, 30);

  const startedReleaseJob = jobs.find((job) => parseReleaseResult(job)?.result === "started");
  const startedReleaseKey = startedReleaseJob?.job_id || "";
  const probeDetailNow = data?.last_probe?.detail || "";

  // Refresh until the release probe detail reports the end of a "started"
  // release command, unless the modal is already doing that polling.
  useEffect(() => {
    if (!startedReleaseKey || modalAction || releaseWatchDone === startedReleaseKey) {
      if (!startedReleaseKey) {
        releaseWatchSeen.current = "";
        releaseWatchBaseline.current = null;
      }
      return;
    }
    if (releaseWatchSeen.current !== startedReleaseKey) {
      releaseWatchSeen.current = startedReleaseKey;
      releaseWatchBaseline.current = probeDetailNow;
    }
    const requested = startedReleaseJob?.requested_at || 0;
    const ended = releaseDetailFinished(probeDetailNow, releaseWatchBaseline.current ?? "", requested);
    if (ended) {
      setReleaseWatchDone(startedReleaseKey);
      audit.reload();
      return;
    }
    const interval = setInterval(() => ops.reload(), 2000);
    const timeout = setTimeout(() => setReleaseWatchDone(startedReleaseKey), 5 * 60 * 1000);
    return () => {
      clearInterval(interval);
      clearTimeout(timeout);
    };
  }, [startedReleaseKey, modalAction, releaseWatchDone, probeDetailNow, startedReleaseJob?.requested_at]);

  return (
    <>
      <div class="view">
        <Card
          title="Server control"
          sub={eff ? `Operations for ${eff}` : "Choose a dedicated server"}
          actions={
            <div class="row">
              <label class="inline-select ops-server-pick">
                <span class="filter-label">Server</span>
                <select
                  aria-label="Operations server"
                  value={selectedValue}
                  onChange={(e) => {
                    const v = e.currentTarget.value;
                    setModalAction(null);
                    setOutput(null);
                    setSel(v);
                  }}
                >
                  {optionIds.map((id) => (
                    <option key={id} value={id}>
                      {id}
                    </option>
                  ))}
                </select>
              </label>
              <Button size="sm" icon="refresh" loading={ops.loading && !!data} onClick={refresh}>
                Refresh
              </Button>
            </div>
          }
        >
          {!data ? (
            ops.error ? (
              <div class="stack">
                <ErrorNotice message={opsErrorText(ops.error)} onRetry={ops.reload} />
                {dedicated.length > 1 && (
                  <EmptyNote>
                    Server: {selectedValue || "—"}. Pick a dedicated server above, or choose one in the sidebar.
                  </EmptyNote>
                )}
              </div>
            ) : (
              <Loading label="Loading operations state…" />
            )
          ) : (
            <>
              {!helperOk && (
                <div class="notice crit ops-helper-banner" role="alert">
                  <Icon name="alert" />
                  <div class="grow">
                    <div class="notice-title">Helper unavailable — operations disabled</div>
                    <div class="notice-text">
                      The helper cannot be reached, so previews and actions cannot run. Capabilities, the last probe
                      and recent jobs are still shown.
                    </div>
                  </div>
                </div>
              )}
              {ops.error && (
                <div class="ops-inline-notice">
                  <ErrorNotice title="Refresh failed" message={opsErrorText(ops.error)} onRetry={ops.reload} />
                </div>
              )}

              <div class="ops-top">
                <SummaryCell label="Server">
                  {eff || "—"} {navSrv && <HealthPill health={navSrv.health} tiny />}
                </SummaryCell>
                <SummaryCell label="Helper">
                  <Pill tone={helperOk ? "ok" : "crit"} tiny dot>
                    {helperOk ? "Available" : "Unavailable"}
                  </Pill>
                </SummaryCell>
                <SummaryCell label="Hold">
                  {holdNode(data.hold, data.hold_unknown === true, data.hold_error || "")}
                </SummaryCell>
                <SummaryCell label="Unit">{probe?.unit || "—"}</SummaryCell>
                <SummaryCell label="Release">{probe?.version || "—"}</SummaryCell>
                <SummaryCell label="Drained">
                  {probe ? (
                    <Pill tone={probe.drained ? "ok" : "warn"} tiny dot>
                      {probe.drained ? "Drained" : "Not drained"}
                    </Pill>
                  ) : (
                    "—"
                  )}
                </SummaryCell>
              </div>

              <div class="ops-caps">
                <span class="filter-label">Capabilities</span>
                <div class="cap-list">
                  {CAP_LABELS.map(({ key, label }) => {
                    const on = data.capabilities[key] === true;
                    return (
                      <Pill
                        key={key}
                        tone={on ? "ok" : "neutral"}
                        tiny
                        dot
                        title={on ? `${label} is configured by the adapter` : `${label} is not configured by the adapter`}
                      >
                        {label}
                      </Pill>
                    );
                  })}
                </div>
              </div>

              <div class="subh ops-actions-h">Actions</div>
              {actionKeys.length === 0 ? (
                <EmptyNote>This adapter does not configure any actions.</EmptyNote>
              ) : (
                <div class="op-grid">
                  {actionKeys.map((key) => {
                    const meta = actionMeta(key);
                    const direct = key === "probe" || key === "logs";
                    const disabled = !helperOk || busyDirect !== null;
                    return (
                      <div class="op" key={key}>
                        <div class={`op-ic${meta.tone ? ` ${meta.tone}` : ""}`}>
                          <Icon name={meta.icon} />
                        </div>
                        <div class="op-body">
                          <div class="op-title">
                            {meta.title}
                            {key === "hold_set" && data.hold === true && (
                              <Pill tone="warn" tiny>
                                On
                              </Pill>
                            )}
                          </div>
                          <div class="op-desc">{meta.desc}</div>
                          <div class="op-state">{tileState(key, data)}</div>
                          <div class="op-actions">
                            <Button
                              size="sm"
                              variant={meta.variant}
                              icon={meta.icon}
                              loading={busyDirect === key}
                              disabled={disabled}
                              title={!helperOk ? "Helper unavailable — operations disabled" : undefined}
                              onClick={() => {
                                if (direct) void runDirect(key as "logs" | "probe");
                                else setModalAction(key);
                              }}
                            >
                              {meta.button}
                            </Button>
                          </div>
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}
            </>
          )}
        </Card>

        {output && (
          <Card
            title={output.action === "probe" ? "Probe output" : "Logs output"}
            sub={eff ? `Server ${eff}` : undefined}
            actions={
              <Button size="sm" variant="ghost" icon="x" onClick={() => setOutput(null)}>
                Dismiss
              </Button>
            }
          >
            <OpsOutput job={output.job} error={output.error} />
          </Card>
        )}

        {data && (
          <Card
            title="Last probe"
            sub={
              probe
                ? probe.at
                  ? `Checked ${fmtAgo(probe.at, now)} · updated by refresh and by actions`
                  : "Cached probe summary"
                : "No probe result cached yet"
            }
            actions={
              probe?.at ? (
                <span class="dim small" title={fmtDateTime(probe.at)}>
                  {fmtDateTime(probe.at)}
                </span>
              ) : undefined
            }
          >
            {probe ? (
              <ProbeFacts probe={probe} at={probe.at} now={now} />
            ) : (
              <EmptyNote>
                {data.capabilities.probe
                  ? "No probe result yet. Run Probe to check the server's unit, version, drain and pending state."
                  : "This adapter does not configure a probe."}
              </EmptyNote>
            )}
          </Card>
        )}

        {data && (
          <Card
            title={
              <>
                Recent jobs <span class="counter">{jobs.length}</span>
              </>
            }
            sub={`Newest first for ${eff || "this server"}`}
            flush
          >
            {jobs.length === 0 ? (
              <div class="card-section">
                <EmptyNote>No operations have been run on this server yet.</EmptyNote>
              </div>
            ) : (
              <Table
                caption="Recent operations jobs"
                columns={[
                  { label: "Action" },
                  { label: "State" },
                  { label: "Requested by" },
                  { label: "Time" },
                  { label: "Result / error" },
                ]}
              >
                {jobs.map((job) => (
                  <tr key={job.job_id}>
                    <td>
                      <b>{actionMeta(job.action).title}</b>{" "}
                      {job.force && (
                        <Pill tone="warn" tiny>
                          Force
                        </Pill>
                      )}
                      <small class="dim cmd-sub mono">
                        {job.job_id}
                        {job.reason ? ` · ${job.reason}` : ""}
                      </small>
                    </td>
                    <td>
                      <JobStatePill state={job.state} />
                    </td>
                    <td class="who">{job.requested_by || "—"}</td>
                    <td class="when" title={fmtDateTime(job.requested_at)}>
                      {fmtAgo(job.requested_at, now)}
                      <small>{fmtDateTime(job.requested_at)}</small>
                    </td>
                    <td class="wrap">
                      {(() => {
                        const rr = parseReleaseResult(job);
                        const failedJob = job.state === "failed" && rr?.result !== "waiting" && rr?.result !== "started";
                        return (
                          <>
                            <span class={failedJob ? "crit-text" : rr?.result === "waiting" || rr?.result === "started" ? "warn-text" : ""}>
                              {jobSummary(job, now)}
                            </span>
                            {job.result &&
                              (rr ? (
                                <details class="sample-details">
                                  <summary>Release details</summary>
                                  <ReleaseResultFacts rr={rr} now={now} />
                                </details>
                              ) : (
                                <details class="sample-details">
                                  <summary>Details</summary>
                                  <pre class="json">{JSON.stringify(job, null, 2)}</pre>
                                </details>
                              ))}
                          </>
                        );
                      })()}
                    </td>
                  </tr>
                ))}
              </Table>
            )}
          </Card>
        )}

        <Card
          title={
            <>
              Audit log <span class="counter">{auditEntries.length}</span>
            </>
          }
          sub="Operations actions recorded for this game, newest first."
          flush
        >
          {audit.error && !audit.data ? (
            <div class="card-section">
              <ErrorNotice message={apiErrorMessage(audit.error)} onRetry={audit.reload} />
            </div>
          ) : !audit.data ? (
            <Loading label="Loading audit log…" />
          ) : auditEntries.length === 0 ? (
            <div class="card-section">
              <EmptyNote>No operations actions have been recorded yet.</EmptyNote>
            </div>
          ) : (
            <>
              {audit.error && (
                <div class="card-inline-notice">
                  <ErrorNotice title="Refresh failed" message={apiErrorMessage(audit.error)} onRetry={audit.reload} />
                </div>
              )}
              <Table
                caption="Operations audit log"
                columns={[
                  { label: "When" },
                  { label: "Who" },
                  { label: "Action" },
                  { label: "Target" },
                  { label: "Details" },
                  { label: "Result" },
                ]}
              >
                {auditEntries.map((e) => (
                  <tr key={e.id}>
                    <td class="when" title={fmtDateTime(e.at)}>
                      {fmtAgo(e.at, now)}
                      <small>{fmtDateTime(e.at)}</small>
                    </td>
                    <td class="who">{e.actor || "—"}</td>
                    <td>
                      <span class="act-chip">{e.action}</span>
                    </td>
                    <td class="mono wrap-id">{e.target || "—"}</td>
                    <td class="wrap muted small">{auditParams(e.params)}</td>
                    <td>
                      <Pill tone={auditResultTone(e.result)} tiny>
                        {e.result || "—"}
                      </Pill>
                    </td>
                  </tr>
                ))}
              </Table>
            </>
          )}
        </Card>
      </div>

      {modalAction && data && (
        <OpsActionModal
          gameId={gameId}
          serverId={data.server_id || sel}
          action={modalAction}
          now={now}
          probeDetail={data.last_probe?.detail || ""}
          onClose={() => setModalAction(null)}
          onDone={() => {
            ops.reload();
            audit.reload();
          }}
        />
      )}
    </>
  );
}
