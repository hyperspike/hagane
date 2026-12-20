#!/usr/bin/env python3
"""Generate the architecture block diagrams as draw.io files.

Writes each diagram to img/<name>.drawio. scripts/render-diagrams.sh then
converts every .drawio under img/ to <name>.drawio.png, which the docs embed.
The PNGs embed their diagram, so they open for editing in draw.io, but edits
made by hand are lost the next time this script runs: change the diagram here.

    python3 scripts/diagrams.py          # write img/*.drawio
    make diagrams                        # write, then render the PNGs

Same approach and palette style as forge-operator's hack/diagrams/generate.py.

Boxes carry vendor icons (icons=("postgresql",)), by file stem from the shared
icons repo, ~/code/hyperspike/icons, a sibling of this repo's parent; set
ICONS_DIR to point elsewhere. The SVGs are embedded in the .drawio files as
data URIs, so rendering and the docs build do not need that repo. An icon is a
child cell of its box and moves with it in draw.io.
"""

import base64
import functools
import os
import sys
from pathlib import Path
from xml.sax.saxutils import escape

ROOT = Path(__file__).resolve().parents[1]
OUT = ROOT / "img"
ICONS = Path(os.environ.get("ICONS_DIR", ROOT.parents[1] / "icons"))

# One palette across the set: a colour per system.
FORGE = "fillColor=#d5e8d4;strokeColor=#82b366;"
GITDB = "fillColor=#dae8fc;strokeColor=#6c8ebf;"
CODEBOARD = "fillColor=#fff2cc;strokeColor=#d6b656;"
SPEC = "fillColor=#ffe6cc;strokeColor=#d79b00;"
IDENTITY = "fillColor=#e1d5e7;strokeColor=#9673a6;"
BACKING = "fillColor=#f5f5f5;strokeColor=#666666;"
AUDIT = "fillColor=#f8cecc;strokeColor=#b85450;"
EXTERNAL = "fillColor=#ffffff;strokeColor=#999999;dashed=1;"
LATER = "fillColor=#ffffff;strokeColor=#82b366;dashed=1;fontColor=#555555;"

BOX = "rounded=1;whiteSpace=wrap;html=1;arcSize=8;fontSize=13;"
DB = ("shape=cylinder3;whiteSpace=wrap;html=1;boundedLbl=1;backgroundOutline=1;"
      "size=8;fontSize=13;")
GROUP = ("rounded=1;whiteSpace=wrap;html=1;arcSize=3;verticalAlign=top;"
         "align=left;spacingLeft=10;spacingTop=4;fontStyle=1;fontSize=13;")
NOTE = "text;html=1;whiteSpace=wrap;align=left;verticalAlign=top;fontColor=#666666;fontSize=12;"
EDGE = ("edgeStyle=orthogonalEdgeStyle;rounded=1;html=1;endArrow=block;"
        "endFill=1;fontSize=11;labelBackgroundColor=#ffffff;")
DASHED = EDGE + "dashed=1;"
# draw.io style values cannot contain ';', so the data URI leaves out the
# ';base64' marker; draw.io reads the payload as base64 anyway.
ICON_STYLE = "shape=image;html=1;imageAspect=1;aspect=fixed;editable=0;image="
ICON_GAP = 6


@functools.cache
def icon_uri(name):
    path = ICONS / f"{name}.svg"
    if not path.is_file():
        sys.exit(f"diagrams: no icon {name!r} at {path}; clone the icons repo or set ICONS_DIR")
    return "data:image/svg+xml," + base64.b64encode(path.read_bytes()).decode("ascii")


