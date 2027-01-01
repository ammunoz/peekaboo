// HTTP client for the Peekaboo admin API (/api/v1). See docs/reference/api-http.md.

export type Health =
  | "starting"
  | "ok"
  | "degraded"
  | "unresponsive"
  | "link_down"
  | "down"
  | "unknown";

export interface Grant {
  game_id: string;
  role: string;
}

export interface Me {
  login: string;
  grants: Grant[];
  csrf: string;
}

export interface NavServer {
  server_id: string;
  kind: string;
  health: Health;
  app_version: string;
}

export interface NavGame {
  game_id: string;
  display_name: string;
  servers: NavServer[];
  capabilities: string[];
  screens: string[];
  badges?: Record<string, number>;
}

export interface Nav {
  games: NavGame[];
}

export interface Point {
  ts: number;
  value: number;
}

export interface Series {
  range: string;
  bucket_ms: number;
  points: Point[];
}

export interface Release {
  manifest_hash: string;
  app_version: string;
  build_id: string;
  run_id: string;
  server_id: string;
  started_at: number;
}

export interface OverviewServer {
  server_id: string;
  kind: string;
  health: Health;
  connected: boolean;
  app_version: string;
  build_id: string;
  addon_version: string;
  addon_commit: string;
  manifest_hash: string;
  drift: boolean;
  run_id: string;
  last_seen_at: number;
  last_heartbeat: number;
  gauges: Record<string, number> | null;
}

export interface Host {
  ok: boolean;
  load1: number;
  load5: number;
  load15: number;
  mem_total_bytes: number;
  mem_available_bytes: number;
  mem_used_bytes: number;
  disk_total_bytes: number;
  disk_free_bytes: number;
}

export interface UpdateHostTools {
  version: string;
  commit: string;
  matches: boolean | null;
}

export interface BackupHookStatus {
  status: "missing" | "ok" | "invalid" | string;
  result?: string;
  archive?: string;
  last_success_at?: string;
  finished_at?: string;
  message?: string;
  stale?: boolean;
  error?: string;
}

export interface UpdateStatusResponse {
  status: "missing" | "ok" | "invalid" | string;
  result?: string;
  digest?: string;
  previous_digest?: string;
  finished_at?: string;
  tailscale?: string;
  host_tools?: UpdateHostTools | null;
  backup_hook?: BackupHookStatus;
  error?: string;
}

export interface OverviewCounts {
  runs_24h: number;
  errors_24h: number;
  open_errors: number;
}

export interface Overview {
  game_id: string;
  display_name: string;
  source: string;
  manifest_hash: string;
  release: Release;
  servers: OverviewServer[];
  counts: OverviewCounts;
  recent_errors: ErrorGroup[];
  host: Host;
  metrics: string[];
  series: Series;
}

export interface ServerInfo {
  server_id: string;
  kind: string;
  health: Health;
  connected: boolean;
  declared: boolean;
  capabilities: string[] | null;
  manifest_capabilities: string[] | null;
  manifest_hash: string;
  current_manifest_hash: string;
  drift: boolean;
  run_id: string;
  app_version: string;
  build_id: string;
  addon_version: string;
  addon_commit: string;
  last_seen_at: number;
  last_heartbeat: number;
  gauges: Record<string, number> | null;
}

export interface ServersResponse {
  game_id: string;
  source: string;
  servers: ServerInfo[];
}

export interface TimeseriesResponse {
  game_id: string;
  metric: string;
  server: string;
  range: string;
  source: string;
  bucket_ms: number;
  points: Point[];
}

export type ErrorStatus = "open" | "resolved" | "ignored";

export interface ErrorGroup {
  group_id: string;
  server_id: string;
  scope: string;
  fingerprint: string;
  title: string;
  status: ErrorStatus;
  first_seen: number;
  last_seen: number;
  count: number;
  sample: unknown;
}

export interface ErrorSample {
  id: number;
  group_id: string;
  server_id: string;
  run_id: string;
  at: number;
  received_at: number;
  release: string;
  platform: string;
  player_ref: string;
  install_id: string;
  detail: unknown;
}

export interface ErrorsResponse {
  game_id: string;
  source: string;
  errors: ErrorGroup[];
}

export interface ErrorDetailResponse {
  game_id: string;
  source: string;
  error: ErrorGroup;
  samples: ErrorSample[];
}

export interface AuditEntry {
  id: number;
  at: number;
  actor: string;
  role: string;
  action: string;
  game_id: string;
  server_id: string;
  target: string;
  params: Record<string, unknown> | null;
  result: string;
  remote?: string;
  request_id?: string;
}

export interface AuditResponse {
  source: string;
  entries: AuditEntry[];
}

// --- module endpoints -------------------------------------------------------

export interface LiveRoom {
  room_id: string;
  state: Record<string, unknown> | null;
}

export interface LiveServer {
  server_id: string;
  health: Health;
  connected: boolean;
  rooms: LiveRoom[];
}

export interface LiveResponse {
  game_id: string;
  source: string;
  servers: LiveServer[];
}

export interface MatchRow {
  server_id: string;
  match_id: string;
  room_id: string;
  started_at: number;
  ended_at: number | null;
  reason: string;
  rounds: number;
  players: number;
}

export interface MatchesResponse {
  game_id: string;
  source: string;
  matches: MatchRow[];
}

export interface Quantiles {
  n: number;
  min: number;
  p01: number;
  p50: number;
  p99: number;
  max: number;
}

export interface ScoreStat extends Quantiles {
  key: string;
  metric: string;
  type: "flag" | "number" | string;
  rate?: number;
  sum?: number;
}

export interface ScorePlayer {
  player_ref: string;
  n: number;
  p01?: number;
  p50?: number;
  p99?: number;
  min?: number;
  max?: number;
  score: Quantiles | null;
  stats?: ScoreStat[];
}

