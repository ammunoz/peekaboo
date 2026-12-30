import type { ComponentChildren } from "preact";
import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import {
  api,
  apiErrorMessage,
} from "../api";
import type {
  FeedbackBreakdownRow,
  FeedbackBucketCount,
  FeedbackForm,
  FeedbackFormDefinition,
  FeedbackFormVersion,
  FeedbackHeadline,
  FeedbackQuestion,
  FeedbackQuestionSummary,
  FeedbackReleaseMarker,
  FeedbackSummaryResponse,
  FeedbackTrend,
  NavGame,
} from "../api";
import {
  Button,
  Card,
  EmptyNote,
  EmptyState,
  ErrorNotice,
  Loading,
  Pill,
  Segmented,
  useLoad,
} from "../ui";
import { Icon } from "../icons";
import { fmtDate, fmtNum, fmtPctValue, humanizeId, humanizeKey, plural } from "../format";
import { FeedbackResponses } from "./FeedbackResponses";

const ACTIVITY_LABEL = "Activity";
const MIN_N = 30;
const RANGES = [
  { value: "7d", label: "7 days" },
  { value: "30d", label: "30 days" },
  { value: "90d", label: "90 days" },
] as const;

type Range = (typeof RANGES)[number]["value"];
type BreakdownDim = "activity" | "release" | "platform";

function rangeLabel(range: Range): string {
  return RANGES.find((r) => r.value === range)?.label || range;
}

function allActivityLabel(): string {
  const lower = ACTIVITY_LABEL.toLowerCase();
  return `All ${lower === "activity" ? "activities" : `${lower}s`}`;
}

function definitionOf(version: FeedbackFormVersion | null): FeedbackFormDefinition | null {
  if (!version) return null;
  const raw: unknown = version.definition;
  if (typeof raw === "string") {
    try {
      return JSON.parse(raw) as FeedbackFormDefinition;
    } catch {
      return null;
    }
  }
  if (raw && typeof raw === "object") return raw as FeedbackFormDefinition;
  return null;
}

function currentVersion(form: FeedbackForm): FeedbackFormVersion | null {
  return (
    form.versions.find((v) => v.current) ||
    [...form.versions].sort((a, b) => b.version - a.version)[0] ||
    null
  );
}

function formLabelOf(form: FeedbackForm): string {
  return form.label || humanizeId(form.id) || form.id;
}

function withSelected(list: string[], selected: string): string[] {
  if (!selected || list.includes(selected)) return list;
  return [selected, ...list];
}

function meanText(value: number | null | undefined): string {
  return typeof value === "number" && isFinite(value) ? value.toFixed(1) : "–";
}

function pct(part: number, total: number): number {
  return total ? Math.round((part / total) * 100) : 0;
}

function lowerFirst(text: string): string {
  return text ? text[0].toLowerCase() + text.slice(1) : text;
}

function formatTick(value: number): string {
  return Number.isInteger(value) ? String(value) : String(Math.round(value * 10) / 10);
}

function sampleAnswer(q: FeedbackQuestion): unknown {
  switch (q.type) {
    case "int": {
      const min = q.min ?? 0;
      const max = q.max ?? min;
      return Math.max(min, Math.min(max, Math.round(min + (max - min) * 0.75)));
    }
    case "float": {
      const min = q.min ?? 0;
      const max = q.max ?? min;
      return Math.round((min + (max - min) * 0.75) * 10) / 10;
    }
    case "bool":
      return true;
    case "enum":
      return q.values && q.values.length ? q.values[Math.min(1, q.values.length - 1)] : "";
    case "string": {
      const max = q.max_len ?? 1000;
      const text = "Great ending!";
      return text.length > max ? text.slice(0, max) : text;
    }
    default:
      return "";
  }
}

function feedbackSnippet(formId: string, def: FeedbackFormDefinition): string {
  const lines = def.questions.map((q) => `    ${JSON.stringify(q.key)}: ${JSON.stringify(sampleAnswer(q))}`);
  return `LiveOps.feedback(${JSON.stringify(formId)}, {\n${lines.join(",\n")}\n})`;
}