class Diagram:
    """Collects cells and renders a single-page draw.io file."""

    def __init__(self, name, title):
        self.name, self.title = name, title
        self.cells, self.next_id = [], 1

    def _id(self):
        self.next_id += 1
        return f"c{self.next_id}"

    def _cell(self, label, x, y, w, h, style, parent="1"):
        cid = self._id()
        self.cells.append(
            f'<mxCell id="{cid}" value="{escape(label, {chr(34): "&quot;"})}" '
            f'style="{style}" vertex="1" parent="{parent}">'
            f'<mxGeometry x="{x}" y="{y}" width="{w}" height="{h}" as="geometry"/></mxCell>')
        return cid

    def _vertex(self, label, x, y, w, h, style, icons=(), corner=False, bottom=False):
        """A box with its icons as child cells: groups get them in the
        top-right corner; bottom=True puts them in a row along the bottom,
        for tall boxes whose text needs the full width; other boxes get them
        on the left, centred vertically, with the label pushed right."""
        if corner:
            size = 24
        elif bottom:
            size = 24
            style += f"spacingBottom={size + 8};"
        else:
            size = 28 if h >= 55 else (24 if h >= 45 else 20)
            if icons:
                style += f"spacingLeft={8 + len(icons) * (size + ICON_GAP)};"
        cid = self._cell(label, x, y, w, h, style)
        for i, name in enumerate(icons):
            if corner:
                ix, iy = w - (len(icons) - i) * (size + ICON_GAP) - 4, 6
            elif bottom:
                span = len(icons) * size + (len(icons) - 1) * ICON_GAP
                ix, iy = (w - span) / 2 + i * (size + ICON_GAP), h - size - 8
            else:
                ix, iy = 10 + i * (size + ICON_GAP), (h - size) / 2
            self._cell("", ix, iy, size, size, ICON_STYLE + icon_uri(name), parent=cid)
        return cid

    def box(self, label, x, y, w, h, colors, icons=(), bottom=False):
        return self._vertex(label, x, y, w, h, BOX + colors, icons, bottom=bottom)

    def db(self, label, x, y, w, h, colors=BACKING, icons=()):
        return self._vertex(label, x, y, w, h, DB + colors, icons)

    def group(self, label, x, y, w, h, colors, icons=()):
        return self._vertex(label, x, y, w, h, GROUP + colors, icons, corner=True)

    def note(self, label, x, y, w, h):
        return self._vertex(label, x, y, w, h, NOTE)

    def edge(self, src, dst, label="", style=EDGE, exit=None, entry=None, points=()):
        cid = self._id()
        extra = ""
        if exit:
            extra += f"exitX={exit[0]};exitY={exit[1]};exitDx=0;exitDy=0;"
        if entry:
            extra += f"entryX={entry[0]};entryY={entry[1]};entryDx=0;entryDy=0;"
        pts = ""
        if points:
            pts = ('<Array as="points">'
                   + "".join(f'<mxPoint x="{px}" y="{py}"/>' for px, py in points)
                   + "</Array>")
        self.cells.append(
            f'<mxCell id="{cid}" value="{escape(label, {chr(34): "&quot;"})}" '
            f'style="{style}{extra}" edge="1" parent="1" source="{src}" target="{dst}">'
            f'<mxGeometry relative="1" as="geometry">{pts}</mxGeometry></mxCell>')
        return cid

    def xml(self):
        body = "\n        ".join(self.cells)
        return f"""<mxfile host="architecture/sdlc scripts/diagrams.py">
  <diagram id="{self.name}" name="{escape(self.title)}">
    <mxGraphModel grid="0" page="0" background="#ffffff" math="0" shadow="0">
      <root>
        <mxCell id="0"/>
        <mxCell id="1" parent="0"/>
        {body}
      </root>
    </mxGraphModel>
  </diagram>
</mxfile>
"""