export interface ScoreSeries {
  activity: string;
  rules_version: string;
  score_direction: "higher" | "lower" | string;
  n: number;
  low_sample: boolean;
  score: Quantiles | null;
  stats: ScoreStat[];
  players?: ScorePlayer[];
}

export interface ScoresResponse {
  game_id: string;
  source: string;
  identity: string;
  series: ScoreSeries[];
}

export interface ParticipationActivity {
  activity: string;
  rules_version: string;
  n: number;
  counts: Record<string, number>;
  percentages: Record<string, number>;
}

export interface ParticipationResponse {
  game_id: string;
  source: string;
  total: number;
  counts: Record<string, number>;
  percentages: Record<string, number>;
  by_activity: ParticipationActivity[];
}

export interface DepartureRow {
  server_id: string;
  player_ref?: string;
  room_id: string;
  match_id: string;
  round: number | null;
  at: number;
  reason: string;
  standing: Record<string, unknown> | null;
  away_ms: number | null;
  release: string;
}

export interface DeparturesResponse {
  game_id: string;
  source: string;
  total: number;
  by_reason: { reason: string; count: number }[];
  by_standing: { band: string; count: number }[];
  recent: DepartureRow[];
}

export interface PlayerRow {
  player_ref: string;
  server_id: string;
  first_seen: number;
  last_seen: number;
  rounds: number;
  active_ms: number;
  possible_ms: number;
  score_summary: Quantiles | null;
}

export interface PlayersResponse {
  game_id: string;
  identity: string;
  source: string;
  range: string;
  players: PlayerRow[];
}

export interface PlayerMeta {
  server_id: string;
  first_seen: number;
  last_seen: number;
}

export interface PlayerRound {
  server_id: string;
  match_id: string;
  round: number;
  activity: string;
  rules_version: string;
  release: string;
  score: number | null;
  placement: number | null;
  status: string;
  possible_ms: number | null;
  active_ms: number | null;
  actions: number | null;
  stats: Record<string, unknown> | null;
  recorded_at: number;
}

export interface PlayerParticipation {
  activity: string;
  rules_version: string;
  status: string;
  count: number;
}

export interface PlayerDetailDeparture {
  server_id: string;
  room_id: string;
  match_id: string;
  round: number | null;
  at: number;
  reason: string;
  standing: Record<string, unknown> | null;
  away_ms: number | null;
  release: string;
}

export interface PlayerScore {
  server_id: string;
  match_id: string;
  round: number;
  activity: string;
  rules_version: string;
  release: string;
  score: number;
  placement: number | null;
  stats: Record<string, unknown> | null;
  recorded_at: number;
}

export interface PlayerDetailResponse {
  game_id: string;
  identity: string;
  player_ref: string;
  source: string;
  range: string;
  players: PlayerMeta[];
  rounds: PlayerRound[];
  participation: PlayerParticipation[];
  departures: PlayerDetailDeparture[];
  scores: PlayerScore[];
}

export interface EngagementResponse {
  game_id: string;
  source: string;
  range: string;
  bucket_ms: number;
  funnel: { step: string; count: number }[];
  departures: { ts: number; count: number }[];
  activity: { ts: number; active_ms: number }[];
}

export interface FeedbackQuestion {
  key: string;
  type: string;
  label?: string;
  min?: number;
  max?: number;
  max_len?: number;
  values?: string[];
}

export interface FeedbackFormDefinition {
  id: string;
  version: number;
  label?: string;
  headline?: string;
  anonymous?: boolean;
  questions: FeedbackQuestion[];
}

export interface FeedbackFormVersion {
  version: number;
  current: boolean;
  definition: FeedbackFormDefinition;
  responses: number;
  first_seen_at: number;
}

export interface FeedbackForm {
  id: string;
  label: string;
  versions: FeedbackFormVersion[];
}

export interface FeedbackFormsResponse {
  game_id: string;
  forms: FeedbackForm[];
}

export interface FeedbackHeadline {
  key: string;
  mean: number | null;
  n: number;
  min: number | null;
  max: number | null;
  delta: number | null;
}

export interface FeedbackKPIs {
  responses: number;
  responses_unfiltered: number;
  prompts: number;
  prompts_answered: number;
  headline: FeedbackHeadline | null;
  comments: number;
  to_review: number;
}

export interface FeedbackTrendPoint {
  from: number;
  to: number;
  n: number;
  mean: number | null;
}

export interface FeedbackTrend {
  step_days: number;
  points: FeedbackTrendPoint[];
}

export interface FeedbackBreakdownRow {
  key: string;
  label: string;
  n: number;
  mean: number | null;
}

export interface FeedbackBreakdown {
  activity: FeedbackBreakdownRow[];
  release: FeedbackBreakdownRow[];
  platform: FeedbackBreakdownRow[];
}

export interface FeedbackBucketCount {
  i: number;
  label: string;
  n: number;
}

export interface FeedbackQuestionSummary {
  key: string;
  type: string;
  label: string;
  answered: number;
  skipped: number;
  mean?: number | null;
  median?: number | null;
  p10?: number | null;
  p90?: number | null;
  yes_pct?: number | null;
  buckets?: FeedbackBucketCount[];
}

export interface FeedbackFacets {
  activity: string[];
  release: string[];
  platform: string[];
}

export interface FeedbackReleaseMarker {
  release: string;
  first_seen: number;
}

export interface FeedbackSummaryResponse {
  game_id: string;
  source: string;
  form: string;
  version: number;
  range: string;
  truncated: boolean;
  truncated_previous: boolean;
  kpis: FeedbackKPIs;
  trend: FeedbackTrend | null;
  breakdown: FeedbackBreakdown | null;
  questions: FeedbackQuestionSummary[];
  facets: FeedbackFacets;
  releases: FeedbackReleaseMarker[];
}

