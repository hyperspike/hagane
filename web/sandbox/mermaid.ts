// Mermaid, in a sandbox: this page is served with `sandbox allow-scripts`
// (web/web.go), so it runs at an opaque origin, with no access to the
// parent page, its cookies or its storage. Mermaid's code and the diagram's
// text stay in here (docs/research/ui-security.md §2.2). The parent
// (web/src/lib/diagrams.ts) sends the text once this page says it's ready;
// this page sends back the height it needs, or that it couldn't draw it.
import mermaid from "mermaid";

type Request = { type: "hagane-mermaid"; source: string; dark: boolean };
const MAX_SOURCE = 50_000;
const el = document.getElementById("diagram")!;

function tell(msg: object) {
  // The parent's origin can't be named from an opaque one, and what goes
  // there is only a height or an error.
  window.parent.postMessage({ type: "hagane-mermaid", ...msg }, "*");
}

function fail(message: string) {
  el.replaceChildren();
  const p = document.createElement("p");
  p.className = "error";
  p.textContent = message;
  el.append(p);
  tell({ error: message });
}

let drawn = false;
window.addEventListener("message", async (e: MessageEvent<Request>) => {
  if (e.source !== window.parent || drawn || e.data?.type !== "hagane-mermaid" || typeof e.data.source !== "string") return;
  drawn = true;
  if (e.data.source.length > MAX_SOURCE) return fail("This diagram is too large to draw.");
  mermaid.initialize({ startOnLoad: false, securityLevel: "stricter", theme: e.data.dark ? "dark" : "default" });
  try {
    const { svg } = await mermaid.render("diagram-svg", e.data.source);
    const doc = new DOMParser().parseFromString(svg, "image/svg+xml");
    const root = doc.documentElement;
    if (root.nodeName !== "svg") throw new Error("Mermaid drew no SVG.");
    el.replaceChildren(document.importNode(root, true));
  } catch (x) {
    return fail(x instanceof Error ? x.message : String(x));
  }
  const size = () => tell({ height: Math.ceil(document.documentElement.scrollHeight) });
  new ResizeObserver(size).observe(document.body);
  size();
});
tell({ ready: true });