def architecture():
    """README §3: the target architecture."""
    d = Diagram("architecture", "Target architecture")

    # Clients, across the top, above what they talk to.
    dev = d.box("<b>Developers</b><br>git + browser", 320, 20, 170, 55, EXTERNAL, icons=('git', 'laptop'))
    runners = d.box("<b>Runners</b><br>CI + agent sandboxes;<br>clone via the gitdb router",
                    505, 15, 170, 65, EXTERNAL)
    agents = d.box("<b>Agents</b><br>Claude Code, ForgeAgent, AgentRun", 690, 20, 355, 55,
                   EXTERNAL, icons=('claude',))
    waf = d.box("<b>forge-waf</b> (Coraza): https, git", 320, 100, 170, 35, EXTERNAL, icons=('coraza',))

    # Left column: outside systems and storage.
    uc = d.box("<b>User-content origin</b><br>raw files, attachments", 20, 20, 240, 55, EXTERNAL)
    spec = d.box("<b>OpenAPI spec</b>: source of truth.<br>Generates handlers, SPA types,<br>"
                 "MCP tools and clients", 20, 170, 240, 75, SPEC, icons=('openapi',))
    s3 = d.db("<b>Object storage</b><br>S3: LFS, attachments,<br>artifacts, logs", 20, 355, 240,
              85, icons=('aws-s3',))
    oci = d.box("<b>OCI registry</b><br>separate service (after v1)", 20, 470, 240, 55, LATER, icons=('oci',))
    d.box("<b>forge-operator</b><br>deploys forge, gitdb and Codeboard;<br>"
          "bot, runner and agent CRDs", 20, 640, 240, 75, BACKING, icons=('kubernetes',))
    del oci

    # Right column.
    gw = d.box("<b>Model gateway</b><br>agentgateway / LiteLLM", 1100, 20, 260, 55, EXTERNAL, icons=('agentgateway',))
    idp = d.box("<b>Customer IdP</b><br>OIDC, SCIM 2.0; SPIRE", 1100, 275, 260, 60, IDENTITY, icons=('openid', 'spire'))
    siem = d.box("<b>SIEM</b><br>audit stream", 1100, 455, 260, 55, AUDIT, icons=('splunk',))

    # The forge.
    d.group("Forge: new code, stateless pods", 300, 150, 760, 400, FORGE, icons=('go',))
    spa = d.box("<b>Vue 3 SPA</b><br>generated TS types", 320, 190, 170, 60, FORGE, icons=('vue', 'typescript'))
    run = d.box("<b>Runner service</b><br>actions-proto runner.v1", 505, 190, 170, 60, FORGE, icons=('grpc',))
    pub = d.box("<b>/api/v1</b><br>tokens, OAuth, SPIFFE", 690, 190, 170, 60, FORGE, icons=('openapi',))
    mcp = d.box("<b>MCP</b><br>spec tools + Codeboard tools", 875, 190, 170, 60, FORGE, icons=('mcp',))
    ui = d.box("<b>/api/ui</b><br>cookie + CSRF", 320, 275, 170, 60, FORGE)
    ident = d.box("<b>Identity and policy</b><br>OIDC, SCIM, custom roles, rules engine",
                  505, 275, 540, 60, FORGE, icons=('openid', 'spire'))
    core = d.box("<b>Domain services</b><br>repos, issues, PRs, reviews, merge queue, "
                 "Actions, agents", 320, 360, 725, 60, FORGE)
    outbox = d.box("<b>Event outbox + workers</b><br>webhooks, notifications, push",
                   320, 450, 210, 70, FORGE, icons=('standardwebhooks',))
    fpg = d.db("<b>Postgres</b><br>sqlc, RLS by tenant", 560, 445, 220, 80, icons=('postgresql',))
    audit = d.box("<b>Audit log</b><br>hash-chained", 810, 450, 235, 70, AUDIT, icons=('lock',))

    # gitdb.
    d.group("gitdb", 300, 590, 760, 220, GITDB, icons=('git',))
    router = d.box("<b>router</b><br>SSH / HTTPS git, receive-pack tee", 320, 630, 355, 60, GITDB, icons=('git',))
    gapi = d.box("<b>gRPC git API</b>: gitdb.git.v1<br>refs, trees, diff, blame, merge, events",
                 690, 630, 355, 60, GITDB, icons=('grpc',))
    nodes = d.db("<b>nodes ×3</b><br>NVMe, quorum 2", 320, 715, 355, 80, GITDB, icons=('nvme',))
    gpg = d.db("<b>Postgres</b><br>refs, generation, ref_log", 690, 715, 355, 80, GITDB, icons=('postgresql',))

    # Codeboard, beside gitdb.
    d.group("Codeboard: headless", 1100, 590, 260, 280, CODEBOARD)
    cbapi = d.box("<b>MCP + gRPC</b><br>graph, impact, memory", 1120, 630, 220, 55, CODEBOARD, icons=('mcp', 'grpc'))
    ingest = d.box("<b>ingest worker</b>", 1120, 715, 220, 45, CODEBOARD)
    d.db("<b>Postgres</b><br>pgvector, pgGraph", 1120, 785, 220, 70, CODEBOARD, icons=('postgresql',))

    d.edge(dev, waf)
    d.edge(dev, uc, style=DASHED, exit=(0, 0.5), entry=(1, 0.5))
    d.edge(waf, spa)
    d.edge(waf, router, "", exit=(0, 0.5), entry=(0, 0.5),
           points=((295, 117), (295, 660)))
    d.edge(runners, run)
    d.edge(agents, pub, "REST", exit=(0.25, 1), entry=(0.5, 0))
    d.edge(agents, mcp, "MCP", exit=(0.75, 1), entry=(0.5, 0))
    d.edge(agents, gw, exit=(1, 0.5), entry=(0, 0.5))
    d.edge(spa, ui)
    d.edge(ui, core, exit=(0.5, 1), entry=(0.117, 0))
    d.edge(run, core, exit=(0.5, 1), entry=(0.372, 0), points=((590, 345),))
    d.edge(pub, ident, exit=(0.5, 1), entry=(0.343, 0))
    d.edge(ident, core, exit=(0.5, 1), entry=(0.628, 0))
    d.edge(idp, ident, "OIDC, SCIM", exit=(0, 0.5), entry=(1, 0.5))
    d.edge(mcp, cbapi, "", exit=(1, 0.5), entry=(0.5, 0),
           points=((1085, 220), (1085, 570), (1230, 570)))
    d.edge(core, outbox, exit=(0.15, 1), entry=(0.5, 0))
    d.edge(core, fpg, exit=(0.47, 1), entry=(0.5, 0))
    d.edge(core, audit, exit=(0.85, 1), entry=(0.5, 0))
    d.edge(core, s3, exit=(0, 0.5), entry=(1, 0.5), points=((290, 390), (290, 397)))
    d.edge(core, gapi, "gRPC", exit=(1, 0.5), entry=(1, 0.5), points=((1070, 390), (1070, 660)))
    d.edge(audit, siem, exit=(1, 0.5), entry=(0, 0.5))
    d.edge(router, core, "authz, pre-receive", style=DASHED, exit=(0.634, 0), entry=(0.31, 1),
           points=((545, 560),))
    d.edge(router, nodes)
    d.edge(gapi, gpg)
    d.edge(router, gpg, "ref CAS", exit=(1, 0.8), entry=(0, 0.3))
    d.edge(gpg, outbox, "ref_log stream", exit=(0.2, 1), entry=(0, 0.5),
           points=((761, 825), (280, 825), (280, 485)))
    d.edge(gpg, ingest, "events", exit=(1, 0.3), entry=(0, 0.5),
           points=((1080, 739), (1080, 737)))
    d.edge(ingest, gapi, "trees, blobs", exit=(0.5, 0), entry=(1, 0.2), style=DASHED,
           points=((1230, 700), (1092, 700), (1092, 642)))
    del spec
    return d


