// The admin site's reads of users. The server pages, searches and filters (GET /api/admin/users), so
// nothing here loads every user: a list page, a search with a small limit, the rows of known ids, or
// the counts. Every key starts with ["admin", "users"], which the user actions invalidate.
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { type AdminUserRow } from "./api";
import { adminApi } from "./adminApi";

export const SEARCH_LIMIT = 20;
// The server's cap on a page and on an ?ids lookup (db.MaxAdminUsersPage).
export const MAX_USERS_PAGE = 200;
// How long a search box waits after the last keystroke before it asks the server.
export const SEARCH_DEBOUNCE_MS = 250;

// value, once it has stopped changing for ms.
export function useDebounced<T>(value: T, ms = SEARCH_DEBOUNCE_MS): T {
  const [settled, setSettled] = useState(value);
  useEffect(() => {
    const t = setTimeout(() => setSettled(value), ms);
    return () => clearTimeout(t);
  }, [value, ms]);
  return settled;
}

export function displayName(u: Pick<AdminUserRow, "display_name" | "email" | "username">): string {
  return u.display_name || u.email || u.username;
}

// The rows of the given users, for names and one user's page. Unknown ids are absent. At most
// MAX_USERS_PAGE ids are looked up (the server's cap); past that, the rest show as ids. While a new set
// of ids loads, the previous rows stay, so names don't blink back to ids (e.g. on "Load older").
export function useUsersByIds(ids: (string | null | undefined)[]) {
  const want = [...new Set(ids.filter((x): x is string => !!x))].sort().slice(0, MAX_USERS_PAGE);
  const q = useQuery({
    queryKey: ["admin", "users", "ids", want.join(",")],
    queryFn: () => adminApi.adminListUsers({ ids: want }),
    enabled: want.length > 0,
    placeholderData: keepPreviousData,
    retry: 0,
    staleTime: 60_000,
  });
  const byId = new Map((q.data?.users ?? []).map((u) => [u.id, u]));
  return { byId, isLoading: want.length > 0 && q.isLoading, isError: q.isError, error: q.error };
}

// Users whose name or email contains q (at most limit), optionally within a filter. The text is
// debounced, so typing asks the server once it pauses, and the previous matches stay while it does.
export function useUserSearch(q: string, f = "all", enabled = true, limit = SEARCH_LIMIT) {
  const text = useDebounced(q.trim());
  return useQuery({
    queryKey: ["admin", "users", "search", f, text, limit],
    queryFn: () => adminApi.adminListUsers({ q: text, f, limit }),
    enabled,
    placeholderData: keepPreviousData,
    retry: 0,
    staleTime: 30_000,
  });
}

// The filter counts (and active admins), from a one-row first page.
export function useUserCounts() {
  return useQuery({
    queryKey: ["admin", "users", "counts"],
    queryFn: async () => (await adminApi.adminListUsers({ limit: 1 })).counts,
    retry: 0,
    staleTime: 30_000,
  });
}
