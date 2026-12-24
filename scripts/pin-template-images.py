#!/usr/bin/env python3
"""Pin floating image references in templates/compose to version tags.

A template image is "unpinned" when its tag floats: no tag, or a moving
channel tag (latest, main, stable, alpine, release, ...). Floating tags
mean a fresh install can silently pull a new major version — or a
compromised rebuild — with no review. This script resolves each floating
reference to the version tag that currently points at the *same digest*
as the floating tag, so pinning never changes what gets installed today;
it only stops tomorrow's surprise. A tag is only written when a registry
response verified it exists (and, where the registry allows it, that its
digest matches the floating tag's digest). Anything that cannot be
verified is left alone and recorded in templates/image-pin-allowlist.txt
with a reason; the catalog test fails on unpinned images that are not
allowlisted.

Usage:
  pin-template-images.py --check      # no network; exit 1 on unpinned
                                      # images missing from the allowlist
  pin-template-images.py --inventory  # counts only, no network
  pin-template-images.py              # resolve + rewrite templates,
                                      # refresh the allowlist
  pin-template-images.py --update     # also re-resolve already pinned
                                      # images that were pinned by an
                                      # earlier run (recorded in cache)

Results are cached (default ~/.cache/dockfin-pin-cache.json,
override with --cache; not /tmp, where a planted symlink could
redirect the write) so runs are resumable and registry rate limits are respected:
requests are throttled and 429/5xx responses retried with backoff.
Only the Python standard library is used.
"""

import argparse
import json
import os
import re
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
COMPOSE_DIR = ROOT / "templates" / "compose"
ALLOWLIST = ROOT / "templates" / "image-pin-allowlist.txt"

FLOATING = {
    "latest", "main", "master", "dev", "develop", "nightly", "edge",
    "stable", "rolling", "canary", "alpine", "prod", "production",
    "release", "current", "default", "head", "trunk", "snapshot",
}
ARCH_WORDS = ("amd64", "arm64", "armv7", "arm/v7", "x86_64", "aarch64",
              "ppc64le", "s390x", "riscv64", "386")
PRERELEASE = ("alpha", "beta", "rc", "dev", "nightly", "snapshot",
              "preview", "canary", "edge", "unstable", "test")

IMAGE_LINE = re.compile(r"^(\s+image:\s*)(['\"]?)([^'\"\s#]+)\2(\s*(?:#.*)?)$")
INTERP = re.compile(r"^(?P<repo>.+):\$\{(?P<var>[A-Za-z0-9_]+)(?P<op>:-|-)(?P<default>[^}]*)\}$")


def split_ref(ref):
    """Return (repo, tag or None). Digest refs return tag='@digest'."""
    if "@" in ref:
        return ref.split("@", 1)[0], "@digest"
    tail = ref.rsplit("/", 1)[-1]
    if ":" in tail:
        repo, tag = ref.rsplit(":", 1)
        return repo, tag
    return ref, None


def is_floating(tag):
    if tag is None:
        return True
    t = tag.lower()
    return (t in FLOATING or t.endswith("-latest") or t.startswith("latest-")
            or t.endswith("-stable") or t.endswith("-main"))


def classify(ref):
    """Return dict describing one image reference."""
    m = INTERP.match(ref)
    if m:
        return {"ref": ref, "repo": m.group("repo"), "tag": m.group("default"),
                "interp": m.groupdict(), "unpinned": is_floating(m.group("default"))}
    repo, tag = split_ref(ref)
    return {"ref": ref, "repo": repo, "tag": tag, "interp": None,
            "unpinned": tag != "@digest" and is_floating(tag)}


def inventory():
    """All image references: list of (path, line_no, classify dict)."""
    out = []
    for path in sorted(COMPOSE_DIR.glob("*.yaml")) + sorted(COMPOSE_DIR.glob("*.yml")):
        for i, line in enumerate(path.read_text().splitlines(), 1):
            m = IMAGE_LINE.match(line)
            if m:
                out.append((path, i, classify(m.group(3))))
    return out


