// The admin site's reads of users. The server pages, searches and filters (GET /api/admin/users), so
// nothing here loads every user: a list page, a search with a small limit, the rows of known ids, or
// the counts. Every key starts with ["admin", "users"], which the user actions invalidate.
import { useQuery } from "@tanstack/react-query";
import { backend, type AdminUserRow } from "./api";

export const SEARCH_LIMIT = 20;

export function displayName(u: Pick<AdminUserRow, "display_name" | "email" | "username">): string {
  return u.display_name || u.email || u.username;
}

// The rows of the given users, for names and one user's page. Unknown ids are absent.
export function useUsersByIds(ids: (string | null | undefined)[]) {
  const want = [...new Set(ids.filter((x): x is string => !!x))].sort().slice(0, 200);
  const q = useQuery({
    queryKey: ["admin", "users", "ids", want.join(",")],
    queryFn: () => backend.adminListUsers({ ids: want }),
    enabled: want.length > 0,
    retry: 0,
    staleTime: 60_000,
  });
  const byId = new Map((q.data?.users ?? []).map((u) => [u.id, u]));
  return { byId, isLoading: want.length > 0 && q.isLoading, isError: q.isError, error: q.error };
}

// Users whose name or email contains q (at most SEARCH_LIMIT), optionally within a filter.
export function useUserSearch(q: string, f = "all", enabled = true) {
  const text = q.trim();
  return useQuery({
    queryKey: ["admin", "users", "search", f, text],
    queryFn: () => backend.adminListUsers({ q: text, f, limit: SEARCH_LIMIT }),
    enabled,
    retry: 0,
    staleTime: 30_000,
  });
}

// The filter counts (and active admins), from a one-row first page.
export function useUserCounts() {
  return useQuery({
    queryKey: ["admin", "users", "counts"],
    queryFn: async () => (await backend.adminListUsers({ limit: 1 })).counts,
    retry: 0,
    staleTime: 30_000,
  });
}
