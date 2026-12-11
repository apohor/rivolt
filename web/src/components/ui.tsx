import { Component, type ErrorInfo, type KeyboardEvent, type ReactNode } from "react";
import { ProTag } from "./ProTag";

// clickableRowProps makes a non-interactive element (a table <tr>)
// behave like a real control for keyboard and assistive-tech users:
// it becomes focusable and Enter/Space activate it, matching native
// link/button semantics. Pages still own the row's className - pair
// this with a visible focus style (e.g. focus-visible:bg-neutral-800).
export function clickableRowProps(
  onActivate: () => void,
  opts?: { role?: "link" | "button"; label?: string },
) {
  return {
    role: opts?.role ?? "button",
    tabIndex: 0,
    "aria-label": opts?.label,
    onClick: onActivate,
    onKeyDown: (e: KeyboardEvent) => {
      if (e.key === "Enter" || e.key === " ") {
        e.preventDefault();
        onActivate();
      }
    },
  };
}

export function Spinner() {
  return (
    <div className="flex items-center gap-2 text-sm text-neutral-400" role="status">
      <span
        className="inline-block h-3 w-3 animate-spin rounded-full border-2 border-neutral-600 border-t-neutral-200"
        aria-hidden
      />
      <span>loading…</span>
    </div>
  );
}

export function ErrorBox({ title, detail }: { title: string; detail?: string }) {
  return (
    <div
      role="alert"
      className="rounded-lg border border-rose-900 bg-rose-950/40 px-4 py-3 text-sm text-rose-200 [overflow-wrap:anywhere]"
    >
      <div className="font-semibold">{title}</div>
      {detail ? <div className="mt-1 text-rose-300/80">{detail}</div> : null}
    </div>
  );
}

export function Card({
  title,
  children,
  actions,
  id,
  span,
  area,
  pro,
}: {
  title?: ReactNode;
  children: ReactNode;
  actions?: ReactNode;
  id?: string;
  // "full": spans every column of a cockpit grid.
  span?: "full";
  // Named slot in a cockpit grid.
  area?: string;
  // A Pro feature: the public demo marks the title with a small "Pro" tag (nothing elsewhere).
  pro?: boolean;
}) {
  return (
    <section id={id} data-span={span} data-ui-area={area} className="rounded-xl border border-neutral-800 bg-neutral-900/50 scroll-mt-20">
      {(title || actions) && (
        <header className="flex flex-wrap items-center justify-between gap-y-2 border-b border-neutral-800 px-4 py-2.5">
          {title && (
            <h2 className="text-sm font-medium text-neutral-200">
              {title}
              {pro && <ProTag className="ml-2" />}
            </h2>
          )}
          {/* No sideways gap, so actions that fit beside the title stay on its row; when they wrap they keep the right edge. */}
          {actions && <div className={`min-w-0 max-w-full ${title ? "ml-auto" : ""}`}>{actions}</div>}
        </header>
      )}
      <div className="p-4">{children}</div>
    </section>
  );
}

export function PageHeader({
  title,
  subtitle,
  actions,
  wrap,
}: {
  title: string;
  subtitle?: string;
  actions?: ReactNode;
  // wrap lets wide actions move under the title when the row is too narrow (the sticky header otherwise keeps one row).
  wrap?: boolean;
}) {
  return (
    <div data-span="full" data-ui-header data-ui-header-wrap={wrap ? "" : undefined} className="mb-6 flex flex-wrap items-start justify-between gap-x-4 gap-y-2">
      <div className="min-w-0">
        <h1 className="text-2xl font-semibold tracking-tight">{title}</h1>
        {subtitle && <p className="mt-1 text-sm text-neutral-400">{subtitle}</p>}
      </div>
      {actions && <div className="flex max-w-full flex-wrap items-center gap-2">{actions}</div>}
    </div>
  );
}

// Toggle is a dark-mode-friendly switch. Use instead of <input type="checkbox">
// for boolean settings — the native control looks broken on neutral-950 and
// doesn't hint that it's a toggle (on/off) vs. a multi-select check.
export function Toggle({
  checked,
  onChange,
  id,
  disabled,
}: {
  checked: boolean;
  onChange: (v: boolean) => void;
  id?: string;
  disabled?: boolean;
}) {
  return (
    <button
      type="button"
      role="switch"
      id={id}
      aria-checked={checked}
      disabled={disabled}
      onClick={() => onChange(!checked)}
      className={[
        "relative inline-flex h-6 w-11 shrink-0 items-center rounded-full border transition-colors",
        "focus:outline-hidden focus-visible:ring-2 focus-visible:ring-emerald-500/60",
        "disabled:opacity-40 disabled:cursor-not-allowed",
        checked
          ? "bg-emerald-600 border-emerald-500"
          : "bg-neutral-800 border-neutral-700 hover:bg-neutral-700",
      ].join(" ")}
    >
      <span
        className={[
          "inline-block h-4 w-4 transform rounded-full bg-white shadow-sm transition-transform",
          checked ? "translate-x-6" : "translate-x-1",
        ].join(" ")}
      />
    </button>
  );
}

// ErrorBoundary catches render-time exceptions in its subtree and
// shows a labeled fallback instead of letting the whole React tree
// unmount (which manifests as a blank white screen on mobile, where
// the user has no console to inspect).
//
// Resettable: when `resetKey` changes, internal state is cleared so
// switching saved-trip selections doesn't get stuck on a previous
// crash. Optional onReset gives the parent a chance to clear the
// upstream state that caused the crash (e.g. loadedSnapshot).
type ErrorBoundaryProps = {
  fallback?: (err: Error, reset: () => void) => ReactNode;
  resetKey?: unknown;
  onReset?: () => void;
  children: ReactNode;
};

type ErrorBoundaryState = { err: Error | null };

export class ErrorBoundary extends Component<ErrorBoundaryProps, ErrorBoundaryState> {
  state: ErrorBoundaryState = { err: null };

  static getDerivedStateFromError(err: Error): ErrorBoundaryState {
    return { err };
  }

  componentDidUpdate(prev: ErrorBoundaryProps) {
    if (prev.resetKey !== this.props.resetKey && this.state.err) {
      this.setState({ err: null });
    }
  }

  componentDidCatch(err: Error, info: ErrorInfo) {
    // Surface the stack in DevTools — invisible on iOS Safari but
    // invaluable in the rare desktop-repro case.
    console.error("[ErrorBoundary]", err, info.componentStack);
  }

  reset = () => {
    this.setState({ err: null });
    this.props.onReset?.();
  };

  render() {
    if (!this.state.err) return this.props.children;
    if (this.props.fallback) return this.props.fallback(this.state.err, this.reset);
    return (
      <div
        role="alert"
        className="rounded-lg border border-rose-900 bg-rose-950/40 px-4 py-3 text-sm text-rose-200"
      >
        <div className="font-semibold">Something went wrong</div>
        <div className="mt-1 wrap-break-word text-rose-300/80">{this.state.err.message}</div>
        <button
          type="button"
          onClick={this.reset}
          className="mt-2 rounded-md bg-rose-800 px-2 py-1 text-xs font-medium text-white hover:bg-rose-700"
        >
          Try again
        </button>
      </div>
    );
  }
}
