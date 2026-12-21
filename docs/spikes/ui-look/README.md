# Spike 6: the look, recon (2026-12-21)

**Question:** what does Forgejo's UI look like, measured precisely enough to rebuild it in new Vue components and new CSS? And what do the S2 pages need from the API that the spec doesn't give yet?

**Answer:**
- **The look reduces to a small system.** There are about 34 colour roles per theme, one 4px radius, two weights in common use (500 and 600), a 14px/20px body and a 12px/20px code size. The chrome is a 49px header, a 1280px container and 32px gutters. [tokens.json](tokens.json) holds all of it under Hagane's own names, as measured. The SPA's working copy is [web/tokens.json](../../../web/tokens.json), which changes two diff-stat colours for contrast on the box header.
- **Contrast.** Most of the UI passes WCAG 2.2 AA. The failures are concentrated in the syntax-highlighting palettes, plus five UI colours. The SPA needs its own syntax palette, so the look "kept" here is a corrected one (see [Contrast](#contrast-wcag-22-aa)).
- **The icons are Octicons** (MIT), so the SPA can use them directly. Nothing else is reused.
- **The spec has gaps for the S2 pages.** It has no "who am I" and no viewer permissions on a repo. It has no commit history, no tags, no user or org profile and no list of my repos. Nothing renders markdown, and the sign-in page can't list IdPs. All of these block the SPA shell or the code browser (see [Pages and the API](#pages-and-the-api)).

## Method: clean room

Forgejo 17.0.4 (`codeberg.org/forgejo/forgejo:17.0.4-rootless`) ran in Docker, seeded by [recon/seed.sh](recon/seed.sh):
- this repo's own history as `acme/hagane`;
- a small auto-initialised repo and an empty private one;
- an org with a team;
- labels, a milestone, issues, a PR with a review comment, a release and topics.

Headless Chromium (Playwright) did the recon:
- **[recon/capture.mjs](recon/capture.mjs)** signs in as `alice`, sets each theme through the user's appearance setting, and visits 36 pages.
  - It covers light and dark, the four colour-blind themes on the six pages they change, and 768px and 390px widths.
  - For each page it saves a full-page screenshot and tallies the computed style of every visible element: colours, sizes, weights, line heights, radii, shadows, padding and gaps.
  - It also checks the contrast of every text node against its effective background.
- **[recon/roles.mjs](recon/roles.mjs)** measures named roles in all six themes: link, muted text, box header, diff line and word, state labels, inputs, tabs and so on.

**What it does not do:** it never fetches, reads or diffs Forgejo's stylesheets, templates or locale files. Every value comes from `getComputedStyle` on a rendered element, which is the same thing a person with a colour picker and a ruler would get. Token names are ours. Forgejo's custom property names were not enumerated and are not used. Screenshots stay out of the repo: they are Forgejo's UI, and the scripts regenerate them.

To rerun:
```sh
docs/spikes/ui-look/recon/seed.sh
PLAYWRIGHT_CORE=<path to playwright-core> RECON_OUT=/tmp/recon node docs/spikes/ui-look/recon/capture.mjs
PLAYWRIGHT_CORE=<path to playwright-core> RECON_OUT=/tmp/recon node docs/spikes/ui-look/recon/roles.mjs
docker rm -f hagane-recon-forgejo
```

## The look

### Layout

- **Header:** 49px, full width. It is the chrome surface (`#f4f4f5` light, `#10161d` dark) with a bottom border.
  - Left: logo, then text links (Issues, Pull requests, Milestones, Explore) in 14px with 3px 13px padding.
  - Right: notifications, a create menu (+▾) and the user's 24px avatar menu.
- **Container:** at most 1280px, centred. Gutters are 32px from 1200px up, 16px below that, and 8px below 768px.
- **Mobile, below 768px:**
  - the nav folds into a hamburger;
  - sidebars stack under the main column;
  - the repo tabs overflow into a "⋯" menu;
  - the star, watch and fork buttons lose their labels;
  - the file table drops the commit-message column.
- **Repo header:**
  - repo icon, then `owner / name` (name in 600 weight);
  - on the right, the RSS button and the Watch, Star and Fork button groups, each with a count;
  - the tab row: Code, Issues, PRs, Projects, Releases, Packages, Wiki, Activity, Actions, then Settings pushed right.
  - The active tab gets a 2px underline in the strong text colour and 600 weight. Counters are 11px pills.
- **Footer:** chrome surface, 37px, with a top border. Version and timing on the left; language, licences and API on the right.
- **Two-column pages:** issue and PR pages put a 300px sidebar after the main column. Settings pages put a 240px menu box before the form boxes.

### Type

- **Sans:** the system stack (`-apple-system, "Segoe UI", system-ui, "Noto Sans", Roboto, …`). No web font is downloaded.
- **Mono:** `ui-monospace, SFMono-Regular, "SF Mono", Menlo, …`.
- **Body:** 14px/20px at weight 400.
- **Headings and markdown:**
  - h1 32px/40px;
  - h2 24px/30px;
  - h3 18px;
  - markdown h1 and h2 get a bottom rule.
- **Small text:**
  - buttons 13px (14px for primary buttons) at 500;
  - counters 11px at 500;
  - code 12px/20px;
  - inline code 0.85em on the inset surface with a 4px radius.
- **Weights:** 400 for text, 500 for buttons and box headers, 600 for titles and the active tab. 700 almost never appears.

### Colour

The light theme sits on a zinc grey ramp (`#18181b` text through `#fafafa` boxes) with an orange accent (`#c2410c`). That accent serves as the link colour, the primary button and the active diff counter. The dark theme uses a blue-grey ramp (`#10161d` chrome, `#171e26` page, `#1d262f` boxes, `#242d38` box headers) with a lighter orange accent (`#fb923c`), and black text on that accent.

| Role | Light | Dark |
|---|---|---|
| Page / chrome / box body | `#ffffff` / `#f4f4f5` / `#fafafa` | `#171e26` / `#10161d` / `#1d262f` |
| Text / secondary / muted | `#18181b` / `#3f3f46` / `#52525b` | `#d2e0f0` / `#c0cfe0` / `#aebed0` |
| Link, accent | `#c2410c` | `#fb923c` |
| Border / input border | `#e4e4e7` / `#d4d4d8` | `#242d38` / `#445161` |
| Default button | `#ececee` on `#3f3f46` | `#374351` on `#c0cfe0` |
| Open state | `#15803d`, white text | same |
| Diff add line / word | `#dcfce7` / `#86efac` | `#1b3625` / `#255c39` |
| Diff del line / word | `#fee2e2` / `#fca5a5` | `#432121` / `#783030` |

The full set is in [tokens.json](tokens.json).

**Colour-blind themes** change only the diff colours, so they are a small override layer, not separate themes:
- deuteranopia/protanopia turns additions blue and deletions yellow;
- tritanopia turns additions blue and deletions pink;
- the dark variants change additions only and keep the red deletions.

The "auto" themes follow `prefers-color-scheme`.

### Components

| Component | Measurements |
|---|---|
| Button | 34px tall (33px small), 4px radius, 1px border of 11% black (16% white in dark), 13–14px at 500, padding about 8px 15px. Primary: accent fill and white text (black in dark). Grouped buttons share borders, with a count segment on the right. |
| Input | 4px radius, 1px input border, padding 9.5px 14px. A search input carries an attached "Exact ▾" select and a search button. |
| Box | A 1px border with a 4px radius, and a box-header strip on the chrome surface at 500 weight. Used for the file table, file view, diff file and comment. |
| File table | Rows about 37px tall: icon and name, last-commit subject (secondary), relative time (right-aligned). A latest-commit row on top: avatar, author, SHA pill, subject. |
| Code view | Line numbers in muted text, right-aligned, with 0 5px padding. Code is 12px/20px mono on the box-body surface. A markdown file opens rendered, with a source/rendered toggle in the file header. |
| Diff | Unified by default; split is optional. A hunk header strip on the inset surface. Add and delete lines are tinted, changed words are a stronger tint, and the file-tree sidebar is on the left. |
| Label | 4px radius and 13px at 500, filled with the label's own colour; text goes black or white by luminance. |
| State badge | A pill with an icon. "Open" is white on `#15803d`. The merged and closed states weren't seeded, so they aren't measured. |
| Timeline | A 40px avatar beside a comment box. Events are small icon circles on a vertical rule. |
| Tabs | An underline style for repo tabs; a boxed (tabular) style for PR Conversation, Commits and Files changed. |
| Dropdown menu | 4px radius with the popover shadow `0 6px 18px rgba(0,0,0,.376)`. |
| Heatmap | 53×7 squares; the empty level is `#d4d4d8` at 60%, then four orange steps. |

### Icons

The SVG icons are Primer **Octicons** (MIT, GitHub): 69 of the 70 SVGs on the tree page. They are 16px inline, plus 24px in places. The SPA can depend on `@primer/octicons` directly, or vendor the subset it uses, under the MIT licence. That is allowed because Octicons are not Forgejo's code. The logo is Forgejo's and is not used.

## Contrast (WCAG 2.2 AA)

Every text node was checked against its effective background: 4.5:1 for normal text, 3:1 for large text.

**UI colours that fail and need changing:**

| Where | Colours | Ratio | Change |
|---|---|---|---|
| Light: "N changed files" in a diff header | `#ca8a04` on white | 2.94 | Use the text colour with a yellow icon, or a darker amber (at least `#a16207`). |
| Dark: "N additions" / "N deletions" in the commit summary | `#15803d` / `#b91c1c` on `#171e26` | 3.35 / 2.60 | Use the dark diff-stat colours, which pass (`oklch(.68 .19 145)` at 6.3, `oklch(.68 .19 27)` at 5.4). |
| Light: a teal team button | white on `#0d9488` | 3.74 | A darker teal (at least `#0f766e`), or the default button. |
| Light: muted text inside inline code | `#6a737d` on `#ececee` | 4.08 | This is syntax colour leaking into inline code; see below. |

**Syntax highlighting fails throughout.** The page counts are code-page text nodes, mostly repeated tokens:
- **Light** (326 failures on one Go file):
  - keyword red `#d73a49` on the `#fafafa` code box: 4.38;
  - string green `#22863a`: 4.43 (4.21 on an added line);
  - teal `#009999`: 3.34.
- **Dark:**
  - comment grey `#777e94` on `#1d262f`: 3.79 (3.25 on an added line);
  - blue `#649bc4` on an added line: 4.39.

These are near-misses on the box background and get worse on diff tints. Hagane needs its own syntax palette in both themes, checked against the box surface *and* each diff tint. That suits a clean room anyway: the token-to-colour map is ours to write.

Everything else passes in all six themes. That covers body text, the muted and secondary greys, links, both primary buttons, white on the open-state green (5.0), the diff stat colours, and the dark text on the dark-theme accent.

## Pages and the API

The S2 pages, what feeds them today, and what is missing. ✓ means the spec has it.

| Page | Spec today | Missing |
|---|---|---|
| **Shell** (header, user menu) | – | **`GET /user`**: login, display name and avatar, for the menu and to know who is signed in. **Avatars** in general: no user, org or commit-author avatar URL anywhere. |
| **Sign-in** | `GET /login/{idp}` | **A public list of the enterprise's IdPs** to render the sign-in buttons. |
| **Dashboard** | `listOrgRepositories` | **`GET /user/repos`** (only `POST` exists) and **`GET /user/orgs`**. The activity feed waits for events in S3. |
| **Org home, teams** | `listOrgRepositories`, teams ✓ | **`GET /orgs/{org}`**: full name, description, avatar, visibility. **Org members.** |
| **User profile** | – | **`GET /users/{login}`** and that user's repos. |
| **Repo header** | `getRepository` ✓, `listForks` ✓ | **The viewer's permission on the repo**, to show or hide Settings, Add file, Fork and delete. Without it the SPA guesses and gets 403s. The star, watch and fork counts come later (stars and watches aren't in v1 scope yet). |
| **Repo home** | `getTree` with `count_commits` and `readme` ✓ | **Branch and tag counts** (lists are paginated and carry no total). **Clone URLs** (HTTP, SSH), from server config. **Rendered README** (see below). The language bar and repo size come later, from gitdb. |
| **Tree, blob, raw, blame** | ✓ (`getTree`, `getBlob`, `getRawBlob`, `getBlame`) | **Syntax highlighting** (decision below). The **ref selector needs tags.** |
| **Commit history** (the "N commits" link, and History on tree and blob) | – | **`listCommits`**: from a ref, optionally path-filtered, with cursor pages. This is the largest gap for a code browser. gitdb has `CommitService.ListCommits`. |
| **Commit** | `getCommit` ✓ | Signature verification status is S3 (signed commits). |
| **Branches** | `listBranches` ✓ | Ahead/behind against the default branch, per branch. |
| **Tags, releases** | – | **`listTags`**; releases are S3. |
| **Compare** | `compareCommits`, `listCompareFiles` ✓ | – |
| **Repo settings** | `updateRepository`, topics, properties, transfer ✓ | Branch protection waits for the rules engine; collaborators wait until teams are the only grant. |
| **User settings** | git tokens, approvals ✓ | Sessions and sign-in history (the audit log has them). |

**Markdown.** README, issue and comment bodies, and `.md` blobs need rendering. [ui-security.md](../../research/ui-security.md) already places this as a single server-sanitized HTML path inserted by one DOMPurify plus Trusted Types component. What's missing is the operation: either a `rendered_html` field on `TreeView.readme` and `BlobView` (with a `render=true` query), or `POST /markdown` for previews. I'd do both: the field for pages, because it saves a round trip, and the endpoint for the comment editor's preview tab in S3.

**Syntax highlighting.** I recommend the server (Chroma) over the client (Shiki or highlight.js):
- it keeps a large grammar bundle out of the SPA (the supply-chain rule);
- it highlights once per blob generation, which the existing ETags already cache;
- it can return **tokens, not HTML**: line → `[{class, text}]`. The SPA then renders them with `{{ }}` interpolation, and none of it goes through `v-html`.

The palette is then just our CSS classes, which takes care of the contrast fix.

## What this sets for the SPA

- **Theming:** CSS custom properties on `:root[data-theme=light|dark]`, generated from `tokens.json`.
  - `auto` comes from `prefers-color-scheme`.
  - Colour-blind themes are one more attribute (`data-cvd`) that overrides only the diff tokens.
  - That works under a strict CSP: no inline styles, and no runtime CSS-in-JS.
- **No component framework.** Fomantic is what makes Forgejo's markup heavy, and its look is easy to rebuild. About 15 base components cover the S2 pages: Button, ButtonGroup, Input, Select, Dropdown, Box, Tabs, Label, Counter, Avatar, Icon, FileTable, CodeView, Diff and Timeline.
- **Layout:** one `AppShell` (header, container, footer) and a `RepoLayout` (repo header and tabs) around the page components. Breakpoints are 768px and 1200px.

## Next

1. **Spec:** add `GET /user`, viewer permissions on `Repository`, `listCommits`, `listTags`, `GET /orgs/{org}`, `GET /users/{login}`, `GET /user/repos`, avatars, a public IdP list, and rendered markdown and highlight tokens on the code views.
2. **Scaffold:** Vue 3, Vite and vue-router on pnpm (release-age delay, no install scripts), embedded in the binary and served at `/`, with `web/src/api` as it is. Generate `web/src/styles/tokens.css` from `tokens.json` in `make generate`.
3. **Syntax palette:** pick colours for about 12 token classes that pass 4.5:1 on the box surface and on all diff tints, in both themes, and add them to `tokens.json`.
4. **Base components, then the shell and the code browser** (repo home, tree, blob, blame, commit, compare). Each page is checked against its recon screenshot side by side, and contrast is checked in CI with the same in-page check.
