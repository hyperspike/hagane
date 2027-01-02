// Dragging by touch (and pen), which the browser's drag and drop doesn't
// do in most browsers: a press held still for HOLD_MS picks the item up;
// a press that moves first is a scroll, and the browser has it. While an
// item is held the page doesn't scroll under the finger, except near the
// edges of what scrolls, which scroll towards the finger. Lifting drops.
// What a pick-up, a move and a drop mean is the caller's (mover.ts).

/** How long a press is held still before it picks the item up. */
export const HOLD_MS = 350;
/** How far a press may wander, in CSS pixels, and still be held still. */
export const SLOP = 8;
/** The band along a scroller's edge that scrolls it, and its fastest, in pixels a frame. */
export const EDGE = 48;
export const MAX_SPEED = 16;

/** Whether a press has moved too far to be a hold. */
export const wandered = (dx: number, dy: number, slop = SLOP) => dx * dx + dy * dy > slop * slop;

/**
 * How fast to scroll along one axis with the pointer at p, in a scroller
 * from lo to hi: negative towards lo, positive towards hi, faster nearer
 * the edge and fastest at it or past it, and 0 away from the edges. A
 * scroller too small for two bands shares itself between them.
 */
export function edgeSpeed(p: number, lo: number, hi: number, edge = EDGE, max = MAX_SPEED): number {
  const band = Math.min(edge, (hi - lo) / 2);
  if (band <= 0) return 0;
  if (p < lo + band) return -Math.ceil((max * Math.min(lo + band - p, band)) / band);
  if (p > hi - band) return Math.ceil((max * Math.min(p - (hi - band), band)) / band);
  return 0;
}

/**
 * Whether a press on this element should be left alone: one where text is
 * typed or chosen. A button or a link is pressed as the item is: a tap is
 * still a tap, and a hold picks the item up (and isn't also a click).
 */
export function isControl(el: Element | null): boolean {
  return !!el?.closest("input, textarea, select, [contenteditable]:not([contenteditable=false])");
}

export interface TouchDragHandlers {
  /** The hold is done: pick the item up. False to refuse. */
  start: () => boolean;
  /** The held item is over (x, y), in client coordinates. */
  move: (x: number, y: number) => void;
  /** Lifted at (x, y). */
  drop: (x: number, y: number) => void;
  /** The gesture ended without a drop (cancelled by the browser). */
  cancel: () => void;
}

type Axis = "x" | "y";
function scrolls(el: Element, axis: Axis): boolean {
  const s = getComputedStyle(el);
  const o = axis === "x" ? s.overflowX : s.overflowY;
  if (o !== "auto" && o !== "scroll") return false;
  return axis === "x" ? el.scrollWidth > el.clientWidth : el.scrollHeight > el.clientHeight;
}

const ancestors = (el: Element | null) => {
  const out: Element[] = [];
  for (; el; el = el.parentElement) out.push(el);
  return out;
};

// Scroll, on each axis, the innermost of what scrolls (under the point,
// or around where the press began) that the point is across from and near
// an edge of, or past it; else the page. A finger past a board's edge
// scrolls the board.
function edgeScroll(x: number, y: number, from: Element | null): boolean {
  const els = [...new Set([...ancestors(document.elementFromPoint(x, y)), ...ancestors(from?.isConnected ? from : null)])];
  let moved = false;
  for (const axis of ["x", "y"] as Axis[]) {
    const p = axis === "x" ? x : y;
    const q = axis === "x" ? y : x;
    let done = false;
    for (const el of els) {
      if (done || !scrolls(el, axis)) continue;
      const r = el.getBoundingClientRect();
      if (axis === "x" ? q < r.top || q > r.bottom : q < r.left || q > r.right) continue;
      const v = axis === "x" ? edgeSpeed(p, r.left, r.right) : edgeSpeed(p, r.top, r.bottom);
      if (!v) continue;
      const before = axis === "x" ? el.scrollLeft : el.scrollTop;
      el.scrollBy(axis === "x" ? v : 0, axis === "y" ? v : 0);
      if ((axis === "x" ? el.scrollLeft : el.scrollTop) !== before) moved = done = true;
    }
    if (!done) {
      const v = axis === "x" ? edgeSpeed(p, 0, window.innerWidth) : edgeSpeed(p, 0, window.innerHeight);
      if (v) {
        const before = axis === "x" ? window.scrollX : window.scrollY;
        window.scrollBy(axis === "x" ? v : 0, axis === "y" ? v : 0);
        if ((axis === "x" ? window.scrollX : window.scrollY) !== before) moved = true;
      }
    }
  }
  return moved;
}