function Delta({ delta }: { delta: number | null | undefined }) {
  if (delta === null || delta === undefined || !isFinite(delta)) return null;
  if (Math.abs(delta) < 0.05) return <span class="fb-delta muted">no change</span>;
  return (
    <span class={`fb-delta ${delta > 0 ? "up" : "down"}`}>
      {delta > 0 ? "▲" : "▼"} {Math.abs(delta).toFixed(1)}
    </span>
  );
}

function TrendChart(props: {
  trend: FeedbackTrend;
  headline: FeedbackHeadline;
  min: number;
  max: number;
  releases: FeedbackReleaseMarker[];
}) {
  const { trend, headline, releases } = props;
  const wrapRef = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(720);

  useEffect(() => {
    const el = wrapRef.current;
    if (!el) return;
    const update = () => {
      const w = Math.floor(el.clientWidth);
      if (w > 0) setWidth(Math.max(240, w));
    };
    update();
    if (typeof ResizeObserver !== "undefined") {
      const ro = new ResizeObserver(update);
      ro.observe(el);
      return () => ro.disconnect();
    }
    window.addEventListener("resize", update);
    return () => window.removeEventListener("resize", update);
  }, []);

  const pts = trend.points || [];
  const hasAnswers = pts.some((p) => p.n > 0);

  if (pts.length === 0 || !hasAnswers) {
    return (
      <div ref={wrapRef}>
        <div class="chart-empty">No answers in this range yet.</div>
      </div>
    );
  }

  const minV = props.min;
  const maxV = props.max > minV ? props.max : minV + 1;
  const span = maxV - minV;
  const H = 210;
  const L = 30;
  const R = 12;
  const T = 22;
  const B = 24;
  const k = pts.length;
  const iw = (width - L - R) / k;
  const x = (i: number) => L + (i + 0.5) * iw;
  const y = (m: number) => T + ((maxV - m) / span) * (H - T - B);
  const maxN = Math.max(1, ...pts.map((p) => p.n));
  const ticks = Array.from({ length: 5 }, (_, i) => minV + (span * i) / 4);

  const segments: { i: number; mean: number; n: number }[][] = [];
  let segment: { i: number; mean: number; n: number }[] = [];
  pts.forEach((p, i) => {
    const mean = p.mean;
    if (mean === null || mean === undefined || !isFinite(mean)) {
      if (segment.length) {
        segments.push(segment);
        segment = [];
      }
      return;
    }
    segment.push({ i, mean, n: p.n });
  });
  if (segment.length) segments.push(segment);

  const start = pts[0].from;
  const end = pts[pts.length - 1].to;
  const every = Math.max(1, Math.ceil(k / Math.max(2, Math.floor(width / 85))));

  return (
    <div ref={wrapRef}>
      <svg class="fb-svg" width={width} height={H} role="img" aria-label={`Average ${headline.key} over time`}>
        {ticks.map((v, i) => (
          <g key={`tick-${i}`}>
            <line x1={L} x2={width - R} y1={y(v)} y2={y(v)} stroke="rgba(255,255,255,.06)" />
            <text x={L - 8} y={y(v) + 4} text-anchor="end">
              {formatTick(v)}
            </text>
          </g>
        ))}
        {pts.map((p, i) => {
          const h = (p.n / maxN) * 46;
          return (
            <rect
              key={`bar-${i}`}
              x={x(i) - iw * 0.3}
              y={H - B - h}
              width={iw * 0.6}
              height={h}
              rx={3}
              fill="rgba(77,182,209,.2)"
            >
              <title>{`${p.n} answers`}</title>
            </rect>
          );
        })}
        {end > start &&
          releases.map((r, i) => {
            if (r.first_seen < start || r.first_seen > end) return null;
            const px = L + ((r.first_seen - start) / (end - start)) * (width - L - R);
            const atEnd = px > width - 90;
            return (
              <g key={`release-${r.release}-${i}`}>
                <line
                  x1={px}
                  x2={px}
                  y1={T - 6}
                  y2={H - B}
                  stroke="#9a7ae6"
                  stroke-dasharray="3 4"
                  opacity="0.7"
                />
                <text x={px + (atEnd ? -5 : 5)} y={T - 7} text-anchor={atEnd ? "end" : "start"} style={{ fill: "#9a7ae6" }}>
                  {r.release} released
                </text>
              </g>
            );
          })}
        {segments.map((seg, i) => (
          <polyline
            key={`line-${i}`}
            fill="none"
            stroke="#6b8afd"
            stroke-width="2.4"
            stroke-linejoin="round"
            stroke-linecap="round"
            points={seg.map((p) => `${x(p.i)},${y(p.mean)}`).join(" ")}
          />
        ))}
        {segments.map((seg, si) =>
          seg.map((p) => (
            <circle
              key={`point-${si}-${p.i}`}
              cx={x(p.i)}
              cy={y(p.mean)}
              r={4}
              stroke="#6b8afd"
              stroke-width="2"
              fill={p.n < 10 ? "#151a24" : "#6b8afd"}
            >
              <title>{`${p.mean.toFixed(1)} from ${p.n} answers`}</title>
            </circle>
          )),
        )}
        {pts.map((p, i) =>
          i % every ? null : (
            <text key={`x-${i}`} x={x(i)} y={H - 6} text-anchor="middle">
              {fmtDate(Math.round((p.from + p.to) / 2))}
            </text>
          ),
        )}
      </svg>
    </div>
  );
}