def tenancy():
    """README §4.4 and §4.9: tenancy, visibility and layered policy."""
    d = Diagram("tenancy", "Tenancy, visibility and layered policy")
    d.group("Cell: region-pinned (e.g. EU). Per-tenant hostnames and OIDC issuer; no "
            "cross-cell joins", 20, 20, 1000, 520, BACKING)
    ent_group = d.group("Enterprise = tenant (RLS key). KEK in the customer's KMS or HSM", 40, 60, 600, 460,
            IDENTITY)
    for i, org in enumerate(("Org A", "Org B")):
        x = 60 + i * 290
        d.group(f"{org}: teams, custom roles, per-org DEK", x, 100, 270, 300, FORGE)
        d.box("<b>repo</b>: public<br>anyone", x + 20, 140, 230, 50, FORGE, icons=('git',))
        d.box("<b>repo</b>: limited<br>any signed-in user in the cell", x + 20, 205, 230, 50,
              FORGE, icons=('git',))
        d.box("<b>repo</b>: internal<br>any member of the enterprise", x + 20, 270, 230, 50,
              FORGE, icons=('git',))
        d.box("<b>repo</b>: private<br>org members with a role", x + 20, 335, 230, 50, FORGE, icons=('git',))
    d.box("<b>Managed users</b>: provisioned by SCIM, usernames scoped to the enterprise.<br>"
          "<b>Bots</b>: SPIFFE IDs. <b>Agents</b>: act on behalf of a user, per-run tokens.",
          60, 420, 560, 80, IDENTITY, icons=('openid', 'spire'))

    d.group("Rules engine: most restrictive layer wins", 670, 60, 330, 460, AUDIT)
    ent = d.box("<b>Enterprise policies + rulesets</b><br>enforced / default / delegated",
                690, 100, 290, 60, AUDIT)
    org = d.box("<b>Org rulesets</b><br>where delegated", 690, 185, 290, 55, AUDIT)
    repo = d.box("<b>Repo rulesets</b><br>where delegated; targeted by<br>custom properties",
                 690, 265, 290, 70, AUDIT)
    d.note("Covers: branch and tag rules, push rules, required checks and "
                    "workflows, review tiers, merge queue, agent operations "
                    "(allow / approve / deny), retention and legal hold. Bypass actors and "
                    "dry-run.", 690, 425, 290, 90)
    req = d.box("<b>Evaluated on every request</b><br>principal, role, IP, session, agent mode",
                690, 355, 290, 55, AUDIT)
    d.edge(ent, org)
    d.edge(org, repo)
    d.edge(repo, req, exit=(0.5, 1), entry=(0.5, 0), points=())

    idp = d.box("<b>Customer IdP</b><br>OIDC sign-in, SCIM provisioning,<br>conditional access",
                1080, 100, 230, 75, IDENTITY, icons=('openid',))
    kms = d.box("<b>Customer KMS / HSM</b><br>KEK: revoking it locks the tenant", 1080, 220,
                230, 60, IDENTITY, icons=('aws-kms',))
    pg = d.db("<b>Postgres RLS</b><br>tenant_id + visibility predicates,<br>"
              "same function as the API", 1080, 330, 230, 90, icons=('postgresql',))
    d.edge(idp, ent, "", exit=(0, 0.5), entry=(1, 0.5),
           points=((1040, 137), (1040, 130)))
    d.edge(kms, ent_group, "envelope keys: per-org DEKs", style=DASHED, exit=(0.5, 1),
           entry=(0.5, 1), points=((1195, 300), (1060, 300), (1060, 570), (340, 570)))
    d.edge(req, pg, exit=(1, 0.5), entry=(0, 0.5), points=((1040, 382), (1040, 375)))
    return d


