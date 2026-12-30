import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import { api, apiErrorMessage, errorStatus } from "../api";
import type {
  FeedbackFormDefinition,
  FeedbackQuestion,
  FeedbackResponseDetailResponse,
  FeedbackResponseItem,
  FeedbackResponsesResponse,
} from "../api";
import { Button, Card, EmptyNote, ErrorNotice, Loading, Pill, Segmented, useLoad } from "../ui";
import { Icon } from "../icons";
import { fmtAgo, fmtDateTime, fmtNum } from "../format";

const PAGE_LIMIT = 20;
const SEARCH_DEBOUNCE_MS = 250;
const TOAST_MS = 2600;

type ListMode = "comments" | "all";

interface ListState {
  filterKey: string;
  pages: FeedbackResponseItem[][];
  nextCursor: string | null;
  total: number;
  loaded: boolean;
  error: Error | null;
  refreshing: boolean;
}

const EMPTY_LIST: ListState = {
  filterKey: "",
  pages: [],
  nextCursor: null,
  total: 0,
  loaded: false,
  error: null,
  refreshing: false,
};

function answersKeyOf(answers: Record<string, number>): string {
  return JSON.stringify(
    Object.entries(answers).sort(([a], [b]) => a.localeCompare(b)),
  );
}

function stringQuestions(def: FeedbackFormDefinition): FeedbackQuestion[] {
  return (def.questions || []).filter((q) => q.type === "string");
}

function commentTexts(r: FeedbackResponseItem, def: FeedbackFormDefinition): string[] {
  const questions = stringQuestions(def);
  const keys = questions.length
    ? questions.map((q) => q.key)
    : Object.keys(r.answers || {}).filter((k) => typeof r.answers[k] === "string");
  const out: string[] = [];
  for (const key of keys) {
    const value = r.answers?.[key];
    if (typeof value === "string" && value.trim() !== "") out.push(value);
  }
  return out;
}

function headlineQuestion(def: FeedbackFormDefinition): FeedbackQuestion | null {
  if (!def.headline) return null;
  return (def.questions || []).find((q) => q.key === def.headline) || null;
}

function scoreMeta(r: FeedbackResponseItem, q: FeedbackQuestion | null): { text: string; cls: string } {
  if (!q) return { text: "–", cls: "na" };
  const raw = r.answers?.[q.key];
  if (typeof raw !== "number" || !isFinite(raw)) return { text: "–", cls: "na" };
  const min = q.min ?? 0;
  const max = q.max ?? min + 1;
  const span = max > min ? max - min : 1;
  const ratio = (raw - min) / span;
  const cls = ratio < 0.5 ? "lo" : ratio < 0.75 ? "mid" : "hi";
  const text = q.type === "float" ? (Math.round(raw * 10) / 10).toString() : String(Math.round(raw));
  return { text, cls };
}

function answerValue(q: FeedbackQuestion, r: FeedbackResponseItem) {
  const value = r.answers?.[q.key];
  if (value === undefined || value === null) return <span class="dim">Skipped</span>;
  if (q.type === "bool") return typeof value === "boolean" ? (value ? "Yes" : "No") : String(value);
  if (q.type === "int" || q.type === "float") {
    const text = String(value);
    return (
      <>
        {text}
        {typeof q.max === "number" && <span class="dim"> / {q.max}</span>}
      </>
    );
  }
  return String(value);
}

function mergeRefresh(
  prev: ListState,
  key: string,
  fresh: FeedbackResponseItem[],
  nextCursorRes: string | null,
  totalRes: number,
): ListState {
  if (prev.filterKey !== key) return prev;
  if (prev.pages.length === 0) {
    return {
      filterKey: key,
      pages: [fresh],
      nextCursor: nextCursorRes,
      total: totalRes,
      loaded: true,
      error: null,
      refreshing: false,
    };
  }
  const oldFlat = prev.pages.flat();
  const oldById = new Map(oldFlat.map((r) => [r.id, r]));
  const freshById = new Map(fresh.map((r) => [r.id, r]));
  const freshIds = new Set(fresh.map((r) => r.id));
  const brandNew = fresh.filter((r) => !oldById.has(r.id));
  const freshExisting = fresh.filter((r) => oldById.has(r.id));
  const oldPage0 = prev.pages[0] || [];
  const keptOldPage0 = oldPage0.filter((r) => !freshIds.has(r.id));
  const page0 = [...brandNew, ...freshExisting, ...keptOldPage0];
  const later = prev.pages
    .slice(1)
    .map((page) => page.filter((r) => !freshIds.has(r.id)).map((r) => freshById.get(r.id) ?? r));
  return {
    filterKey: key,
    pages: [page0, ...later],
    nextCursor: prev.pages.length > 1 ? prev.nextCursor : nextCursorRes,
    total: totalRes,
    loaded: true,
    error: null,
    refreshing: false,
  };
}