function QuestionCard(props: {
  q: FeedbackQuestionSummary;
  def: FeedbackQuestion | undefined;
  answers: Record<string, number>;
  onToggle: (key: string, bucket: number) => void;
}) {
  const { q, def, answers, onToggle } = props;
  const buckets = q.buckets || [];
  const answered = q.answered;
  const maxBucket = Math.max(0, ...buckets.map((b) => b.n));
  const selected = answers[q.key];
  const title = q.label || def?.label || humanizeKey(q.key);
  const range =
    def?.min !== undefined && def?.max !== undefined ? ` ${def.min}–${def.max}` : "";

  let big: ComponentChildren = null;
  let body: ComponentChildren = null;

  if (answered === 0) {
    body = <EmptyNote>No answers match these filters.</EmptyNote>;
  } else if (q.type === "int") {
    big = (
      <>
        {q.mean !== null && q.mean !== undefined ? q.mean.toFixed(1) : "–"}
        <small>{def?.max !== undefined ? `average of ${def.max}` : "average"}</small>
      </>
    );
    const ordered = def && def.max !== undefined && buckets.length > 0 && buckets.length <= 11
      ? [...buckets].reverse()
      : buckets;
    const topIndex = buckets.length - 1;
    body = (
      <div class="fb-bars">
        {ordered.map((b) => {
          const state = selected === b.i ? " on" : selected !== undefined ? " off" : "";
          const isMax = b.i === topIndex;
          const isMin = b.i === 0;
          return (
            <button
              key={b.i}
              type="button"
              class={`fb-bar${state}`}
              aria-pressed={selected === b.i}
              onClick={() => onToggle(q.key, b.i)}
            >
              <span>
                {b.label}
                {isMax && <span class="dim"> best</span>}
                {isMin && !isMax && <span class="dim"> worst</span>}
              </span>
              <span class="t">
                <i style={{ width: `${maxBucket ? (b.n / maxBucket) * 100 : 0}%` }} />
              </span>
              <span class="v">
                {pct(b.n, answered)}%<span>{b.n}</span>
              </span>
            </button>
          );
        })}
      </div>
    );
  } else if (q.type === "enum") {
    const top = buckets.reduce<FeedbackBucketCount | null>(
      (best, b) => (best === null || b.n > best.n ? b : best),
      null,
    );
    big = top ? (
      <>
        {pct(top.n, answered)}%<small>{top.label}</small>
      </>
    ) : null;
    body = (
      <div class="fb-bars">
        {buckets.map((b) => {
          const state = selected === b.i ? " on" : selected !== undefined ? " off" : "";
          return (
            <button
              key={b.i}
              type="button"
              class={`fb-bar${state}`}
              aria-pressed={selected === b.i}
              onClick={() => onToggle(q.key, b.i)}
            >
              <span>{b.label}</span>
              <span class="t">
                <i style={{ width: `${maxBucket ? (b.n / maxBucket) * 100 : 0}%` }} />
              </span>
              <span class="v">
                {pct(b.n, answered)}%<span>{b.n}</span>
              </span>
            </button>
          );
        })}
      </div>
    );
  } else if (q.type === "bool") {
    const yes = buckets.find((b) => b.i === 1)?.n ?? 0;
    const no = buckets.find((b) => b.i === 0)?.n ?? 0;
    const yesPct = q.yes_pct !== null && q.yes_pct !== undefined ? q.yes_pct : answered ? (yes / answered) * 100 : 0;
    const yesState = selected === 1 ? " on" : selected !== undefined ? " off" : "";
    const noState = selected === 0 ? " on" : selected !== undefined ? " off" : "";
    big = (
      <>
        {fmtPctValue(yesPct)}
        <small>said yes</small>
      </>
    );
    body = (
      <div class="fb-split">
        <button
          type="button"
          class={yesState.trim()}
          aria-pressed={selected === 1}
          style={{ flex: String(Math.max(yes, 0.01)), background: "var(--green)" }}
          onClick={() => onToggle(q.key, 1)}
        >
          Yes {yes}
        </button>
        <button
          type="button"
          class={noState.trim()}
          aria-pressed={selected === 0}
          style={{ flex: String(Math.max(no, 0.01)), background: "#8b95b5" }}
          onClick={() => onToggle(q.key, 0)}
        >
          No {no}
        </button>
      </div>
    );
  } else if (q.type === "float") {
    big = (
      <>
        {meanText(q.median)}
        <small>{def?.max !== undefined ? `median of ${def.max}` : "median"}</small>
      </>
    );
    body = (
      <>
        <div class="fb-hist">
          {buckets.map((b) => {
            const state = selected === b.i ? " on" : selected !== undefined ? " off" : "";
            const height = maxBucket ? (b.n / maxBucket) * 88 : 0;
            return (
              <button
                key={b.i}
                type="button"
                class={`fb-col${state}`}
                aria-pressed={selected === b.i}
                aria-label={`${b.label}: ${b.n} answers`}
                title={`${b.label}: ${b.n}`}
                onClick={() => onToggle(q.key, b.i)}
              >
                <i style={{ height: `${height}px` }} />
                {b.i}
              </button>
            );
          })}
        </div>
        {q.p10 !== null && q.p10 !== undefined && q.p90 !== null && q.p90 !== undefined && (
          <div class="small muted" style={{ marginTop: "8px" }}>
            Most answers fall between <b style={{ color: "var(--text)" }}>{q.p10.toFixed(1)}</b> and{" "}
            <b style={{ color: "var(--text)" }}>{q.p90.toFixed(1)}</b>
          </div>
        )}
      </>
    );
  }

  return (
    <section class="card fb-q">
      <div class="card-h">
        <div class="grow">
          <h2 class="card-title">{title}</h2>
          <div class="card-sub mono">
            {q.key} · {q.type}
            {range}
          </div>
        </div>
        <div class="fb-big">{big}</div>
      </div>
      <div class="fb-body">{body}</div>
      <div class="card-foot">
        {plural(answered, "answer")} · {plural(q.skipped, "skipped")}
      </div>
    </section>
  );
}