export interface FeedbackResponseItem {
  id: number;
  occurred_at: number;
  form: string;
  version: number;
  source: string;
  answers: Record<string, unknown>;
  has_comment: boolean;
  reviewed_at: number | null;
  reviewed_by: string;
  activity: string;
  release: string;
  platform: string;
  room_id: string;
  match_id: string;
  round: number | null;
  player_ref: string;
  anonymous: boolean;
}

export interface FeedbackResponsesResponse {
  responses: FeedbackResponseItem[];
  next_cursor: string | null;
  total: number;
}

export interface FeedbackResponseDetailResponse {
  game_id: string;
  source: string;
  response: FeedbackResponseItem;
}

export interface FeedbackQueryOptions {
  form: string;
  version: number;
  range?: string;
  server?: string;
  activity?: string;
  release?: string;
  platform?: string;
  answers?: Record<string, number>;
}

export interface FeedbackResponsesOptions extends FeedbackQueryOptions {
  comments?: boolean;
  to_review?: boolean;
  q?: string;
  limit?: number;
  cursor?: string;
}

export type ExploreMeasure = "count" | "unique_players";
export type ExploreSplit = "none" | "release" | "platform" | "activity";
export type ExploreBucket = "hour" | "day";

export interface ExploreFilter {
  prop: string;
  op: "eq" | "in";
  value: string | number | boolean | (string | number | boolean)[];
}

export interface ExploreRequest {
  event: string;
  measure: ExploreMeasure;
  split_by: ExploreSplit;
  filters: ExploreFilter[];
  range: string;
  bucket: ExploreBucket;
}

export interface ExploreBucketRow {
  ts: number;
  group?: string;
  value: number;
}

export interface ExploreResponse {
  game_id: string;
  source: string;
  event: string;
  measure: string;
  split_by: string;
  bucket: string;
  bucket_ms: number;
  buckets: ExploreBucketRow[];
}

export interface StreamEvent {
  type?: string;
  game_id?: string;
  server_id?: string;
  at?: number;
  data?: unknown;
}

// --- commands ----------------------------------------------------------------

export type CommandState = "pending" | "sent" | "succeeded" | "failed" | "rejected" | "unconfirmed" | string;

export interface CommandArgSpec {
  type: string;
  max_len?: number;
  values?: string[];
  label?: string;
  optional?: boolean;
}

export interface CommandDef {
  name: string;
  label?: string;
  description?: string;
  scope: string;
  scopes?: string[];
  role: string;
  danger: string;
  timeout_ms: number;
  args: Record<string, CommandArgSpec>;
  source: string;
  available: boolean;
  reason?: string;
}

export interface CommandResult {
  status?: string;
  code?: string;
  message?: string;
  finished_at_ms?: number;
  data?: unknown;
  [key: string]: unknown;
}

export interface CommandView {
  command_id: string;
  game_id: string;
  server_id: string;
  name: string;
  target: Record<string, unknown>;
  args: Record<string, unknown>;
  requested_by: string;
  requested_at: number;
  state: CommandState;
  result: CommandResult | null;
  completed_at: number | null;
  idempotency_key?: string;
}

export interface CommandsResponse {
  game_id: string;
  server_id: string;
  source: string;
  handlers: string[];
  commands: CommandDef[];
  recent: CommandView[];
}

export interface CommandInvokeRequest {
  server_id: string;
  name: string;
  target: Record<string, unknown>;
  args: Record<string, unknown>;
  reason?: string;
  idempotency_key?: string;
}

export interface CommandInvokeResponse {
  ok: boolean;
  idempotent: boolean;
  command: CommandView;
}

export interface CommandGetResponse {
  game_id: string;
  source: string;
  command: CommandView;
}

// --- operations --------------------------------------------------------------

export interface OpsCapabilities {
  restart: boolean;
  apply_pending: boolean;
  rollback: boolean;
  discard_pending: boolean;
  logs: boolean;
  probe: boolean;
  hold: boolean;
}

export interface OpsProbe {
  unit: string;
  version: string;
  drained: boolean;
  pending: unknown;
  previous: string;
  detail: string;
}

export interface OpsProbeSummary extends OpsProbe {
  at: number;
}

export interface OpsExecResult {
  exit_code?: number;
  stdout?: string;
  stderr?: string;
  truncated?: boolean;
  duration_ms?: number;
  probe?: OpsProbe;
  hold?: boolean | null;
  hold_supported?: boolean;
  hold_unknown?: boolean;
  hold_error?: string;
  hold_actor?: string;
  hold_reason?: string;
  hold_at?: number;
  [key: string]: unknown;
}

export interface OpsJobResult {
  ok?: boolean;
  error?: string;
  message?: string;
  blockers?: string[];
  result?: OpsExecResult;
  [key: string]: unknown;
}

export interface OpsJob {
  job_id: string;
  game_id: string;
  server_id: string;
  action: string;
  force: boolean;
  reason: string;
  requested_by: string;
  state: "pending" | "running" | "succeeded" | "failed" | string;
  result: OpsJobResult | null;
  error?: string;
  requested_at: number;
  completed_at: number | null;
  idempotency_key?: string;
}

export interface OpsOverview {
  game_id: string;
  server_id: string;
  helper_available: boolean;
  capabilities: OpsCapabilities;
  hold: boolean | null;
  hold_unknown?: boolean;
  hold_error?: string;
  hold_actor?: string;
  hold_reason?: string;
  hold_at?: number;
  last_probe: OpsProbeSummary | null;
  recent_jobs: OpsJob[];
}