function StatusPill({ r }: { r: FeedbackResponseItem }) {
  if (!r.has_comment) return null;
  return r.reviewed_at ? (
    <Pill tone="neutral" tiny>
      Reviewed
    </Pill>
  ) : (
    <Pill tone="pink" tiny>
      New
    </Pill>
  );
}

export interface FeedbackResponsesProps {
  gameId: string;
  server: string;
  tick: number;
  now: number;
  canModerate: boolean;
  selectedId: string;
  onSelect: (id: string) => void;
  form: string;
  version: number;
  range: string;
  activity: string;
  release: string;
  platform: string;
  answers: Record<string, number>;
  def: FeedbackFormDefinition;
  formTitle: string;
}

export function FeedbackResponses(props: FeedbackResponsesProps) {
  const {
    gameId,
    server,
    tick,
    now,
    canModerate,
    selectedId,
    onSelect,
    form,
    version,
    range,
    activity,
    release,
    platform,
    answers,
    def,
    formTitle,
  } = props;

  const [mode, setMode] = useState<ListMode>("comments");
  const [toReview, setToReview] = useState(false);
  const [searchInput, setSearchInput] = useState("");
  const [q, setQ] = useState("");
  const [refreshNonce, setRefreshNonce] = useState(0);
  const [detailNonce, setDetailNonce] = useState(0);
  const [loadingMore, setLoadingMore] = useState(false);
  const [list, setList] = useState<ListState>(EMPTY_LIST);
  const [actionError, setActionError] = useState("");
  const [busy, setBusy] = useState<"" | "review" | "delete">("");
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [toast, setToast] = useState("");
  const [localResp, setLocalResp] = useState<FeedbackResponseItem | null>(null);
  const toastTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);

  // Debounce search by 250 ms.
  useEffect(() => {
    const id = setTimeout(() => setQ(searchInput.trim()), SEARCH_DEBOUNCE_MS);
    return () => clearTimeout(id);
  }, [searchInput]);

  const answersKey = useMemo(() => answersKeyOf(answers), [answers]);
  const comments = mode === "comments";
  const filterKey = JSON.stringify([
    gameId,
    form,
    version,
    range,
    server,
    activity,
    release,
    platform,
    answersKey,
    comments,
    toReview,
    q,
  ]);
  const currentKeyRef = useRef(filterKey);
  currentKeyRef.current = filterKey;

  const queryOptions = useMemo(
    () => ({
      form,
      version,
      range,
      server,
      activity,
      release,
      platform,
      answers,
      comments,
      to_review: toReview,
      q,
      limit: PAGE_LIMIT,
    }),
    [form, version, range, server, activity, release, platform, answers, comments, toReview, q],
  );
  const queryOptionsRef = useRef(queryOptions);
  queryOptionsRef.current = queryOptions;

  // Page 1 load for a new filter, or a background refresh of page 1 for the
  // current filter (merging by id and keeping loaded later pages).
  useEffect(() => {
    const key = filterKey;
    let cancelled = false;
    setList((prev) =>
      prev.filterKey === key
        ? { ...prev, error: null, refreshing: true }
        : { ...EMPTY_LIST, filterKey: key, refreshing: true },
    );
    api.getFeedbackResponses(gameId, queryOptionsRef.current).then(
      (res: FeedbackResponsesResponse) => {
        if (cancelled || currentKeyRef.current !== key) return;
        setList((prev) => mergeRefresh(prev, key, res.responses || [], res.next_cursor, res.total));
      },
      (err: unknown) => {
        if (cancelled || currentKeyRef.current !== key) return;
        if (errorStatus(err) === 401) return;
        const error = err instanceof Error ? err : new Error(String(err));
        setList((prev) => (prev.filterKey === key ? { ...prev, loaded: true, refreshing: false, error } : prev));
      },
    );
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [filterKey, tick, refreshNonce]);

  // Clear selection-scoped confirmation and errors when another response is opened.
  useEffect(() => {
    setConfirmDelete(false);
    setActionError("");
    setLocalResp(null);
  }, [selectedId]);

  useEffect(() => {
    return () => {
      if (toastTimer.current) clearTimeout(toastTimer.current);
    };
  }, []);

  useEffect(() => {
    if (!confirmDelete) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && busy !== "delete") setConfirmDelete(false);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [confirmDelete, busy]);

  const showToast = (text: string) => {
    setToast(text);
    if (toastTimer.current) clearTimeout(toastTimer.current);
    toastTimer.current = setTimeout(() => setToast(""), TOAST_MS);
  };

  const retryList = () => setRefreshNonce((n) => n + 1);

  const loadMore = async () => {
    const key = filterKey;
    const cursor = list.nextCursor;
    if (!cursor || loadingMore) return;
    setLoadingMore(true);
    try {
      const res = await api.getFeedbackResponses(gameId, { ...queryOptionsRef.current, cursor });
      if (currentKeyRef.current !== key) return;
      setList((prev) => {
        if (prev.filterKey !== key) return prev;
        const seen = new Set(prev.pages.flat().map((r) => r.id));
        const fresh = (res.responses || []).filter((r) => !seen.has(r.id));
        return {
          ...prev,
          pages: [...prev.pages, fresh],
          nextCursor: res.next_cursor,
          total: res.total,
          loaded: true,
          error: null,
        };
      });
    } catch (err) {
      if (currentKeyRef.current !== key) return;
      if (errorStatus(err) === 401) return;
      const error = err instanceof Error ? err : new Error(String(err));
      setList((prev) => (prev.filterKey === key ? { ...prev, error } : prev));
    } finally {
      setLoadingMore(false);
    }
  };

  const rows = useMemo(() => list.pages.flat(), [list.pages]);
  const listKeyMatches = list.filterKey === filterKey;

  const detail = useLoad<FeedbackResponseDetailResponse | null>(
    () => (selectedId ? api.getFeedbackResponse(gameId, selectedId) : Promise.resolve(null)),
    [gameId, selectedId, tick, detailNonce],
  );

  // Clear the local optimistic patch once a fresh detail response arrives.
  useEffect(() => {
    setLocalResp(null);
  }, [detail.data]);

  const selectedNum = Number(selectedId);
  const fetched =
    detail.data && detail.data.response && detail.data.response.id === selectedNum
      ? detail.data.response
      : null;
  const response = localResp && localResp.id === selectedNum ? localResp : fetched;

  const patchRow = (id: number, patch: Partial<FeedbackResponseItem>) => {
    setList((prev) => ({
      ...prev,
      pages: prev.pages.map((page) => page.map((r) => (r.id === id ? { ...r, ...patch } : r))),
    }));
  };

  const removeRow = (id: number) => {
    setList((prev) => ({
      ...prev,
      pages: prev.pages.map((page) => page.filter((r) => r.id !== id)),
      total: Math.max(0, prev.total - 1),
    }));
  };

  const toggleReview = async (r: FeedbackResponseItem) => {
    const next = !r.reviewed_at;
    setBusy("review");
    setActionError("");
    try {
      await api.setFeedbackReviewed(gameId, r.id, next);
      const patch: Partial<FeedbackResponseItem> = {
        reviewed_at: next ? Date.now() : null,
        reviewed_by: next ? r.reviewed_by : "",
      };
      patchRow(r.id, patch);
      setLocalResp({ ...r, ...patch });
      showToast(next ? "Marked as reviewed" : "Marked as new");
      setRefreshNonce((n) => n + 1);
      setDetailNonce((n) => n + 1);
    } catch (err) {
      if (errorStatus(err) === 401) return;
      setActionError(apiErrorMessage(err));
    } finally {
      setBusy("");
    }
  };

  const confirmDeleteResponse = async (r: FeedbackResponseItem) => {
    setBusy("delete");
    setActionError("");
    try {
      await api.deleteFeedbackResponse(gameId, r.id);
      setConfirmDelete(false);
      removeRow(r.id);
      setLocalResp(null);
      onSelect("");
      showToast("Response deleted");
      setRefreshNonce((n) => n + 1);
    } catch (err) {
      if (errorStatus(err) === 401) return;
      setActionError(apiErrorMessage(err));
    } finally {
      setBusy("");
    }
  };

  const headline = headlineQuestion(def);

  const listError = list.error && listKeyMatches ? list.error : null;
  const initialLoading = !listKeyMatches || !list.loaded;

  const detailError =
    selectedId && detail.error && !response && !detail.loading
      ? apiErrorMessage(detail.error)
      : "";

  return (
    <>
      <Card>
        <div class="fb-tools">
          <div class="grow">
            <h2 class="card-title">
              Responses <span class="counter">{fmtNum(listKeyMatches ? list.total : 0)}</span>
            </h2>
          </div>
          <Segmented<ListMode>
            ariaLabel="Which responses"
            value={mode}
            onChange={setMode}
            options={[
              { value: "comments", label: "With comments" },
              { value: "all", label: "All" },
            ]}
          />
          <Button
            size="sm"
            variant={toReview ? "primary" : "default"}
            aria-pressed={toReview}
            onClick={() => setToReview((v) => !v)}
          >
            To review
          </Button>
          <input
            class="fb-search"
            type="search"
            placeholder="Search comments"
            aria-label="Search comments"
            value={searchInput}
            onInput={(e) => setSearchInput(e.currentTarget.value)}
          />
        </div>
      </Card>

      {listError && !initialLoading && (
        <ErrorNotice title="Refresh failed" message={apiErrorMessage(listError)} onRetry={retryList} />
      )}

      <div class="fb-list">
        <div>
          {initialLoading ? (
            listError ? (
              <ErrorNotice message={apiErrorMessage(listError)} onRetry={retryList} />
            ) : (
              <Card>
                <Loading label="Loading responses…" />
              </Card>
            )
          ) : rows.length === 0 ? (
            <Card>
              <EmptyNote>
                No responses match these filters. Try clearing a filter or widening the range.
              </EmptyNote>
            </Card>
          ) : (
            <div class="issue-list">
              {rows.map((r) => {
                const selected = String(r.id) === selectedId;
                const commentsList = commentTexts(r, def);
                const quote = commentsList[0] || "";
                const score = scoreMeta(r, headline);
                return (
                  <button
                    key={r.id}
                    type="button"
                    class={`issue fb-item${selected ? " sel" : ""}`}
                    aria-pressed={selected}
                    onClick={() => onSelect(String(r.id))}
                  >
                    <span class={`fb-score ${score.cls}`} title={headline ? `${headline.label || headline.key}: ${score.text}` : "No score"}>
                      {score.text}
                    </span>
                    <span class="grow">
                      <span class={`fb-quote${quote ? "" : " none"}`}>
                        {quote || "No comment"}
                      </span>
                      <span class="fb-tags">
                        <StatusPill r={r} />
                        {r.activity && <span>{r.activity}</span>}
                        {r.platform && <span>{r.platform}</span>}
                        {r.release && <span class="rel-tag">{r.release}</span>}
                        <span class="dim">v{r.version}</span>
                        <span class="dim" title={fmtDateTime(r.occurred_at)}>
                          {fmtAgo(r.occurred_at, now)}
                        </span>
                      </span>
                    </span>
                  </button>
                );
              })}
              {list.nextCursor && (
                <Button loading={loadingMore} onClick={() => void loadMore()}>
                  Show more
                  {list.total > rows.length ? ` (${fmtNum(list.total - rows.length)} left)` : ""}
                </Button>
              )}
            </div>
          )}
        </div>

        <section class="card fb-detail">
          {!selectedId ? (
            <EmptyNote>Select a response to see all its answers.</EmptyNote>
          ) : detailError ? (
            <ErrorNotice message={detailError} onRetry={detail.reload} />
          ) : !response ? (
            <Loading label="Loading response…" />
          ) : (
            <>
              <div class="card-h">
                <div class="grow">
                  <h2 class="card-title">
                    Response <StatusPill r={response} />
                  </h2>
                  <div class="card-sub">
                    <span title={fmtDateTime(response.occurred_at)}>{fmtDateTime(response.occurred_at)}</span>
                    {" · "}
                    {fmtAgo(response.occurred_at, now)}
                  </div>
                </div>
              </div>

              {commentTexts(response, def).map((text, i) => (
                <div
                  key={i}
                  class="fb-full"
                  style={i > 0 ? { marginTop: "8px" } : undefined}
                >
                  {text}
                </div>
              ))}

              <div class="detail-section">
                <div class="subh">Answers</div>
                <div class="facts">
                  {(def.questions || [])
                    .filter((q) => q.type !== "string")
                    .map((q) => (
                      <div class="fact" key={q.key}>
                        <span>{q.label || q.key}</span>
                        <b>{answerValue(q, response)}</b>
                      </div>
                    ))}
                </div>
              </div>

              <div class="detail-section">
                <div class="subh">What they had just played</div>
                <div class="facts">
                  <div class="fact">
                    <span>Form</span>
                    <b>
                      {formTitle} <span class="dim">· v{response.version}</span>
                    </b>
                  </div>
                  <div class="fact">
                    <span>Activity</span>
                    <b>{response.activity || "—"}</b>
                  </div>
                  {response.release && (
                    <div class="fact">
                      <span>Release</span>
                      <b>{response.release}</b>
                    </div>
                  )}
                  {response.platform && (
                    <div class="fact">
                      <span>Platform</span>
                      <b>{response.platform}</b>
                    </div>
                  )}
                  {response.room_id && (
                    <div class="fact">
                      <span>Room</span>
                      <b class="mono">{response.room_id}</b>
                    </div>
                  )}
                  {response.match_id && (
                    <div class="fact">
                      <span>Match</span>
                      <b class="mono">{response.match_id}</b>
                    </div>
                  )}
                  {response.round !== null && response.round !== undefined && (
                    <div class="fact">
                      <span>Round</span>
                      <b>{response.round}</b>
                    </div>
                  )}
                  <div class="fact">
                    <span>Player</span>
                    <b class="mono">
                      {response.anonymous
                        ? "Anonymous form"
                        : response.player_ref
                          ? response.player_ref
                          : "Not linked"}
                    </b>
                  </div>
                </div>
              </div>

              {canModerate && (
                <div class="row detail-section">
                  {response.has_comment && (
                    <Button
                      size="sm"
                      variant={response.reviewed_at ? "default" : "primary"}
                      icon={response.reviewed_at ? "undo" : "check"}
                      loading={busy === "review"}
                      disabled={!!busy}
                      onClick={() => void toggleReview(response)}
                    >
                      {response.reviewed_at ? "Mark as new" : "Mark reviewed"}
                    </Button>
                  )}
                  <Button
                    size="sm"
                    variant="ghost"
                    icon="x"
                    disabled={!!busy}
                    onClick={() => {
                      setActionError("");
                      setConfirmDelete(true);
                    }}
                  >
                    Delete
                  </Button>
                </div>
              )}

              {actionError && (
                <div class="detail-section">
                  <ErrorNotice title="Action failed" message={actionError} />
                </div>
              )}
            </>
          )}
        </section>
      </div>

      {confirmDelete && response && canModerate && (
        <div
          class="overlay"
          onClick={(e) => {
            if (e.target === e.currentTarget && busy !== "delete") setConfirmDelete(false);
          }}
        >
          <div class="modal" role="dialog" aria-modal="true" aria-label="Delete response">
            <div class="modal-h">
              <div class="modal-ic danger">
                <Icon name="alert" />
              </div>
              <div class="modal-head grow">
                <div class="modal-title">Delete this response?</div>
                <div class="modal-sub">
                  Permanently removes the response and its answers.
                </div>
              </div>
            </div>
            <div class="modal-body">
              <div class="small muted">
                This permanently removes the response and its answers. The deletion is written to the audit log.
              </div>
              {actionError && <ErrorNotice title="Delete failed" message={actionError} />}
            </div>
            <div class="modal-actions">
              <Button variant="ghost" disabled={busy === "delete"} onClick={() => setConfirmDelete(false)}>
                Cancel
              </Button>
              <Button
                variant="danger"
                loading={busy === "delete"}
                disabled={busy === "delete"}
                onClick={() => void confirmDeleteResponse(response)}
              >
                Confirm delete
              </Button>
            </div>
          </div>
        </div>
      )}

      {toast && (
        <div class="fb-toast" role="status">
          {toast}
        </div>
      )}
    </>
  );
}
