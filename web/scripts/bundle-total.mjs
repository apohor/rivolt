// Sums the gzip size of every shipped asset (js, mjs, css) in a build, and with a baseline file compares:
//   node scripts/bundle-total.mjs [distDir]                    prints the total
//   node scripts/bundle-total.mjs [distDir] --baseline FILE KB  fails when the total is more than KB over the baseline's
//   ... --admin KB                                              counts admin-only chunks apart, under their own cap of KB
// bundle-baseline.json records the total of the last build before the MapLibre swap (Leaflet era), the number the Maps budget is against, and the
// initial (non-lazy) size: what index.html loads before any page, which must not grow.
// Admin-only chunks (owner decision Dec 6) are the AdminPage chunk and every chunk that only it reaches: drivers never load them. With
// --admin the baseline budget holds the driver-facing total (everything else) and the admin-only chunks get their own cap.
import { readdirSync, readFileSync, appendFileSync } from "node:fs";
import { gzipSync } from "node:zlib";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

// The chunk graph read from built files: static imports (from"./x", import"./x") and dynamic imports (import("./x")). The preload
// table (__vite__mapDeps) is not an edge: it only lists what the dynamic import's target imports statically anyway.
export function chunkEdges(src) {
  const stat = [...src.matchAll(/(?:\bfrom\s*|\bimport\s*)["'`]\.\/([^"'`]+)["'`]/g)].map((m) => m[1]);
  const dyn = [...src.matchAll(/\bimport\s*\(\s*["'`]\.\/([^"'`]+)["'`]\s*\)/g)].map((m) => m[1]);
  return { stat, dyn };
}

export const isAdminRoot = (f) => /^AdminPage-[\w-]+\.js$/.test(f);

// adminOnlyChunks returns the admin-only files, or throws when the split can't be trusted: no AdminPage chunk, or one the app
// imports statically (then drivers load it). files: the assets; read(f): a file's text; entry: what index.html loads.
export function adminOnlyChunks(files, read, entry) {
  const have = new Set(files);
  const roots = files.filter(isAdminRoot);
  if (roots.length === 0) throw new Error("no AdminPage chunk in the build, so the admin split can't be measured");
  const edges = (f) => (/\.m?js$/.test(f) ? chunkEdges(read(f)) : { stat: [], dyn: [] });
  // What a driver can load: everything reachable from index.html except through a dynamic import of an admin root.
  const driver = new Set();
  const q = [...entry];
  while (q.length) {
    const f = q.pop();
    if (driver.has(f) || !have.has(f)) continue;
    driver.add(f);
    const e = edges(f);
    q.push(...e.stat, ...e.dyn.filter((d) => !isAdminRoot(d)));
  }
  for (const r of roots) if (driver.has(r)) throw new Error(`${r} is imported statically by the app, so drivers load it`);
  const admin = new Set();
  const a = [...roots];
  while (a.length) {
    const f = a.pop();
    if (admin.has(f) || driver.has(f) || !have.has(f)) continue;
    admin.add(f);
    const e = edges(f);
    a.push(...e.stat, ...e.dyn);
  }
  // A lazy chunk's own stylesheet (AdminPage-<hash>.css beside AdminPage-<hash>.js) is named in the importer's preload
  // table, not in the chunk: it goes with the chunk of the same name, unless index.html loads it.
  const stem = (f) => f.replace(/-[\w]+\.(m?js|css)$/, "");
  const adminStems = new Set([...admin].map(stem));
  const entrySet = new Set(entry);
  for (const f of files) if (/\.css$/.test(f) && !entrySet.has(f) && adminStems.has(stem(f)) && ![...driver].some((d) => /\.m?js$/.test(d) && stem(d) === stem(f))) admin.add(f);
  return admin;
}

// A budget number from the command line: a finite number above 0, or null.
function budgetArg(args, flag, offset) {
  const i = args.indexOf(flag);
  if (i < 0) return undefined;
  const v = args[i + offset];
  const n = v === undefined || v.startsWith("--") ? NaN : Number(v);
  return Number.isFinite(n) && n > 0 ? n : null;
}

// run is the command: it prints to out and err and returns the exit code (0 pass, 1 over a budget or an untrustworthy split,
// 2 a bad argument).
export function run(args, out = console.log, err = console.error) {
  const dist = args[0] && !args[0].startsWith("--") ? args[0] : "../internal/web/dist";
  const dir = join(dist, "assets");
  const adminCap = budgetArg(args, "--admin", 1);
  const budget = budgetArg(args, "--baseline", 2);
  if (adminCap === null) {
    err("--admin needs a cap in KB: a number above 0");
    return 2;
  }
  if (budget === null) {
    err("--baseline needs a file and a budget in KB: a number above 0");
    return 2;
  }
  const gz = (f) => gzipSync(readFileSync(join(dir, f)), { level: 9 }).length / 1024;
  const files = readdirSync(dir);
  let allKB = 0;
  for (const f of files) if (/\.(js|mjs|css)$/.test(f)) allKB += gz(f);
  out(`total shipped assets: ${allKB.toFixed(1)} KB gzip`);

  const html = readFileSync(join(dist, "index.html"), "utf8");
  let adminKB = 0;
  if (adminCap !== undefined) {
    const entry = [...html.matchAll(/(?:src|href)="\/assets\/([^"]+\.(?:js|mjs|css))"/g)].map((m) => m[1]);
    let chunks;
    try {
      chunks = [...adminOnlyChunks(files, (f) => readFileSync(join(dir, f), "utf8"), entry)].sort();
    } catch (e) {
      err(`--admin: ${e.message}`);
      return 1;
    }
    for (const f of chunks) adminKB += gz(f);
    out(`admin-only chunks: ${adminKB.toFixed(1)} KB gzip (cap ${adminCap} KB): ${chunks.join(", ")}`);
    out(`driver-facing (all but admin-only): ${(allKB - adminKB).toFixed(1)} KB gzip`);
    if (adminKB > adminCap) {
      err(`admin-only chunks over their ${adminCap} KB cap`);
      return 1;
    }
  }
  const kb = allKB - adminKB;

  // What index.html loads up front: its scripts, stylesheets and preloads, and the static imports of those.
  function initialKB() {
    const q = [...html.matchAll(/(?:src|href)="(\/assets\/[^"]+\.(?:js|mjs|css))"/g)].map((m) => m[1]);
    const seen = new Set();
    while (q.length) {
      const f = q.pop();
      if (seen.has(f)) continue;
      seen.add(f);
      if (!/\.m?js$/.test(f)) continue;
      const src = readFileSync(join(dist, f), "utf8");
      for (const m of src.matchAll(/(?:import|export)[^"'`;]*?from\s*"(\.\/[^"]+)"|import\s*"(\.\/[^"]+)"/g)) q.push("/assets/" + (m[1] || m[2]).replace("./", ""));
    }
    let t = 0;
    for (const f of seen) {
      try {
        t += gzipSync(readFileSync(join(dist, f)), { level: 9 }).length;
      } catch {
        /* a path that is not a file */
      }
    }
    return t / 1024;
  }
  const initial = initialKB();
  out(`initial (loaded before any page): ${initial.toFixed(1)} KB gzip`);

  if (budget === undefined) return 0;
  const base = JSON.parse(readFileSync(args[args.indexOf("--baseline") + 1], "utf8"));
  const delta = kb - base.totalGzipKB;
  const what = adminCap !== undefined ? "driver-facing net change" : "net change";
  const line = `${what} vs the pre-MapLibre baseline (${base.commit}): ${delta >= 0 ? "+" : ""}${delta.toFixed(1)} KB gzip (budget +${budget} KB); initial ${initial.toFixed(1)} KB vs ${base.initialGzipKB} KB`;
  out(line);
  if (initial > base.initialGzipKB) {
    err("the initial (non-lazy) bundle grew: the map must load lazily, on map pages only");
    return 1;
  }
  const adminLine = adminCap !== undefined ? `; admin-only ${adminKB.toFixed(1)} KB (cap ${adminCap} KB)` : "";
  if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, `### Bundle\n\n${allKB.toFixed(1)} KB gzip total; ${line}${adminLine}\n\n`);
  if (delta > budget) {
    err(`over the +${budget} KB budget`);
    return 1;
  }
  return 0;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) process.exit(run(process.argv.slice(2)));
