import { useMemo, useState } from "react";
import type { AdminUserRow } from "../../lib/api";
import { displayName, useUserSearch, useUsersByIds } from "../../lib/adminUsersQuery";

// Picks users for a flag's audience: the users already picked (looked up by id), then the server's
// matches for the search. Nothing here loads every user.
export function UserPicker({
  label, picked, onChange,
}: {
  label: string; // names the search box: "Search users for <label>"
  picked: string[];
  onChange: (next: string[]) => void;
}) {
  const [q, setQ] = useState("");
  const pickedRows = useUsersByIds(picked);
  const found = useUserSearch(q, "all");
  const shown = useMemo(() => {
    const t = q.trim().toLowerCase();
    const mine = picked
      .map((id) => pickedRows.byId.get(id))
      .filter((u): u is AdminUserRow => !!u && (!t || [u.username, u.email, u.display_name].some((v) => v?.toLowerCase().includes(t))));
    const rest = (found.data?.users ?? []).filter((u) => !picked.includes(u.id));
    return [...mine, ...rest];
  }, [picked, pickedRows.byId, found.data, q]);
  return (
    <div className="space-y-2">
      <input type="search" aria-label={`Search users for ${label}`} placeholder="Search name or email" value={q} onChange={(e) => setQ(e.target.value)} className="input !w-full sm:!w-64" />
      <ul className="max-h-48 divide-y divide-neutral-800 overflow-y-auto rounded-md border border-neutral-800 text-sm">
        {shown.map((u) => (
          <li key={u.id}>
            <label className="flex items-center gap-2 px-3 py-1.5">
              <input
                type="checkbox"
                checked={picked.includes(u.id)}
                onChange={(e) => onChange(e.target.checked ? [...picked, u.id] : picked.filter((x) => x !== u.id))}
              />
              <span className="text-neutral-100">{displayName(u)}</span>
              <span className="text-xs text-neutral-400">{u.email && u.email !== displayName(u) ? u.email : ""}</span>
            </label>
          </li>
        ))}
        {shown.length === 0 && <li className="px-3 py-2 text-xs text-neutral-400">No users match.</li>}
      </ul>
      <p className="text-xs text-neutral-400">{picked.length} selected</p>
    </div>
  );
}
