import type { ReactNode } from "react";

// The admin site's building blocks, in the /dr page's look (admin.css): a status line that says what is true now with
// the action that fits it, OK / WARN / ? rows, and uppercase section labels. Presentational only.

export type AdminTone = "ok" | "warn" | "bad" | "act" | "unknown";

// The mark a health row shows for its tone: a word, never colour alone.
export const MARK: Record<AdminTone, string> = { ok: "OK", warn: "LOOK", bad: "ACT", act: "RUN", unknown: "?" };

export function Section({ title, id, children }: { title: string; id?: string; children: ReactNode }) {
  return (
    <section aria-labelledby={id}>
      <h2 id={id} className="adm-sec">{title}</h2>
      {children}
    </section>
  );
}

// The page's first line: the worst thing in words, a detail line, and the action (or actions) that fit it now.
export function StatusLine({ tone, text, detail, children }: { tone: AdminTone; text: string; detail?: ReactNode; children?: ReactNode }) {
  return (
    <div role="status" data-status-line={tone} data-tone={tone} className="adm-card adm-status">
      <h2>{text}</h2>
      {detail && <p>{detail}</p>}
      {children && <div className="mt-3 flex flex-wrap items-center gap-2">{children}</div>}
    </div>
  );
}

export type HealthRow = { id: string; tone: AdminTone; label: string; text: ReactNode; action?: ReactNode; mark?: string };

// OK / LOOK / WARN / ? rows: the mark, what it is about, what is true, and an optional action at the right.
export function HealthRows({ rows, label }: { rows: HealthRow[]; label: string }) {
  return (
    <div className="adm-card overflow-x-auto">
      <table className="adm-rows" aria-label={label}>
        <tbody>
          {rows.map((r) => (
            <tr key={r.id} data-row={r.id} data-tone={r.tone}>
              <td className={`adm-m adm-tone-${r.tone}`}>{r.mark ?? MARK[r.tone]}</td>
              <th scope="row" className="adm-k">{r.label}</th>
              <td className="[overflow-wrap:anywhere]">{r.text}</td>
              {rows.some((x) => x.action) && <td className="adm-a">{r.action}</td>}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export function AdminButton({ kind, children, ...rest }: { kind?: "main" | "danger"; children: ReactNode } & React.ButtonHTMLAttributes<HTMLButtonElement>) {
  return (
    <button type="button" className="adm-btn" data-kind={kind} {...rest}>
      {children}
    </button>
  );
}
