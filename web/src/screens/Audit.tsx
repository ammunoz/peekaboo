import { api, apiErrorMessage } from "../api";
import type { AuditEntry } from "../api";
import { Card, EmptyState, ErrorNotice, Loading, Pill, Table, useLoad } from "../ui";
import { fmtAgo, fmtClock, fmtDate } from "../format";

function resultTone(result: string): "ok" | "crit" | "warn" | "neutral" {
  if (result === "ok") return "ok";
  if (result === "denied" || result === "error") return "crit";
  return "neutral";
}

function paramsText(params: Record<string, unknown> | null | undefined): string {
  if (!params) return "—";
  const entries = Object.entries(params);
  if (entries.length === 0) return "—";
  return entries
    .map(([k, v]) => {
      if (typeof v === "string") return `${k}=${v}`;
      if (typeof v === "number" || typeof v === "boolean") return `${k}=${String(v)}`;
      return `${k}=${JSON.stringify(v)}`;
    })
    .join(" · ");
}

function targetText(e: AuditEntry): string {
  if (e.target) return e.target;
  if (e.server_id) return e.server_id;
  if (e.game_id) return e.game_id;
  return "—";
}

export interface AuditScreenProps {
  gameId: string;
  tick: number;
  now: number;
}

export function AuditScreen({ gameId, tick, now }: AuditScreenProps) {
  const audit = useLoad(() => api.getAudit(gameId, 200), [gameId, tick]);
  const entries = audit.data?.entries || [];

  return (
    <div class="view">
      {audit.error && !audit.data ? (
        <ErrorNotice message={apiErrorMessage(audit.error)} onRetry={audit.reload} />
      ) : audit.loading && !audit.data ? (
        <Card>
          <Loading label="Loading audit log…" />
        </Card>
      ) : (
        <Card
          title={
            <>
              Audit log <span class="counter">{entries.length}</span>
            </>
          }
          sub="Recent admin actions and denied attempts for this game, newest first"
          flush
        >
          {audit.error && (
            <div class="card-inline-notice">
              <ErrorNotice title="Refresh failed" message={apiErrorMessage(audit.error)} onRetry={audit.reload} />
            </div>
          )}
          {entries.length === 0 ? (
            <EmptyState icon="shield" title="No activity yet" text="Actions taken in Peekaboo for this game are recorded here." />
          ) : (
            <Table
              caption="Audit log"
              columns={[
                { label: "When" },
                { label: "Actor" },
                { label: "Action" },
                { label: "Target" },
                { label: "Details" },
                { label: "Result" },
              ]}
            >
              {entries.map((e) => (
                <tr key={e.id}>
                  <td class="when" title={`${fmtDate(e.at)} ${fmtClock(e.at)}`}>
                    {fmtClock(e.at)}
                    <small>
                      {fmtDate(e.at)} · {fmtAgo(e.at, now)}
                    </small>
                  </td>
                  <td class="who">{e.actor || "—"}</td>
                  <td>
                    <span class="act-chip">{e.action}</span>
                  </td>
                  <td class="mono wrap-id">{targetText(e)}</td>
                  <td class="wrap muted">{paramsText(e.params)}</td>
                  <td>
                    <Pill tone={resultTone(e.result)} tiny>
                      {e.result || "—"}
                    </Pill>
                  </td>
                </tr>
              ))}
            </Table>
          )}
        </Card>
      )}
    </div>
  );
}