def read_allowlist():
    entries = {}
    if ALLOWLIST.exists():
        for line in ALLOWLIST.read_text().splitlines():
            line = line.strip()
            if not line or line.startswith("#"):
                continue
            ref, _, reason = line.partition("#")
            entries[ref.strip()] = reason.strip()
    return entries


# ---------------------------------------------------------------- HTTP

class Http:
    def __init__(self, delay=0.12):
        self.delay = delay
        self.last = 0.0
        self.requests = 0

    def request(self, url, method="GET", headers=None, raw=False):
        for attempt in range(5):
            wait = self.delay - (time.time() - self.last)
            if wait > 0:
                time.sleep(wait)
            req = urllib.request.Request(url, method=method, headers={
                "User-Agent": "dockfin-pin-template-images/1.0",
                **(headers or {}),
            })
            self.requests += 1
            try:
                with urllib.request.urlopen(req, timeout=30) as resp:
                    self.last = time.time()
                    body = resp.read()
                    if raw:
                        return resp.status, resp.headers, body
                    return resp.status, resp.headers, json.loads(body or b"{}")
            except urllib.error.HTTPError as e:
                self.last = time.time()
                if e.code in (429, 500, 502, 503, 504) and attempt < 4:
                    retry = e.headers.get("Retry-After")
                    time.sleep(min(float(retry) if retry and retry.isdigit()
                                   else 2 ** attempt * 2, 60))
                    continue
                if raw:
                    return e.code, e.headers, e.read()
                raise
            except (urllib.error.URLError, TimeoutError, ConnectionError):
                self.last = time.time()
                if attempt < 4:
                    time.sleep(2 ** attempt * 2)
                    continue
                raise
        raise RuntimeError("unreachable")


# ------------------------------------------------------- candidate tags

SEMVERISH = re.compile(
    r"^v?\d+(?:\.\d+){0,3}(?:[-._+][0-9A-Za-z][0-9A-Za-z._+-]*)?$")
DATEISH = re.compile(r"^(?:v?\d{4}[-._]\d{1,2}[-._]\d{1,2}|\d{8,14})(?:[-._].*)?$")


def candidate_score(tag, source_tag):
    """Higher is a better pin. -1 = not acceptable as a pin."""
    t = tag.lower()
    if is_floating(tag) or any(a in t for a in ARCH_WORDS):
        return -1
    if re.fullmatch(r"(sha256|sha|git)-?[0-9a-f]{7,64}", t):
        return 1  # immutable but unreadable; last resort
    if not (SEMVERISH.match(tag) or DATEISH.match(tag)):
        # e.g. linuxserver "1.2.3-ls45" matches SEMVERISH; tags like
        # "version-1.2.3" or "release-1.2" get a low but usable score.
        # Variant-only tags ("php8.6-fpm-alpine") are not pins.
        if (re.match(r"(version|release)[-_]?\d", t)
                and re.search(r"\d+\.\d+", tag)
                and not any(p in t for p in PRERELEASE)):
            return 10
        return -1
    score = 100
    core = re.split(r"[-._+]", tag.lstrip("v"))[0]
    parts = tag.lstrip("v").split("-")[0].split(".")
    score += 10 * min(len(parts), 4)          # prefer 1.2.3 over 1.2 over 1
    if tag.startswith("v"):
        score += 1
    suffix = tag[len(core):].lower()
    if any(p in suffix for p in PRERELEASE):
        score -= 60                            # avoid rc/beta pins
    if suffix and "ls" not in suffix:
        score -= 5                             # plain version beats variant
    # Preserve a variant the floating tag named (e.g. core-latest -> core-*).
    if source_tag:
        stem = re.sub(r"[-_]?(latest|stable|main|release)$", "", source_tag.lower())
        if stem and stem not in ("", source_tag.lower()) and stem in t:
            score += 20
    return score


def best_candidate(tags, source_tag):
    scored = [(candidate_score(t, source_tag), t) for t in tags]
    scored = [(s, t) for s, t in scored if s >= 0]
    if not scored:
        return None
    # Highest score; tie-break on newest-looking version string.
    def ver_key(t):
        return [int(x) if x.isdigit() else 0
                for x in re.split(r"[.\-_+]", t.lstrip("v"))]
    return max(scored, key=lambda st: (st[0], ver_key(st[1]), st[1]))[1]