export interface OpsWill {
  action: string;
  mutating: boolean;
  force: boolean;
  needs_hold: boolean;
  needs_drained: boolean;
  requires_no_pending: boolean;
  requires_probe: boolean;
  timeout_ms: number;
}

export interface OpsPreview {
  game_id: string;
  server_id: string;
  action: string;
  force: boolean;
  allowed: boolean;
  blockers: string[];
  probe: OpsProbe | null;
  will: OpsWill;
  requires_confirmation: "typed" | "none" | string;
  confirm_phrase: string;
}

export interface OpsPreviewRequest {
  server_id: string;
  action: string;
  force?: boolean;
  reason?: string;
}

export interface OpsRunRequest {
  server_id: string;
  action: string;
  force?: boolean;
  reason?: string;
  confirm_phrase?: string;
  idempotency_key?: string;
}

export interface OpsRunResponse {
  ok: boolean;
  idempotent?: boolean;
  error?: string;
  message?: string;
  blockers?: string[];
  job?: OpsJob;
  result?: OpsJobResult | null;
}

// --- alerts ------------------------------------------------------------------

export type AlertState = "pending" | "firing" | "acknowledged" | "resolved";

export interface Alert {
  alert_id: string;
  game_id: string;
  server_id: string;
  kind: string;
  severity: string;
  state: AlertState | string;
  message: string;
  value: number;
  context: Record<string, unknown> | null;
  opened_at: number;
  fired_at: number;
  acknowledged_at: number | null;
  acknowledged_by: string;
  resolved_at: number | null;
}

export interface AlertsResponse {
  game_id: string;
  source: string;
  alerts: Alert[];
}

export interface AlertTransitionResponse {
  ok: boolean;
  alert?: Alert;
}

export interface AlertRule {
  game_id: string;
  server_id: string;
  kind: string;
  enabled: boolean;
  params: Record<string, unknown>;
  for_s: number;
  hold_s: number;
}

export interface AlertRulesResponse {
  game_id: string;
  source: string;
  rules: AlertRule[];
}

export interface AlertRuleUpdate {
  enabled?: boolean;
  params?: Record<string, unknown>;
  for_s?: number;
  hold_s?: number;
}

export interface AlertRuleUpdateResponse {
  ok: boolean;
  rule?: AlertRule;
}

// --- releases ----------------------------------------------------------------

export interface ReleaseRow {
  release: string;
  app_version: string;
  build_id: string;
  manifest_hash: string;
  type: "release" | "manifest" | string;
  server_runs: number;
  client_runs: number;
  clean_runs: number;
  unclean_runs: number;
  crash_rate: number;
  error_events: number;
  error_groups: number;
  mean_session_ms: number;
  active_players: number;
  first_seen: number;
  last_seen: number;
}

export interface ReleasesResponse {
  game_id: string;
  source: string;
  range: string;
  server: string;
  releases: ReleaseRow[];
}

export interface ReleaseScoreRow {
  activity: string;
  rules_version: string;
  score_direction?: string;
  n: number;
  p01?: number | null;
  p50?: number | null;
  p99?: number | null;
  min?: number | null;
  max?: number | null;
  low_sample?: boolean;
}

export interface ReleaseParticipationRow {
  activity: string;
  rules_version: string;
  n: number;
  counts: Record<string, number>;
  percentages: Record<string, number>;
}

export interface ReleaseParticipation {
  total?: number;
  counts?: Record<string, number>;
  percentages?: Record<string, number>;
  by_activity?: ReleaseParticipationRow[];
}

export interface ReleaseFunnelStep {
  step: string;
  count: number;
  conversion: number;
}

export interface ReleaseDetail extends ReleaseRow {
  scores?: ReleaseScoreRow[];
  participation?: ReleaseParticipation;
  engagement?: ReleaseFunnelStep[];
}

export interface ReleaseCompareScore {
  activity: string;
  rules_version: string;
  release: { n: number; p01?: number | null; p50?: number | null; p99?: number | null; score_direction?: string };
  baseline: { n: number; p01?: number | null; p50?: number | null; p99?: number | null; score_direction?: string };
}

export interface ReleaseCompareResponse {
  game_id: string;
  source: string;
  range: string;
  server: string;
  release: string;
  baseline: string;
  releases: Record<string, ReleaseDetail>;
  comparison: {
    core?: { release: ReleaseRow; baseline: ReleaseRow };
    crashes?: {
      release: { server_runs: number; client_runs: number; clean_runs: number; unclean_runs: number; crash_rate: number };
      baseline: { server_runs: number; client_runs: number; clean_runs: number; unclean_runs: number; crash_rate: number };
    };
    errors?: {
      release: { error_events: number; error_groups: number };
      baseline: { error_events: number; error_groups: number };
    };
    scores?: ReleaseCompareScore[];
    participation?: { release: ReleaseParticipation; baseline: ReleaseParticipation };
    engagement?: { step: string; release: { count: number; conversion: number }; baseline: { count: number; conversion: number } }[];
  };
}

// --- audience ----------------------------------------------------------------

export interface AudienceInstallsKpis {
  total_installs: number;
  new: number;
  new_prior: number | null;
  active_today: number;
  new_today: number;
  active_30d: number;
  returning_30d_pct: number | null;
}

export interface AudienceDailyRow {
  day: string;
  new: number;
  returning: number;
}

export interface AudienceCountRow {
  key: string;
  installs: number;
}

export interface AudienceInstallsResponse {
  range: string;
  since_ms: number | null;
  kpis: AudienceInstallsKpis;
  daily: AudienceDailyRow[];
  by_platform: AudienceCountRow[];
  by_release: AudienceCountRow[];
  platforms: string[];
  releases: string[];
}

export interface AudiencePerformanceKpis {
  installs_reporting: number;
  median_fps: number | null;
  slow_end_fps: number | null;
  pct_under_30: number | null;
}