export interface FeedbackScreenProps {
  game: NavGame;
  server: string;
  tick: number;
  now: number;
  canModerate: boolean;
  selectedId: string;
  onSelect: (id: string) => void;
}

export function FeedbackScreen(props: FeedbackScreenProps) {
  const { game, server, tick } = props;
  const gameId = game.game_id;

  const [formId, setFormId] = useState("");
  const [version, setVersion] = useState<number | null>(null);
  const [range, setRange] = useState<Range>("30d");
  const [activity, setActivity] = useState("");
  const [release, setRelease] = useState("");
  const [platform, setPlatform] = useState("");
  const [answers, setAnswers] = useState<Record<string, number>>({});
  const [by, setBy] = useState<BreakdownDim>("activity");

  const formsRes = useLoad(() => api.getFeedbackForms(gameId), [gameId, tick]);
  const forms = formsRes.data?.forms || [];

  // Default to the first form's current version, and keep the selection valid.
  useEffect(() => {
    if (forms.length === 0) return;
    const currentForm = forms.find((f) => f.id === formId);
    if (!currentForm) {
      const first = forms[0];
      const v = currentVersion(first);
      setFormId(first.id);
      setVersion(v ? v.version : null);
      setAnswers({});
      return;
    }
    if (version === null || !currentForm.versions.some((v) => v.version === version)) {
      const v = currentVersion(currentForm);
      setVersion(v ? v.version : null);
      setAnswers({});
    }
  }, [formsRes.data, formId, version]);

  const selectedForm = forms.find((f) => f.id === formId) || null;
  const selectedVersion = selectedForm
    ? selectedForm.versions.find((v) => v.version === version) || null
    : null;
  const def = definitionOf(selectedVersion);

  const answersKey = useMemo(
    () =>
      JSON.stringify(
        Object.entries(answers).sort(([a], [b]) => a.localeCompare(b)),
      ),
    [answers],
  );

  const summaryRes = useLoad<FeedbackSummaryResponse | null>(
    () => {
      if (!formId || version === null) return Promise.resolve(null);
      return api.getFeedbackSummary(gameId, {
        form: formId,
        version,
        range,
        server,
        activity,
        release,
        platform,
        answers,
      });
    },
    [gameId, formId, version, range, server, activity, release, platform, answersKey, tick],
  );

  const summaryData =
    summaryRes.data && summaryRes.data.form === formId && summaryRes.data.version === version
      ? summaryRes.data
      : null;

  const makeVersion = (n: number) => {
    setVersion(n);
    setAnswers({});
  };

  const changeForm = (id: string) => {
    const next = forms.find((f) => f.id === id);
    if (!next) return;
    const v = currentVersion(next);
    setFormId(next.id);
    setVersion(v ? v.version : null);
    setAnswers({});
  };

  const toggleAnswer = (key: string, bucket: number) => {
    setAnswers((prev) => {
      const next = { ...prev };
      if (next[key] === bucket) delete next[key];
      else next[key] = bucket;
      return next;
    });
  };

  const clearAnswer = (key: string) => {
    setAnswers((prev) => {
      const next = { ...prev };
      delete next[key];
      return next;
    });
  };

  const toggleContext = (dim: BreakdownDim, key: string) => {
    if (dim === "activity") setActivity((v) => (v === key ? "" : key));
    else if (dim === "release") setRelease((v) => (v === key ? "" : key));
    else setPlatform((v) => (v === key ? "" : key));
  };

  const formsError = formsRes.error && !formsRes.data ? apiErrorMessage(formsRes.error) : "";
  const summaryError = summaryRes.error && !summaryData ? apiErrorMessage(summaryRes.error) : "";
  const refreshError = summaryRes.error && summaryData ? apiErrorMessage(summaryRes.error) : "";

  const formDef = def;
  const questionByKey = new Map<string, FeedbackQuestion>(
    (formDef?.questions || []).map((q) => [q.key, q]),
  );
  const questionOrder = new Map<string, number>(
    (formDef?.questions || []).map((q, i) => [q.key, i]),
  );
  const answerEntries = Object.entries(answers).sort(
    ([a], [b]) => (questionOrder.get(a) ?? 999) - (questionOrder.get(b) ?? 999),
  );
  const hasAnswerFilters = answerEntries.length > 0;
  const hasContextFilters = !!(activity || release || platform);
  const hasFilters = hasAnswerFilters || hasContextFilters;

  const summaryQuestionByKey = new Map<string, FeedbackQuestionSummary>(
    (summaryData?.questions || []).map((q) => [q.key, q]),
  );

  const facets = summaryData?.facets;
  const activityLabels = new Map<string, string>();
  for (const row of summaryData?.breakdown?.activity || []) {
    if (row.key) activityLabels.set(row.key, row.label || row.key);
  }
  const activityOptions = withSelected(facets?.activity || [], activity);
  const releaseOptions = withSelected(facets?.release || [], release);
  const platformOptions = withSelected(facets?.platform || [], platform);

  const versionOptions = selectedForm
    ? [...selectedForm.versions].sort((a, b) => b.version - a.version)
    : [];

  const noResponsesYet =
    !!summaryData &&
    summaryData.kpis.responses === 0 &&
    summaryData.kpis.responses_unfiltered === 0 &&
    !hasFilters;
  const noMatch = !!summaryData && summaryData.kpis.responses === 0 && hasFilters && !noResponsesYet;

  const snippet = selectedForm && def ? feedbackSnippet(selectedForm.id, def) : "";
  const formTitle = formDef?.label || (selectedForm ? formLabelOf(selectedForm) : "");

  const headline = summaryData?.kpis.headline || null;
  const hasHeadline = !!(headline && summaryData?.trend && summaryData?.breakdown);
  const headlineDef = headline ? questionByKey.get(headline.key) : undefined;
  const scaleMin = headline?.min ?? headlineDef?.min ?? 0;
  let scaleMax = headline?.max ?? headlineDef?.max ?? scaleMin + 1;
  if (!(scaleMax > scaleMin)) scaleMax = scaleMin + 1;

  const rangeText = rangeLabel(range);

  return (
    <div class="view">
      {formsError ? (
        <ErrorNotice message={formsError} onRetry={formsRes.reload} />
      ) : !formsRes.data ? (
        <Card>
          <Loading label="Loading feedback forms…" />
        </Card>
      ) : forms.length === 0 ? (
        <Card>
          <EmptyState
            icon="message"
            title="No feedback forms"
            text="This game has not declared a feedback form yet."
          />
        </Card>
      ) : !selectedForm || !selectedVersion || !def ? (
        <Card>
          <Loading label="Loading feedback…" />
        </Card>
      ) : (
        <>
          <Card className="fb-scope">
            <div class="fb-filters">
              <label>
                <span class="filter-label">Form</span>
                <span class="inline-select">
                  <select value={formId} onChange={(e) => changeForm(e.currentTarget.value)}>
                    {forms.map((f) => (
                      <option key={f.id} value={f.id}>
                        {formLabelOf(f)}
                      </option>
                    ))}
                  </select>
                </span>
              </label>
              <label>
                <span class="filter-label">Version</span>
                <span class="inline-select">
                  <select value={version ?? ""} onChange={(e) => makeVersion(Number(e.currentTarget.value))}>
                    {versionOptions.map((v) => (
                      <option key={v.version} value={v.version}>
                        v{v.version} · {v.current ? "current" : "older builds"}
                      </option>
                    ))}
                  </select>
                </span>
              </label>
              <label>
                <span class="filter-label">{ACTIVITY_LABEL}</span>
                <span class="inline-select">
                  <select value={activity} onChange={(e) => setActivity(e.currentTarget.value)}>
                    <option value="">{allActivityLabel()}</option>
                    {activityOptions.map((a) => (
                      <option key={a} value={a}>
                        {activityLabels.get(a) || humanizeId(a)}
                      </option>
                    ))}
                  </select>
                </span>
              </label>
              <label>
                <span class="filter-label">Release</span>
                <span class="inline-select">
                  <select value={release} onChange={(e) => setRelease(e.currentTarget.value)}>
                    <option value="">All releases</option>
                    {releaseOptions.map((r) => (
                      <option key={r} value={r}>
                        {r}
                      </option>
                    ))}
                  </select>
                </span>
              </label>
              <label>
                <span class="filter-label">Platform</span>
                <span class="inline-select">
                  <select value={platform} onChange={(e) => setPlatform(e.currentTarget.value)}>
                    <option value="">All platforms</option>
                    {platformOptions.map((p) => (
                      <option key={p} value={p}>
                        {p}
                      </option>
                    ))}
                  </select>
                </span>
              </label>
              <div class="grow" />
              <Segmented<Range>
                ariaLabel="Feedback range"
                value={range}
                onChange={setRange}
                options={RANGES.map((r) => ({ value: r.value, label: r.label }))}
              />
            </div>

            {hasAnswerFilters && (
              <div class="fb-chips">
                <span>Only players who answered</span>
                {answerEntries.map(([key, bucket]) => {
                  const question = questionByKey.get(key);
                  const questionSummary = summaryQuestionByKey.get(key);
                  const label = question?.label || questionSummary?.label || humanizeKey(key);
                  const bucketLabel =
                    questionSummary?.buckets?.find((b) => b.i === bucket)?.label ?? `#${bucket}`;
                  return (
                    <button
                      key={key}
                      type="button"
                      class="fb-chip"
                      aria-label={`Remove filter ${label}`}
                      onClick={() => clearAnswer(key)}
                    >
                      {label} <b>{bucketLabel}</b>
                      <Icon name="x" />
                    </button>
                  );
                })}
                <Button variant="ghost" size="sm" onClick={() => setAnswers({})}>
                  Clear
                </Button>
              </div>
            )}
            {!selectedVersion.current && (
              <div class="small muted">
                v{selectedVersion.version} is not the current version. Its results are kept separate and are never
                merged with the current version.
              </div>
            )}
          </Card>

          {summaryError ? (
            <ErrorNotice message={summaryError} onRetry={summaryRes.reload} />
          ) : !summaryData ? (
            <Card>
              <Loading label="Loading feedback…" />
            </Card>
          ) : noResponsesYet ? (
            <Card>
              <EmptyState
                icon="message"
                title="No feedback yet"
                text={
                  <>
                    {game.display_name || game.game_id} declares the <b>{formTitle}</b> form with{" "}
                    {plural(def.questions.length, "question")}. Responses appear here as soon as the game sends one.
                  </>
                }
              >
                <pre class="fb-code">{snippet}</pre>
              </EmptyState>
            </Card>
          ) : (
            <>
              {refreshError && (
                <ErrorNotice title="Refresh failed" message={refreshError} onRetry={summaryRes.reload} />
              )}
              {(summaryData.truncated || summaryData.truncated_previous) && (
                <div class="notice warn" role="status">
                  <Icon name="info" />
                  <div class="grow">
                    <div class="notice-title">Truncated data</div>
                    <div class="notice-text">
                      {summaryData.truncated && summaryData.truncated_previous
                        ? "Numbers cover the newest 50,000 responses in the current and previous periods."
                        : summaryData.truncated
                          ? "Numbers cover the newest 50,000 responses in this range."
                          : "The previous period covers the newest 50,000 responses, so the comparison is hidden."}
                    </div>
                  </div>
                </div>
              )}
              {noMatch && (
                <div class="notice info" role="status">
                  <Icon name="info" />
                  <div class="grow">
                    <div class="notice-title">No responses match these filters</div>
                    <div class="notice-text">Try clearing a filter or widening the range.</div>
                  </div>
                </div>
              )}

              <div class={`kpis ${hasHeadline ? "kpis-4" : "kpis-3"}`}>
                <div class="kpi">
                  <div class="kpi-top">Responses</div>
                  <div class="kpi-num">{fmtNum(summaryData.kpis.responses)}</div>
                  <div class="kpi-sub">
                    {hasAnswerFilters
                      ? `of ${fmtNum(summaryData.kpis.responses_unfiltered)} before answer filters`
                      : `in the last ${rangeText}`}
                  </div>
                </div>
                <div class="kpi">
                  <div class="kpi-top">Response rate</div>
                  <div class="kpi-num">
                    {summaryData.kpis.prompts > 0 ? (
                      <>
                        {pct(summaryData.kpis.prompts_answered, summaryData.kpis.prompts)}
                        <small>%</small>
                      </>
                    ) : (
                      "–"
                    )}
                  </div>
                  <div class="kpi-sub">
                    {summaryData.kpis.prompts > 0
                      ? `form shown ${fmtNum(summaryData.kpis.prompts)} times`
                      : "The game doesn't report when it shows this form"}
                  </div>
                </div>
                {hasHeadline && headline && (
                  <div class="kpi">
                    <div class="kpi-top">
                      Average {lowerFirst(humanizeKey(headline.key))}
                      <Pill tone="neutral" tiny title='Chosen by the game with "headline"'>
                        Headline
                      </Pill>
                    </div>
                    <div class="kpi-row">
                      <div class="kpi-num">
                        {meanText(headline.mean)}
                        {headline.mean !== null && headline.max !== null && <small>/ {headline.max}</small>}
                      </div>
                      <Delta delta={headline.delta} />
                    </div>
                    <div class="kpi-sub">
                      {headline.delta !== null && headline.delta !== undefined
                        ? `vs previous ${rangeText}`
                        : summaryData.kpis.responses < MIN_N
                          ? "Too few responses to compare"
                          : summaryData.truncated || summaryData.truncated_previous
                            ? "Not compared while truncated"
                            : "No earlier period to compare"}
                    </div>
                  </div>
                )}
                <div class="kpi">
                  <div class="kpi-top">Comments to review</div>
                  <div class="kpi-num">{fmtNum(summaryData.kpis.to_review)}</div>
                  <div class="kpi-sub">{plural(summaryData.kpis.comments, "comment")} in total</div>
                </div>
              </div>

              {hasHeadline && headline && summaryData.trend && summaryData.breakdown && (
                <div class="grid-main">
                  <Card
                    title={`${humanizeKey(headline.key)} over time`}
                    sub="Line is the average, bars are the number of answers. Hollow points have fewer than 10."
                  >
                    <TrendChart
                      trend={summaryData.trend}
                      headline={headline}
                      min={scaleMin}
                      max={scaleMax}
                      releases={summaryData.releases || []}
                    />
                  </Card>
                  <Card
                    title={`${humanizeKey(headline.key)} by`}
                    actions={
                      <Segmented<BreakdownDim>
                        ariaLabel="Break down by"
                        value={by}
                        onChange={setBy}
                        options={[
                          { value: "activity", label: ACTIVITY_LABEL },
                          { value: "release", label: "Release" },
                          { value: "platform", label: "Platform" },
                        ]}
                      />
                    }
                  >
                    <BreakdownBars
                      rows={
                        by === "activity"
                          ? summaryData.breakdown.activity
                          : by === "release"
                            ? summaryData.breakdown.release
                            : summaryData.breakdown.platform
                      }
                      min={scaleMin}
                      max={scaleMax}
                      selected={by === "activity" ? activity : by === "release" ? release : platform}
                      onSelect={(key) => toggleContext(by, key)}
                    />
                  </Card>
                </div>
              )}

              <div class="fb-qgrid">
                {(summaryData.questions || [])
                  .filter((q) => q.type !== "string")
                  .map((q) => (
                    <QuestionCard
                      key={q.key}
                      q={q}
                      def={questionByKey.get(q.key)}
                      answers={answers}
                      onToggle={toggleAnswer}
                    />
                  ))}
              </div>

              <FeedbackResponses
                gameId={gameId}
                server={server}
                tick={tick}
                now={props.now}
                canModerate={props.canModerate}
                selectedId={props.selectedId}
                onSelect={props.onSelect}
                form={formId}
                version={version ?? selectedVersion.version}
                range={range}
                activity={activity}
                release={release}
                platform={platform}
                answers={answers}
                def={def}
                formTitle={formTitle}
              />
            </>
          )}
        </>
      )}
    </div>
  );
}