// Whether a press is holding an item now.
let holding = false;

/**
 * For a non-passive touchmove listener on each item (the item itself, as
 * a touch's events stay with the element it began on, and the browser
 * decides when the touch begins whether they may stop the page scrolling):
 * while an item is held, the finger moves it, not the page.
 */
export function holdStill(ev: TouchEvent) {
  if (holding && ev.cancelable) ev.preventDefault();
}

/**
 * Follows one press that began with e: a touch or pen pointerdown (a mouse
 * is the browser's drag and drop). Returns whether it is following it.
 */
export function followPress(e: PointerEvent, h: TouchDragHandlers): boolean {
  if (e.pointerType === "mouse" || !e.isPrimary || isControl(e.target as Element | null)) return false;
  const id = e.pointerId;
  // What scrolls around the item, found now: the item may be drawn again elsewhere.
  const from = (e.currentTarget as Element | null)?.parentElement ?? null;
  const x0 = e.clientX;
  const y0 = e.clientY;
  let x = x0;
  let y = y0;
  let held = false;
  let frame = 0;
  const timer = setTimeout(() => {
    if (!h.start()) return stop();
    held = holding = true;
    navigator.vibrate?.(10);
    h.move(x, y);
    frame = requestAnimationFrame(tick);
  }, HOLD_MS);

  function tick() {
    if (!held) return;
    if (edgeScroll(x, y, from)) h.move(x, y);
    frame = requestAnimationFrame(tick);
  }
  function stop() {
    holding = false;
    clearTimeout(timer);
    cancelAnimationFrame(frame);
    window.removeEventListener("pointermove", onMove, true);
    window.removeEventListener("pointerup", onUp, true);
    window.removeEventListener("pointercancel", onCancel, true);
    window.removeEventListener("contextmenu", onMenu, true);
    window.removeEventListener("dragstart", onMenu, true);
  }
  function onMove(ev: PointerEvent) {
    if (ev.pointerId !== id) return;
    x = ev.clientX;
    y = ev.clientY;
    if (held) h.move(x, y);
    else if (wandered(x - x0, y - y0)) stop();
  }
  function onUp(ev: PointerEvent) {
    if (ev.pointerId !== id) return;
    stop();
    if (!held) return;
    held = false;
    // The lift that drops mustn't also be a click on what is under it.
    const swallow = (c: Event) => {
      c.preventDefault();
      c.stopPropagation();
    };
    window.addEventListener("click", swallow, { capture: true, once: true });
    setTimeout(() => window.removeEventListener("click", swallow, true), 400);
    h.drop(ev.clientX, ev.clientY);
  }
  function onCancel(ev: PointerEvent) {
    if (ev.pointerId !== id) return;
    stop();
    if (held) {
      held = false;
      h.cancel();
    }
  }
  // No long-press menu, and no native drag as well as this one.
  function onMenu(ev: Event) {
    ev.preventDefault();
  }
  window.addEventListener("pointermove", onMove, true);
  window.addEventListener("pointerup", onUp, true);
  window.addEventListener("pointercancel", onCancel, true);
  window.addEventListener("contextmenu", onMenu, true);
  window.addEventListener("dragstart", onMenu, true);
  return true;
}