export interface AudiencePerformanceGroup {
  key: string;
  installs: number;
  median_fps: number | null;
  slow_end_fps: number | null;
  runs: number;
  crashes: number;
  crash_rate_pct: number | null;
}

export type AudiencePerformanceGroupBy = "platform" | "release" | "gpu" | "os_version";

export interface AudiencePerformanceResponse {
  range: string;
  group_by: AudiencePerformanceGroupBy;
  kpis: AudiencePerformanceKpis;
  groups: AudiencePerformanceGroup[];
  platforms: string[];
  releases: string[];
}

// --- errors -----------------------------------------------------------------

export class ApiError extends Error {
  status: number;
  code: string;
  /** Clear server-supplied validation message, when the API includes one. */
  detail: string;
  /** Parsed JSON error body when the API returned an object (blockers, job, ...). */
  body: Record<string, unknown> | null;

  constructor(status: number, code: string, detail = "", body: Record<string, unknown> | null = null) {
    super(code);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.detail = detail;
    this.body = body;
  }
}

const MESSAGES: Record<string, string> = {
  unauthorized: "Not signed in.",
  forbidden: "You do not have access to this.",
  not_found: "This item no longer exists.",
  method_not_allowed: "That action is not supported.",
  invalid_body: "The request was not valid.",
  body_too_large: "The request was too large.",
  invalid_status: "That status is not valid.",
  invalid_range: "That time range is not valid.",
  invalid_limit: "That limit is not valid.",
  internal_error: "The server hit an error. Try again.",
  network_error: "Could not reach the server. Check your connection.",
  invalid_response: "The server sent an unexpected response.",
  helper_unavailable: "Helper unavailable — operations disabled.",
  helper_timeout: "The helper did not respond in time.",
  preconditions_failed: "Preconditions failed.",
  rate_limited: "Rate limited. Wait a moment and try again.",
  reason_required: "A reason is required.",
  invalid_reason: "That reason is not valid.",
  confirmation_required: "The confirmation phrase does not match.",
  invalid_idempotency_key: "The request key was not valid.",
  adapter_not_registered: "No adapter is registered for this server.",
  adapter_untrusted: "The adapter file is not trusted. Check its owner and permissions.",
  adapter_invalid: "The adapter file is invalid. Check its syntax and settings.",
  not_dedicated: "Operations require a dedicated server.",
  server_not_ok: "The server is not healthy; commands are only sent when health is ok.",
  too_many_pending: "Too many commands are pending for this server.",
  server_required: "Select a server first.",
  command_unavailable: "This command is not available on the server.",
  alert_resolved: "This alert was already resolved.",
  invalid_state: "That alert state filter is not valid.",
  invalid_server: "Select a server first.",
  invalid_params: "Those rule parameters are not valid.",
  invalid_for_s: "The for duration must be between 0 and 604800 seconds.",
  invalid_hold_s: "The hold duration must be between 0 and 604800 seconds.",
  invalid_request: "The request was not valid.",
  invalid_filter: "That filter is not valid.",
  unsupported_group_by: "That grouping is not supported.",
};

export function apiErrorMessage(err: unknown): string {
  if (err instanceof ApiError) {
    if (err.detail) return err.detail;
    if (MESSAGES[err.code]) return MESSAGES[err.code];
    if (err.status === 404) return MESSAGES.not_found;
    if (err.status === 403) return MESSAGES.forbidden;
    if (err.status === 401) return MESSAGES.unauthorized;
    if (err.status === 0) return MESSAGES.network_error;
    return `Request failed (HTTP ${err.status}).`;
  }
  if (err instanceof Error && err.message) return err.message;
  return "Something went wrong.";
}

export function errorStatus(err: unknown): number {
  return err instanceof ApiError ? err.status : 0;
}

// --- client -----------------------------------------------------------------

let csrfToken = "";
let unauthorizedHandler: (() => void) | null = null;

export function setCsrf(token: string): void {
  csrfToken = token;
}

export function setUnauthorizedHandler(fn: (() => void) | null): void {
  unauthorizedHandler = fn;
}

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const method = (init.method || "GET").toUpperCase();
  const headers = new Headers(init.headers);
  headers.set("Accept", "application/json");
  if (init.body !== undefined) headers.set("Content-Type", "application/json");
  if (method !== "GET" && method !== "HEAD") headers.set("X-Peekaboo-CSRF", csrfToken);

  let res: Response;
  try {
    res = await fetch(path, { ...init, method, headers, credentials: "same-origin" });
  } catch (err) {
    if ((err as Error)?.name === "AbortError") throw err;
    throw new ApiError(0, "network_error");
  }

  if (res.status === 401) {
    unauthorizedHandler?.();
    throw new ApiError(401, "unauthorized");
  }

  if (!res.ok) {
    let code = "";
    let detail = "";
    let body: Record<string, unknown> | null = null;
    try {
      const parsed = (await res.json()) as unknown;
      if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
        body = parsed as Record<string, unknown>;
        if (typeof body.error === "string") code = body.error;
        if (typeof body.message === "string") detail = body.message;
      }
    } catch {
      // Non-JSON error body; fall through to the status code.
    }
    throw new ApiError(res.status, code || `http_${res.status}`, detail, body);
  }

  if (res.status === 204) return undefined as T;
  try {
    return (await res.json()) as T;
  } catch {
    throw new ApiError(res.status, "invalid_response");
  }
}

function query(params: Record<string, string | number | undefined | null>): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null || v === "") continue;
    q.set(k, String(v));
  }
  const s = q.toString();
  return s ? `?${s}` : "";
}