def events():
    """README §4.5: event sources, the stream and its consumers."""
    d = Diagram("events", "Events")
    push = d.box("<b>git push</b><br>gitdb router, quorum commit", 20, 60, 220, 55, GITDB, icons=('git',))
    reflog = d.db("<b>gitdb ref_log</b><br>sequenced; StreamRefUpdates", 20, 150, 220, 75, GITDB, icons=('postgresql',))
    api = d.box("<b>API call</b><br>issue, PR, review, merge, admin", 20, 290, 220, 55, FORGE, icons=('openapi',))
    tx = d.box("<b>Domain transaction</b><br>state change + outbox row<br>(+ audit row), one commit",
               20, 380, 220, 70, FORGE, icons=('postgresql',))
    d.edge(push, reflog, exit=(0.5, 1), entry=(0.5, 0))
    d.edge(api, tx, exit=(0.5, 1), entry=(0.5, 0))

    pw = d.box("<b>Push worker</b><br>push, create, delete events;<br>PR sync, keyword close,<br>"
               "release sync", 300, 140, 220, 95, FORGE)
    d.edge(reflog, pw, exit=(1, 0.5), entry=(0, 0.5))

    stream = d.box("<b>Event stream</b><br>Postgres outbox + gRPC cursor streams<br>"
                   "(NATS JetStream if fan-out grows)<br><br>at least once, sequenced,<br>"
                   "schemas in the OpenAPI spec,<br>actor + on-behalf-of, tenant id",
                   580, 200, 260, 170, SPEC, icons=('postgresql', 'grpc', 'nats'),
                   bottom=True)
    d.edge(pw, stream, "outbox rows", exit=(1, 0.5), entry=(0, 0.25))
    d.edge(tx, stream, exit=(1, 0.5), entry=(0, 0.75), points=((560, 415), (560, 327)))

    consumers = [
        ("<b>Actions</b> triggers", FORGE, ()),
        ("<b>Webhooks</b>: signed (Standard Webhooks), retry, dead letter", FORGE,
         ("standardwebhooks",)),
        ("<b>Notifications + mail</b>: recipient read check", FORGE, ()),
        ("<b>Activity feed</b>", FORGE, ()),
        ("<b>Search index</b>: tsvector, pg_trgm", FORGE, ("postgresql",)),
        ("<b>Codeboard ingest</b>", CODEBOARD, ("mcp",)),
        ("<b>forge-operator</b>", BACKING, ("kubernetes",)),
        ("<b>Usage metering</b>", BACKING, ()),
    ]
    for i, (label, colors, icons) in enumerate(consumers):
        y = 20 + i * 62
        c = d.box(label, 900, y, 320, 48, colors, icons)
        d.edge(stream, c, exit=(1, 0.5), entry=(0, 0.5))

    alog = d.box("<b>Audit log</b><br>own catalogue, hash-chained;<br>read/clone class "
                 "batch-anchored", 300, 520, 260, 70, AUDIT, icons=('lock',))
    siem = d.box("<b>Push to SIEM</b><br>HTTPS/JSON, syslog, Splunk HEC", 640, 485, 240, 60, AUDIT, icons=('splunk',))
    lake = d.box("<b>Pull: Iceberg on S3</b><br>Parquet, SSE-KMS (tenant or customer key),<br>"
                 "OIDC federation; REST catalog later", 640, 565, 380, 70, AUDIT, icons=('iceberg', 'parquet', 'aws-s3'))
    d.edge(alog, lake, exit=(1, 0.75), entry=(0, 0.5))
    d.edge(tx, alog, exit=(0.5, 1), entry=(0, 0.5), points=((130, 555),))
    d.edge(push, alog, "read + clone events", style=DASHED, exit=(0, 0.5), entry=(0, 0.8),
           points=((10, 87), (10, 610), (280, 610), (280, 576)))
    d.edge(alog, siem, exit=(1, 0.5), entry=(0, 0.5))
    return d