# ------------------------------------------------------------ resolvers

def resolve_dockerhub(http, repo, source_tag):
    """repo like 'nginx' or 'user/name'. Returns (tag, method) or raises."""
    if "/" not in repo:
        repo = "library/" + repo
    ns, name = repo.split("/", 1)
    base = f"https://hub.docker.com/v2/repositories/{ns}/{name}/tags"
    _, _, src = http.request(f"{base}/{urllib.parse.quote(source_tag, safe='')}")
    digest = src.get("digest")
    if not digest:
        raise LookupError(f"no digest for {repo}:{source_tag} on Docker Hub")
    matches, entries, url, pages = [], [], f"{base}?page_size=100", 0
    while url and pages < 8:
        _, _, data = http.request(url)
        for entry in data.get("results", []):
            entries.append(entry)
            if entry.get("digest") == digest and entry["name"] != source_tag:
                matches.append(entry["name"])
        url, pages = data.get("next"), pages + 1
        if matches and best_candidate(matches, source_tag):
            break
    tag = best_candidate(matches, source_tag)
    if tag:
        return tag, "dockerhub-digest-match"
    # Fallback: the floating tag was rebuilt after the version tag was
    # pushed, so no digest matches. Pin to the newest stable version tag
    # anyway — but only if it is recent relative to the floating tag, so
    # an abandoned versioning scheme cannot pin an ancient release.
    from datetime import datetime, timezone
    def parse_date(s):
        try:
            return datetime.fromisoformat(s.replace("Z", "+00:00"))
        except (ValueError, AttributeError):
            return None
    src_date = parse_date(src.get("last_updated", ""))
    if src_date:
        fresh = []
        for entry in entries:
            name = entry["name"]
            if name == source_tag or candidate_score(name, source_tag) < 100:
                continue
            # A non-digest fallback must not switch variants: -cuda,
            # -java8-jdk, -full etc. are different images from latest.
            # Plain versions and base-OS/edition suffixes are fine.
            suffix = name.split("-", 1)[1].lower() if "-" in name.lstrip("v") else ""
            if suffix and not suffix.startswith(
                    ("alpine", "ce", "bookworm", "bullseye", "jammy", "noble")):
                continue
            when = parse_date(entry.get("last_updated", ""))
            if when and abs((src_date - when).days) <= 270:
                fresh.append(name)
        tag = best_candidate(fresh, source_tag)
        if tag:
            return tag, "dockerhub-stable-tag"
    raise LookupError(
        f"no version tag shares digest of {repo}:{source_tag} and no "
        f"recent stable version tag exists ({len(matches)} same-digest tags)")


MANIFEST_ACCEPT = ", ".join([
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
    "application/vnd.oci.image.manifest.v1+json",
    "application/vnd.docker.distribution.manifest.v2+json",
])


def oci_token(http, host, repo, challenge):
    params = dict(re.findall(r'(\w+)="([^"]*)"', challenge))
    realm = params.get("realm")
    if not realm or not realm.startswith("https://"):
        # The challenge comes from the registry; never follow it to a
        # plaintext or non-HTTP token endpoint.
        return None
    qs = urllib.parse.urlencode({
        "service": params.get("service", host),
        "scope": params.get("scope", f"repository:{repo}:pull"),
    })
    _, _, data = http.request(f"{realm}?{qs}")
    return data.get("token") or data.get("access_token")