function feedbackQuery(opts: FeedbackResponsesOptions): string {
  const q = new URLSearchParams();
  q.set("form", opts.form);
  q.set("version", String(opts.version));
  q.set("range", opts.range || "30d");
  for (const key of ["server", "activity", "release", "platform"] as const) {
    const value = opts[key];
    if (value) q.set(key, value);
  }
  if (opts.answers) {
    for (const key of Object.keys(opts.answers).sort()) {
      q.append("answer", `${key}:${opts.answers[key]}`);
    }
  }
  if (opts.comments) q.set("comments", "1");
  if (opts.to_review) q.set("to_review", "1");
  if (opts.q) q.set("q", opts.q);
  if (opts.limit) q.set("limit", String(opts.limit));
  if (opts.cursor) q.set("cursor", opts.cursor);
  const s = q.toString();
  return s ? `?${s}` : "";
}

const enc = encodeURIComponent;

export const api = {
  async getMe(): Promise<Me> {
    const me = await request<Me>("/api/v1/me");
    if (me && typeof me.csrf === "string") csrfToken = me.csrf;
    return me;
  },

  getNav(): Promise<Nav> {
    return request<Nav>("/api/v1/nav");
  },

  getOverview(gameId: string): Promise<Overview> {
    return request<Overview>(`/api/v1/games/${enc(gameId)}/overview`);
  },

  getTimeseries(
    gameId: string,
    opts: { metric?: string; server?: string; range?: string } = {},
  ): Promise<TimeseriesResponse> {
    return request<TimeseriesResponse>(
      `/api/v1/games/${enc(gameId)}/timeseries${query({
        metric: opts.metric || "errors",
        server: opts.server,
        range: opts.range || "1h",
      })}`,
    );
  },

  getServers(gameId: string): Promise<ServersResponse> {
    return request<ServersResponse>(`/api/v1/games/${enc(gameId)}/servers`);
  },

  getErrors(
    gameId: string,
    opts: { status?: string; server?: string; range?: string } = {},
  ): Promise<ErrorsResponse> {
    return request<ErrorsResponse>(
      `/api/v1/games/${enc(gameId)}/errors${query({
        status: opts.status,
        server: opts.server,
        range: opts.range,
      })}`,
    );
  },

  getErrorDetail(gameId: string, groupId: string): Promise<ErrorDetailResponse> {
    return request<ErrorDetailResponse>(
      `/api/v1/games/${enc(gameId)}/errors/${enc(groupId)}`,
    );
  },

  setErrorStatus(gameId: string, groupId: string, status: ErrorStatus): Promise<{ ok: boolean; error?: ErrorGroup }> {
    return request<{ ok: boolean; error?: ErrorGroup }>(
      `/api/v1/games/${enc(gameId)}/errors/${enc(groupId)}/status`,
      { method: "POST", body: JSON.stringify({ status }) },
    );
  },

  getAudit(gameId: string, limit = 200): Promise<AuditResponse> {
    return request<AuditResponse>(`/api/v1/audit${query({ game_id: gameId, limit })}`);
  },

  getLive(gameId: string, server = ""): Promise<LiveResponse> {
    return request<LiveResponse>(`/api/v1/games/${enc(gameId)}/live${query({ server })}`);
  },

  getMatches(
    gameId: string,
    opts: { server?: string; range?: string } = {},
  ): Promise<MatchesResponse> {
    return request<MatchesResponse>(
      `/api/v1/games/${enc(gameId)}/matches${query({
        server: opts.server,
        range: opts.range || "7d",
      })}`,
    );
  },

  getScores(
    gameId: string,
    opts: {
      activity?: string;
      rules_version?: string;
      server?: string;
      release?: string;
      range?: string;
      player?: string;
      per_player?: boolean;
      metric?: string;
    } = {},
  ): Promise<ScoresResponse> {
    return request<ScoresResponse>(
      `/api/v1/games/${enc(gameId)}/scores${query({
        activity: opts.activity,
        rules_version: opts.rules_version,
        server: opts.server,
        release: opts.release,
        range: opts.range || "30d",
        player: opts.player,
        per_player: opts.per_player ? "1" : "",
        metric: opts.metric,
      })}`,
    );
  },

  getParticipation(
    gameId: string,
    opts: {
      activity?: string;
      rules_version?: string;
      server?: string;
      release?: string;
      range?: string;
    } = {},
  ): Promise<ParticipationResponse> {
    return request<ParticipationResponse>(
      `/api/v1/games/${enc(gameId)}/participation${query({
        activity: opts.activity,
        rules_version: opts.rules_version,
        server: opts.server,
        release: opts.release,
        range: opts.range || "30d",
      })}`,
    );
  },

  getDepartures(
    gameId: string,
    opts: { server?: string; reason?: string; range?: string } = {},
  ): Promise<DeparturesResponse> {
    return request<DeparturesResponse>(
      `/api/v1/games/${enc(gameId)}/departures${query({
        server: opts.server,
        reason: opts.reason,
        range: opts.range || "30d",
      })}`,
    );
  },

  getPlayers(
    gameId: string,
    opts: { server?: string; range?: string } = {},
  ): Promise<PlayersResponse> {
    return request<PlayersResponse>(
      `/api/v1/games/${enc(gameId)}/players${query({
        server: opts.server,
        range: opts.range || "30d",
      })}`,
    );
  },

  getPlayerDetail(
    gameId: string,
    ref: string,
    opts: { server?: string; range?: string } = {},
  ): Promise<PlayerDetailResponse> {
    return request<PlayerDetailResponse>(
      `/api/v1/games/${enc(gameId)}/players/${enc(ref)}${query({
        server: opts.server,
        range: opts.range || "30d",
      })}`,
    );
  },

  getEngagement(
    gameId: string,
    opts: { server?: string; range?: string } = {},
  ): Promise<EngagementResponse> {
    return request<EngagementResponse>(
      `/api/v1/games/${enc(gameId)}/engagement${query({
        server: opts.server,
        range: opts.range || "7d",
      })}`,
    );
  },

  getFeedbackForms(gameId: string): Promise<FeedbackFormsResponse> {
    return request<FeedbackFormsResponse>(`/api/v1/games/${enc(gameId)}/feedback/forms`);
  },

  getFeedbackSummary(gameId: string, opts: FeedbackQueryOptions): Promise<FeedbackSummaryResponse> {
    return request<FeedbackSummaryResponse>(
      `/api/v1/games/${enc(gameId)}/feedback/summary${feedbackQuery(opts)}`,
    );
  },

  getFeedbackResponses(gameId: string, opts: FeedbackResponsesOptions): Promise<FeedbackResponsesResponse> {
    return request<FeedbackResponsesResponse>(
      `/api/v1/games/${enc(gameId)}/feedback/responses${feedbackQuery(opts)}`,
    );
  },

  getFeedbackResponse(gameId: string, id: number | string): Promise<FeedbackResponseDetailResponse> {
    return request<FeedbackResponseDetailResponse>(
      `/api/v1/games/${enc(gameId)}/feedback/responses/${enc(String(id))}`,
    );
  },

  setFeedbackReviewed(gameId: string, id: number | string, reviewed: boolean): Promise<{ ok: boolean }> {
    return request<{ ok: boolean }>(
      `/api/v1/games/${enc(gameId)}/feedback/responses/${enc(String(id))}/review`,
      { method: "POST", body: JSON.stringify({ reviewed }) },
    );
  },

  deleteFeedbackResponse(gameId: string, id: number | string): Promise<{ ok: boolean }> {
    return request<{ ok: boolean }>(
      `/api/v1/games/${enc(gameId)}/feedback/responses/${enc(String(id))}`,
      { method: "DELETE" },
    );
  },

  explore(gameId: string, body: ExploreRequest): Promise<ExploreResponse> {
    return request<ExploreResponse>(`/api/v1/games/${enc(gameId)}/explore`, {
      method: "POST",
      body: JSON.stringify(body),
    });
  },

  // --- commands -------------------------------------------------------------

  getCommands(gameId: string, server = ""): Promise<CommandsResponse> {
    return request<CommandsResponse>(`/api/v1/games/${enc(gameId)}/commands${query({ server })}`);
  },

  getCommand(gameId: string, commandId: string): Promise<CommandGetResponse> {
    return request<CommandGetResponse>(`/api/v1/games/${enc(gameId)}/commands/${enc(commandId)}`);
  },

  postCommand(gameId: string, body: CommandInvokeRequest): Promise<CommandInvokeResponse> {
    return request<CommandInvokeResponse>(`/api/v1/games/${enc(gameId)}/commands`, {
      method: "POST",
      body: JSON.stringify(body),
    });
  },

  // --- operations -----------------------------------------------------------

  getOps(gameId: string, server = ""): Promise<OpsOverview> {
    return request<OpsOverview>(`/api/v1/games/${enc(gameId)}/ops${query({ server })}`);
  },

  previewOps(gameId: string, body: OpsPreviewRequest): Promise<OpsPreview> {
    return request<OpsPreview>(`/api/v1/games/${enc(gameId)}/ops/preview`, {
      method: "POST",
      body: JSON.stringify(body),
    });
  },

  runOps(gameId: string, body: OpsRunRequest): Promise<OpsRunResponse> {
    return request<OpsRunResponse>(`/api/v1/games/${enc(gameId)}/ops`, {
      method: "POST",
      body: JSON.stringify(body),
    });
  },

  getOpsJob(gameId: string, jobId: string): Promise<OpsJob> {
    return request<OpsJob>(`/api/v1/games/${enc(gameId)}/ops/jobs/${enc(jobId)}`);
  },

  getUpdateStatus(): Promise<UpdateStatusResponse> {
    return request<UpdateStatusResponse>("/api/v1/update-status");
  },
  // --- alerts ---------------------------------------------------------------

  getAlerts(gameId: string, opts: { state?: string; server?: string } = {}): Promise<AlertsResponse> {
    return request<AlertsResponse>(
      `/api/v1/games/${enc(gameId)}/alerts${query({ state: opts.state, server: opts.server })}`,
    );
  },

  ackAlert(gameId: string, alertId: string): Promise<AlertTransitionResponse> {
    return request<AlertTransitionResponse>(
      `/api/v1/games/${enc(gameId)}/alerts/${enc(alertId)}/ack`,
      { method: "POST" },
    );
  },

  resolveAlert(gameId: string, alertId: string): Promise<AlertTransitionResponse> {
    return request<AlertTransitionResponse>(
      `/api/v1/games/${enc(gameId)}/alerts/${enc(alertId)}/resolve`,
      { method: "POST" },
    );
  },

  getAlertRules(gameId: string, server = ""): Promise<AlertRulesResponse> {
    return request<AlertRulesResponse>(
      `/api/v1/games/${enc(gameId)}/alert-rules${query({ server })}`,
    );
  },

  updateAlertRule(gameId: string, kind: string, body: AlertRuleUpdate, server = ""): Promise<AlertRuleUpdateResponse> {
    return request<AlertRuleUpdateResponse>(
      `/api/v1/games/${enc(gameId)}/alert-rules/${enc(kind)}${query({ server })}`,
      { method: "PUT", body: JSON.stringify(body) },
    );
  },

  // --- releases -------------------------------------------------------------

  getReleases(gameId: string, opts: { server?: string; range?: string } = {}): Promise<ReleasesResponse> {
    return request<ReleasesResponse>(
      `/api/v1/games/${enc(gameId)}/releases${query({ server: opts.server, range: opts.range || "30d" })}`,
    );
  },

  compareReleases(
    gameId: string,
    opts: { release: string; baseline: string; server?: string; range?: string },
  ): Promise<ReleaseCompareResponse> {
    return request<ReleaseCompareResponse>(
      `/api/v1/games/${enc(gameId)}/releases/compare${query({
        release: opts.release,
        baseline: opts.baseline,
        server: opts.server,
        range: opts.range || "30d",
      })}`,
    );
  },

  // --- audience -------------------------------------------------------------

  getAudienceInstalls(
    gameId: string,
    opts: { range?: string; platform?: string; release?: string } = {},
  ): Promise<AudienceInstallsResponse> {
    return request<AudienceInstallsResponse>(
      `/api/v1/games/${enc(gameId)}/audience/installs${query({
        range: opts.range || "30d",
        platform: opts.platform,
        release: opts.release,
      })}`,
    );
  },

  getAudiencePerformance(
    gameId: string,
    opts: {
      range?: string;
      platform?: string;
      release?: string;
      group_by?: AudiencePerformanceGroupBy;
    } = {},
  ): Promise<AudiencePerformanceResponse> {
    return request<AudiencePerformanceResponse>(
      `/api/v1/games/${enc(gameId)}/audience/performance${query({
        range: opts.range || "30d",
        platform: opts.platform,
        release: opts.release,
        group_by: opts.group_by || "platform",
      })}`,
    );
  },
};