function BreakdownBars(props: {
  rows: FeedbackBreakdownRow[];
  min: number;
  max: number;
  selected: string;
  onSelect: (key: string) => void;
}) {
  const { rows, min, max, selected, onSelect } = props;
  const span = max > min ? max - min : 1;
  const threshold = min + span * 0.625;
  const visible = rows.filter((r) => r.n > 0 && r.mean !== null && r.mean !== undefined);
  if (visible.length === 0) return <EmptyNote>No answers match these filters.</EmptyNote>;
  return (
    <div class="fb-bars">
      {visible.map((r) => {
        const mean = r.mean as number;
        const width = Math.max(0, Math.min(100, ((mean - min) / span) * 100));
        const color = mean < threshold ? "var(--orange)" : "var(--green)";
        return (
          <button
            key={r.key}
            type="button"
            class={`fb-bar${selected === r.key ? " on" : ""}`}
            aria-pressed={selected === r.key}
            onClick={() => onSelect(r.key)}
          >
            <span>{r.label || humanizeId(r.key)}</span>
            <span class="t">
              <i style={{ width: `${width}%`, background: color }} />
            </span>
            <span class="v">
              {mean.toFixed(1)}
              <span>n={r.n}</span>
            </span>
          </button>
        );
      })}
    </div>
  );
}