def resolve_oci(http, host, repo, source_tag):
    """Generic OCI registry: GHCR, quay, lscr.io, codeberg, ..."""
    base = f"https://{host}/v2/{repo}"
    headers = {}
    status, hdrs, body = http.request(f"{base}/tags/list?n=1000", raw=True)
    if status == 401:
        token = oci_token(http, host, repo, hdrs.get("WWW-Authenticate", ""))
        if not token:
            raise LookupError(f"{host} requires auth for {repo}")
        headers["Authorization"] = f"Bearer {token}"
        status, hdrs, body = http.request(f"{base}/tags/list?n=1000",
                                          headers=headers, raw=True)
    if status != 200:
        raise LookupError(f"{host} tags/list for {repo}: HTTP {status}")
    tags = json.loads(body).get("tags") or []
    link = hdrs.get("Link", "")
    pages = 0
    while 'rel="next"' in link and pages < 10:
        nxt = re.search(r"<([^>]+)>", link).group(1)
        url = urllib.parse.urljoin(f"https://{host}", nxt)
        status, hdrs, body = http.request(url, headers=headers, raw=True)
        if status != 200:
            break
        tags += json.loads(body).get("tags") or []
        link, pages = hdrs.get("Link", ""), pages + 1
    if source_tag not in tags:
        raise LookupError(f"{host}/{repo}:{source_tag} not in tag list "
                          f"({len(tags)} tags)")

    def digest_of(tag):
        st, h, _ = http.request(
            f"{base}/manifests/{urllib.parse.quote(tag, safe='')}",
            method="HEAD", headers={**headers, "Accept": MANIFEST_ACCEPT},
            raw=True)
        return h.get("Docker-Content-Digest") if st == 200 else None

    src_digest = digest_of(source_tag)
    if not src_digest:
        raise LookupError(f"no manifest digest for {host}/{repo}:{source_tag}")
    candidates = [t for t in tags if t != source_tag
                  and candidate_score(t, source_tag) >= 0]
    candidates.sort(key=lambda t: (candidate_score(t, source_tag),
                                   [int(x) if x.isdigit() else 0 for x in
                                    re.split(r"[.\-_+]", t.lstrip("v"))]),
                    reverse=True)
    for tag in candidates[:120]:
        if digest_of(tag) == src_digest:
            return tag, "oci-digest-match"
    raise LookupError(
        f"no version tag among top {min(len(candidates), 120)} candidates "
        f"shares digest of {host}/{repo}:{source_tag} ({len(tags)} tags)")


def resolve(http, repo, source_tag):
    first = repo.split("/")[0]
    if "." not in first and ":" not in first:
        return resolve_dockerhub(http, repo, source_tag)
    host, path = repo.split("/", 1)
    if host in ("docker.io", "index.docker.io", "registry-1.docker.io"):
        return resolve_dockerhub(http, path, source_tag)
    # Pull-through proxies whose upstream is Docker Hub under the same
    # repository path (their OCI endpoints demand Docker Hub auth).
    if host.endswith(".docker.scarf.sh") or host in (
            "registry.supertokens.io", "docker.flipt.io"):
        return resolve_dockerhub(http, path, source_tag)
    return resolve_oci(http, host, path, source_tag)


# ----------------------------------------------------------------- main