// --- SSE stream -------------------------------------------------------------

export type StreamState = "connecting" | "live" | "reconnecting" | "offline";

export interface StreamHandlers {
  onEvent: (event: string, data: StreamEvent | null) => void;
  onState: (state: StreamState) => void;
  onDenied?: (status: number) => void;
}

// openStream subscribes to /api/v1/stream with fetch (EventSource cannot send
// same-origin headers through the proxy) and reconnects with backoff.
export function openStream(gameId: string, handlers: StreamHandlers): () => void {
  let closed = false;
  let ctrl: AbortController | null = null;
  let retryTimer: ReturnType<typeof setTimeout> | undefined;
  let watchdog: ReturnType<typeof setInterval> | undefined;
  let lastByteAt = 0;
  let attempt = 0;

  const url = `/api/v1/stream${query({ game_id: gameId })}`;

  const scheduleReconnect = () => {
    if (closed) return;
    handlers.onState("reconnecting");
    const delay = Math.min(10000, 1000 * Math.pow(2, Math.min(attempt, 4)));
    attempt += 1;
    retryTimer = setTimeout(() => {
      if (!closed) void connect();
    }, delay);
  };

  const handleBlock = (block: string) => {
    let eventName = "message";
    const dataLines: string[] = [];
    for (const rawLine of block.split("\n")) {
      const line = rawLine.endsWith("\r") ? rawLine.slice(0, -1) : rawLine;
      if (!line || line.startsWith(":")) continue;
      const idx = line.indexOf(":");
      const field = idx === -1 ? line : line.slice(0, idx);
      let value = idx === -1 ? "" : line.slice(idx + 1);
      if (value.startsWith(" ")) value = value.slice(1);
      if (field === "event") eventName = value;
      else if (field === "data") dataLines.push(value);
    }
    if (dataLines.length === 0) return;
    const raw = dataLines.join("\n");
    let data: StreamEvent | null = null;
    try {
      data = JSON.parse(raw) as StreamEvent;
    } catch {
      data = null;
    }
    handlers.onEvent(eventName, data);
  };

  const connect = async () => {
    if (closed) return;
    ctrl = new AbortController();
    let responded = false;
    try {
      const res = await fetch(url, {
        method: "GET",
        headers: { Accept: "text/event-stream" },
        credentials: "same-origin",
        cache: "no-store",
        signal: ctrl.signal,
      });
      responded = true;

      if (res.status === 401) {
        unauthorizedHandler?.();
        handlers.onState("offline");
        return;
      }
      if (res.status === 403 || res.status === 404) {
        handlers.onDenied?.(res.status);
        handlers.onState("offline");
        return;
      }
      if (!res.ok || !res.body) {
        scheduleReconnect();
        return;
      }

      attempt = 0;
      lastByteAt = Date.now();
      handlers.onState("live");
      clearInterval(watchdog);
      watchdog = setInterval(() => {
        if (closed) return;
        if (Date.now() - lastByteAt > 45000) {
          // No bytes for longer than the server heartbeat interval; reconnect.
          ctrl?.abort();
        }
      }, 5000);

      const reader = res.body.getReader();
      const decoder = new TextDecoder();
      let buffer = "";
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        if (closed) {
          try {
            await reader.cancel();
          } catch {
            // ignore
          }
          break;
        }
        lastByteAt = Date.now();
        buffer += decoder.decode(value, { stream: true });
        buffer = buffer.replace(/\r\n/g, "\n");
        let idx = buffer.indexOf("\n\n");
        while (idx !== -1) {
          const block = buffer.slice(0, idx);
          buffer = buffer.slice(idx + 2);
          if (block.trim()) handleBlock(block);
          idx = buffer.indexOf("\n\n");
        }
      }
      if (!closed) scheduleReconnect();
    } catch (err) {
      if (closed) return;
      if ((err as Error)?.name === "AbortError" && responded) {
        // Watchdog abort: go straight to a reconnect.
        scheduleReconnect();
      } else {
        scheduleReconnect();
      }
    } finally {
      clearInterval(watchdog);
    }
  };

  handlers.onState("connecting");
  void connect();

  return () => {
    closed = true;
    clearTimeout(retryTimer);
    clearInterval(watchdog);
    try {
      ctrl?.abort();
    } catch {
      // ignore
    }
  };
}