def api_first():
    """README §4.3: one spec generates the code."""
    d = Diagram("api-first", "API-first code generation")
    spec = d.box("<b>OpenAPI 3.0 spec</b><br>files per domain, bundled by Redocly<br><br>"
                 "x-permission, x-surface,<br>x-audit, x-agent", 20, 150, 240, 130, SPEC, icons=('openapi',))
    gates = d.box("<b>CI gates</b><br>Spectral / Redocly lint, oasdiff breaking,<br>"
                  "every operation has x-permission", 20, 330, 240, 80, AUDIT)
    d.edge(spec, gates, exit=(0.5, 1), entry=(0.5, 0))

    gens = [
        ("<b>oapi-codegen</b> strict server: Go handlers + models", FORGE, ("go",)),
        ("<b>oapi-codegen</b> client: operator, Codeboard adapter, CLI", BACKING, ("go",)),
        ("<b>openapi-typescript + openapi-fetch</b>: SPA types", FORGE,
         ("typescript", "vue")),
        ("<b>MCP tools</b>, per operation, filtered by tag", CODEBOARD, ("mcp",)),
        ("<b>Authz + audit table</b> from x-permission, x-audit", AUDIT, ("lock",)),
        ("<b>Event + webhook schemas</b>", SPEC, ("standardwebhooks",)),
    ]
    ids = []
    for i, (label, colors, icons) in enumerate(gens):
        c = d.box(label, 330, 20 + i * 68, 330, 52, colors, icons)
        d.edge(spec, c, exit=(1, 0.5), entry=(0, 0.5))
        ids.append(c)

    d.group("Forge process", 730, 20, 330, 400, FORGE, icons=('go',))
    v1 = d.box("<b>/api/v1</b><br>tokens, OAuth, SPIFFE", 750, 60, 140, 60, FORGE, icons=('openapi',))
    ui = d.box("<b>/api/ui</b><br>cookie + CSRF", 900, 60, 140, 60, FORGE, icons=('vue',))
    mw = d.box("<b>Middleware</b><br>authn, x-permission check, audit,<br>"
               "agent approval mode, rate limits", 750, 150, 290, 70, FORGE, icons=('lock',))
    h = d.box("<b>Generated strict handlers</b><br>(shared by both mounts)", 750, 245, 290, 55,
              FORGE)
    svc = d.box("<b>Domain services</b><br>sqlc + RLS, gitdb gRPC", 750, 330, 290, 60, FORGE, icons=('postgresql', 'grpc'))
    d.edge(v1, mw, exit=(0.5, 1), entry=(0.25, 0))
    d.edge(ui, mw, exit=(0.5, 1), entry=(0.75, 0))
    d.edge(mw, h, exit=(0.5, 1), entry=(0.5, 0))
    d.edge(h, svc, exit=(0.5, 1), entry=(0.5, 0))
    d.edge(ids[0], h, style=DASHED, exit=(1, 0.5), entry=(0, 0.5),
           points=((700, 46), (700, 272)))
    d.edge(ids[4], mw, style=DASHED, exit=(1, 0.5), entry=(0, 0.5),
           points=((710, 318), (710, 185)))
    return d


DIAGRAMS = [architecture, tenancy, events, api_first]


def main():
    OUT.mkdir(parents=True, exist_ok=True)
    for build in DIAGRAMS:
        d = build()
        path = OUT / f"{d.name}.drawio"
        path.write_text(d.xml())
        print(f"wrote {path.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