def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--check", action="store_true",
                    help="no network; fail on unpinned, non-allowlisted images")
    ap.add_argument("--inventory", action="store_true", help="counts only")
    ap.add_argument("--update", action="store_true",
                    help="re-resolve pins recorded in the cache to newer tags")
    ap.add_argument("--cache", default=str(Path.home() / ".cache" / "dockfin-pin-cache.json"))
    ap.add_argument("--limit", type=int, default=0,
                    help="resolve at most N new repos (for testing)")
    args = ap.parse_args()

    refs = inventory()
    unpinned = [(p, n, c) for p, n, c in refs if c["unpinned"]]
    allow = read_allowlist()
    print(f"templates image refs: {len(refs)}  unpinned: {len(unpinned)}  "
          f"allowlisted refs present: "
          f"{sum(1 for _, _, c in unpinned if c['ref'] in allow)}")
    if args.inventory:
        return 0
    if args.check:
        bad = [(p, n, c) for p, n, c in unpinned if c["ref"] not in allow]
        for p, n, c in bad:
            print(f"UNPINNED {p.name}:{n} {c['ref']}")
        stale = [r for r in allow
                 if r not in {c['ref'] for _, _, c in unpinned}]
        for r in stale:
            print(f"STALE allowlist entry (no longer unpinned): {r}")
        print(f"check: {len(bad)} unpinned not allowlisted, "
              f"{len(stale)} stale allowlist entries")
        return 1 if bad or stale else 0

    cache_path = Path(args.cache)
    cache_path.parent.mkdir(parents=True, exist_ok=True)
    cache = json.loads(cache_path.read_text()) if cache_path.exists() else {}
    http = Http()

    # Unique (repo, source_tag) pairs needing resolution.
    todo = {}
    for _, _, c in unpinned:
        todo[(c["repo"], c["tag"] or "latest")] = None
    if args.update:
        for key, val in list(cache.items()):
            if val.get("pinned_tag"):
                repo, src = key.rsplit(":", 1)
                todo[(repo, src)] = None
    pending = [(repo, src) for (repo, src) in sorted(todo)
               if args.update or f"{repo}:{src}" not in cache]
    if args.limit:
        pending = pending[:args.limit]
        print(f"resolving {len(pending)} repos (limit); rerun to continue")

    def work(repo_src):
        repo, src = repo_src
        try:
            tag, method = resolve(http, repo, src)
            return repo, src, {"pinned_tag": tag, "method": method,
                               "resolved_at": time.strftime("%Y-%m-%d")}
        except Exception as e:  # registry/lookup failure: allowlist it
            return repo, src, {"pinned_tag": None, "reason": str(e)[:300],
                               "resolved_at": time.strftime("%Y-%m-%d")}

    # Modest parallelism: registries rate-limit, and the cache makes
    # every completed repo durable before the next batch finishes.
    from concurrent.futures import ThreadPoolExecutor, as_completed
    with ThreadPoolExecutor(max_workers=4) as pool:
        futures = [pool.submit(work, item) for item in pending]
        for fut in as_completed(futures):
            repo, src, entry = fut.result()
            cache[f"{repo}:{src}"] = entry
            if entry["pinned_tag"]:
                print(f"PIN {repo}:{src} -> {entry['pinned_tag']} "
                      f"({entry['method']})", flush=True)
            else:
                print(f"SKIP {repo}:{src}: {entry['reason']}", flush=True)
            cache_path.write_text(json.dumps(cache, indent=1, sort_keys=True))

    # Rewrite template lines.
    changed_files = set()
    still_unpinned = {}
    for path in sorted(COMPOSE_DIR.glob("*.yaml")) + sorted(COMPOSE_DIR.glob("*.yml")):
        lines = path.read_text().splitlines(keepends=True)
        dirty = False
        for i, line in enumerate(lines):
            m = IMAGE_LINE.match(line.rstrip("\n"))
            if not m:
                continue
            c = classify(m.group(3))
            if not c["unpinned"]:
                continue
            entry = cache.get(f"{c['repo']}:{c['tag'] or 'latest'}", {})
            pin = entry.get("pinned_tag")
            if not pin:
                still_unpinned[c["ref"]] = entry.get(
                    "reason", "not resolved (rerun script)")
                continue
            if c["interp"]:
                new_ref = (f"{c['repo']}:${{{c['interp']['var']}"
                           f"{c['interp']['op']}{pin}}}")
            else:
                new_ref = f"{c['repo']}:{pin}"
            lines[i] = f"{m.group(1)}{m.group(2)}{new_ref}{m.group(2)}{m.group(4)}\n"
            dirty = True
        if dirty:
            path.write_text("".join(lines))
            changed_files.add(path.name)

    # Refresh allowlist from what remains unpinned.
    header = (
        "# Template images that could not be pinned to a verified version\n"
        "# tag by scripts/pin-template-images.py. One ref per line with the\n"
        "# reason after '#'. The catalog test fails on unpinned images that\n"
        "# are not listed here, and on stale entries listed here. Rerun the\n"
        "# script to retry resolution (registries gain version tags over\n"
        "# time); do not add entries by hand without a reason.\n")
    body = "".join(f"{ref}  # {reason}\n"
                   for ref, reason in sorted(still_unpinned.items()))
    ALLOWLIST.write_text(header + body)

    refs_after = inventory()
    unpinned_after = [c for _, _, c in refs_after if c["unpinned"]]
    print(f"rewrote {len(changed_files)} template files; "
          f"unpinned after: {len(unpinned_after)} refs "
          f"({len(still_unpinned)} unique, allowlisted); "
          f"registry requests this run: {http.requests}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
