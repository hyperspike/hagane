# Hagane UI: CSRF and the security of a Vue 3 + Vite SPA (2026-12-20)

Code findings come from reading Forgejo `main` @2e26657. v17 has the same CSRF model, which arrived in v14.

## 1. How Forgejo handles CSRF today

**There are no CSRF tokens any more.** Forgejo v14 (PR [#9830](https://codeberg.org/forgejo/forgejo/pulls/9830)) replaced anti-CSRF tokens with a stateless check of Fetch Metadata, and removed `CSRF_COOKIE_HTTP_ONLY`. The release note says:

> CSRF attacks are now prevented via a stateless method that uses browser Fetch metadata … the verification falls back to using the `Host` and `Origin` header if no Fetch metadata is sent … Forgejo instances that are hosted on a subpath are no longer protected against CSRF attacks from services that are hosted on the same origin.

- **The check** (`routers/web/web.go:268`, `verifyAuthWithOptions`) is Go 1.25's `http.CrossOriginProtection`:
  - It applies to unsafe methods only.
  - `Sec-Fetch-Site: same-origin` or `none` passes. `cross-site` and `same-site` are rejected.
  - Without that header, `Origin` is compared with `Host`.
  - With neither header, the request is assumed to come from something other than a browser, and it passes.
- **Routes that opt out** with `ignoreCSRF`: the OAuth2 endpoints, the LFS server and a few others (`web.go:454, 476, 723, 1908`).
- **Session cookie:** `SameSite=Lax` by default (`modules/setting/session.go`).
- **`/api/v1` doesn't accept session cookies.** Its auth group (`routers/api/shared/middleware.go:49`) contains:
  - OAuth2
  - HTTP signatures
  - access tokens (basic or bearer)
  - Actions runtime and task tokens
  - Authorized Integrations
  - Basic
  - reverse proxy, optionally

  The web UI's JS (Vue islands, htmx, jQuery) calls **web routes** with the session cookie and never the public API. That split is why the old design needed a token in the page, and why a SPA can't simply call `/api/v1`.
- **Recent bugs show where the model is weak:**
  - A **state-changing GET** (adding an OpenID identity) was exploitable through CSRF, because the cross-origin check covers unsafe methods only. Fixed in 15.0.9 and 16.0.5 (#14370 and #14371).
  - CSRF validation on non-safe methods was tightened in v13 (#9071).
  - Go's own bypass, [CVE-2025-47910](https://pkg.go.dev/vuln/GO-2025-3955), affects only `AddInsecureBypassPattern` on Go 1.25.0. Forgejo doesn't use that function. Still, require Go ≥ 1.25.1.

**What this means for the SPA.** The concern you remember was real for the old token design: a SPA has to read the CSRF token from somewhere JS can reach, usually a cookie that isn't HttpOnly. Since v14 that problem is gone. A same-origin SPA that uses `fetch` sends `Sec-Fetch-Site: same-origin` automatically, so there is no token to plumb through. The real decision is where browser sessions are allowed (§2.1).

## 2. Security concerns of a Vue 3 + Vite SPA, and what to do about each

### 2.1 Authentication model (the decision that matters most)

| Option | Risk |
|---|---|
| **A. Tokens in the browser.** The SPA is a public OAuth client using PKCE, and the access token lives in JS. | Any XSS reads the token and replays it from anywhere, for as long as it lives. [RFC 10017 (BCP 212)](https://www.rfc-editor.org/rfc/rfc10017.html) steers browser apps away from this pattern. **Rejected.** |
| **B. The Hagane server acts as the backend for the SPA (BFF).** The SPA is served from Hagane's origin. It authenticates with the existing HttpOnly session cookie, and calls a **separate UI API** that accepts only that cookie and is protected by `CrossOriginProtection`. | XSS can still act *as* the user while the tab is open, but it can't take a credential away. This is the pattern RFC 10017 prefers. **Recommended.** |

Rules for B:
- **Two API surfaces. Never mix cookie auth into `/api/v1`.**
  - `/api/ui/*` is cookie only, same-origin only, with no CORS.
  - `/api/v1/*` takes tokens only, as it does today. It is the API for CLI, agents and integrations.

  If `/api/v1` ever accepted cookies, its `CORS ALLOW_CREDENTIALS` option would become a cross-origin account takeover switch.
- Both surfaces can share handlers and DTOs underneath.
- **The UI API also requires JSON bodies** (`Content-Type: application/json`) and a fixed custom header (`X-Forge-UI: 1`). The cross-origin check already does the work; these are defence in depth. A form on another site can send neither without a CORS preflight, which fails because there is no CORS. This also covers the case where there's no Fetch Metadata and `Origin` is missing.
- **No state-changing GETs, anywhere.** Lint for it, and add a router test that fails when a GET handler writes. The OpenID bug is the example.
- **Session cookie settings:**
  - `__Host-` prefix, `Secure`, `HttpOnly`, `SameSite=Lax`. Strict breaks arriving from links; Lax plus the origin check is enough.
  - Short idle timeout.
  - A "sudo mode" re-authentication for sensitive actions: tokens, keys, 2FA, org deletion and admin.
- **Host at the root of its own origin, never on a subpath.** That rules out the case where a same-origin neighbour gets around the check, which is the caveat in the release note. Enforce it in the operator.
- **WebSockets and SSE.** The origin check covers unsafe methods, but a WebSocket upgrade is a GET. Check `Origin` on every upgrade, or a cross-site page can hijack the socket (CSWSH). Forgejo's `/user/events` stream and any live PR or CI view need this.
- **Login and OIDC** flows stay server-rendered redirects with `state`, `nonce` and PKCE, done server-side. No tokens reach the SPA.

### 2.2 XSS: the bigger risk once rendering moves to the client

A forge renders mostly untrusted content: Markdown, issue and PR bodies, comments, commit messages, file contents, notebooks, SVG, Mermaid, math, branch and file names, and avatars. With cookie sessions, XSS on Hagane's origin can act as the user. For an admin, that means all repos and the Actions secrets they can manage.

- **Vue escapes `{{ }}` and attribute bindings.** The dangerous spots are:
  - `v-html`: Forgejo already has 23 uses.
  - Dynamic `:href` and `:src`, which allow `javascript:` URLs.
  - `:style`.
  - `<component :is>` fed by data.
  - Rendering functions that build raw HTML.
- **Use the runtime-only Vue build.** Templates are compiled at build time, so no compiler ships to the browser. That rules out client-side template injection, and it is what a strict CSP with no `eval` requires (§2.3). There are no hybrid server-and-Vue pages, so mounting over server HTML doesn't arise.
- **Markdown and rich content** go through one pipeline:
  1. The server renders and sanitizes, as Forgejo does with its markup renderer and bluemonday, and returns sanitized HTML plus the generation it was rendered at, so it can be cached.
  2. The client inserts it only through one audited `SafeHtml` component, which runs DOMPurify again under Trusted Types.
  3. A lint rule (`vue/no-v-html`) blocks every other use.
- **Mermaid, math and notebooks:** render them in a sandboxed iframe, or server-side to sanitized SVG. Never run their JS on the main origin. Maths is rendered on the server to MathML (`internal/markup/math.go`). Mermaid draws in `/sandbox/mermaid.html`, served with `sandbox allow-scripts` so it runs at an opaque origin, and sends back only a height (`web/sandbox/mermaid.ts`, `web/src/lib/diagrams.ts`).
- **User-hosted content gets a separate origin.** Raw files, HTML previews, attachments, release assets, SVG, PDFs and Pages-style sites go on a different registrable domain, as `githubusercontent.com` does. Forgejo sets `sandbox` CSP on raw responses (`modules/httplib/serve.go:134`), but on the same origin. With a SPA holding a live session, same-origin user content is not acceptable. This is a new operator and ingress requirement.
- **URLs:** one helper builds every link from data. It allows only `https:`, `http:`, `mailto:` and relative URLs, and is used wherever `:href` or `:src` is bound.

### 2.3 Content Security Policy

Forgejo sends **no CSP on normal pages** today; it does so only on raw and rendered file responses. A Vite production build makes a strict CSP easy, because it emits only hashed external files:

```
default-src 'none';
script-src 'self';
style-src 'self';
img-src 'self' https://<user-content-origin> data:;
connect-src 'self';
font-src 'self';
frame-src https://<user-content-origin>;
frame-ancestors 'none';
base-uri 'none';
form-action 'self';
require-trusted-types-for 'script';
trusted-types forge-safe-html dompurify;
```

What this needs from the code:
- No `unsafe-eval`. The runtime-only Vue build doesn't need it, but the full build does. Check that Monaco, Mermaid, KaTeX and any WASM have CSP-safe builds. WASM needs `'wasm-unsafe-eval'`, which is acceptable if it's needed.
- No inline scripts. Pass bootstrap config as `<script type="application/json">` or fetch it, and never as an inline `window.config = …` (Forgejo does this today).
- Avoid libraries that inject inline `style` at runtime, or allow them through hashes or nonces.
- Add `Reporting-Endpoints` and collect reports. Roll out with `Content-Security-Policy-Report-Only` first.

### 2.4 Supply chain (the new risk the SPA brings)

The npm dependency tree becomes code that runs as every user. A compromised package is XSS on every page, for every user. This happened at scale in 2025:
- The [chalk/debug compromise](https://www.sonatype.com/blog/npm-chalk-and-debug-packages-hit-in-software-supply-chain-attack?hs_amp=true) on 8 Sep 2025, about 18 popular packages, through maintainer phishing.
- The self-propagating [Shai-Hulud worm](https://www.bleepingcomputer.com/news/security/self-propagating-supply-chain-attack-hits-187-npm-packages/) (Sep 2025), with a [second wave in Nov 2025](https://wiz.io/authors/gal-benmocha).

Controls:
- Keep **few dependencies**. Vue, a router, a small store, and a markdown/HTML sanitizer only if the server doesn't already do it. No UI mega-kits.
- Use **pnpm** with a frozen lockfile and `minimumReleaseAge` (for example 7 days) so fresh malicious releases age out first. Turn off install scripts by default (`onlyBuiltDependencies` allowlist). Have Renovate wait for the same release age.
- **Build in CI** in a hermetic job with no secrets and no network after install, and publish provenance. Ship the built assets inside the Hagane image, so there is no CDN or third-party script at runtime.
- Commit the `dist` manifest hash, and have Hagane refuse to start with assets that don't match. Optional, but cheap.
- Run Hagane's own secret scanning and gitdb's PolicyHook on this repo too.

### 2.5 Vite itself

- **The dev server is a development tool only, and never exposed.** It has a long run of `server.fs.deny` bypasses (file-read primitives):
  - [CVE-2024-23331](https://osv.dev/CVE-2024-23331) (case-insensitive paths)
  - [CVE-2024-45811](https://bugzilla.redhat.com/show_bug.cgi?id=2312930) (`?import&raw`)
  - [CVE-2025-62522](https://advisories.gitlab.com/pkg/npm/vite/CVE-2025-62522/) (trailing backslash on Windows)
  - [CVE-2026-53571](https://github.com/advisories/GHSA-fx2h-pf6j-xcff) (NTFS alternate data streams and 8.3 short names; fixed in 8.0.16, 7.3.5 and 6.4.3)

  All of them need the dev server reachable over the network (`--host`). Keep it on localhost, pin a patched Vite, and never run `vite preview` or the dev server in any shared environment.
- **Production** is static files served by the Hagane Go binary, so no Vite code runs in production.
- **`import.meta.env.VITE_*` is baked into the public bundle.** Never put secrets there. Runtime config comes from the server.
- **Source maps:** harmless for an open-source GPL project, but serve them only to authenticated admins, or keep them out of the image to reduce noise.
- Lock down **Vite plugins** like any other dependency (§2.4).

### 2.6 Server-side rules that don't change

- **Authorization stays on the server, on every UI API call.** SPA route guards are only for UX. A UI API returns only the fields the caller may see. Over-fetching private repo names or emails is the usual SPA leak.
- **Caching:** every UI API response with private data gets `Cache-Control: private, no-store`, plus `Vary: Cookie`. The SPA shell can be cached, but it holds no user data.
- **Open redirects:** the client router validates `redirect_to` the same way the server does: same origin, path only.
- **Clickjacking:** `frame-ancestors 'none'` (above).
- **Rate limits and the WAF** apply to `/api/ui` as to the web routes. The Coraza CRS rules may need tuning for JSON bodies.

## 3. Recommendation

- **Build the new UI as a Vue 3 + Vite SPA on a BFF pattern.**
  - Hagane serves the SPA and a cookie-only, same-origin `/api/ui`, protected by `CrossOriginProtection` and a custom header.
  - `/api/v1` stays token-only.
  - Forgejo's current CSRF design (stateless Fetch Metadata) carries over as it is. No CSRF tokens are needed.
- **The real security work is XSS containment:**
  - runtime-only Vue;
  - a single sanitized-HTML path;
  - Trusted Types and a strict CSP;
  - a separate user-content origin.
- **And supply-chain discipline** on the npm tree.
