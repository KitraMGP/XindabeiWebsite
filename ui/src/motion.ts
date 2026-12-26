import { get } from './shell';
import { advance, type Spring } from './spring';
import { createMorph } from './morph';

export type Focus = 'home' | 'edit' | 'board';
const stop: Record<Focus, number> = {edit: -1, home: 0, board: 1};

// The road never changes shape while it moves: both ends run far enough out
// of view for the widest screen at the smallest scale.
const rest = {x: 427, y: 539};
const entry = {x: -2884, y: 2999.5};
const bend = `M${entry.x} ${entry.y} 622 394 A166 166 0 0 0 `;
function road(compact: boolean, narrow: boolean) {
  if (compact) return bend + '523 94 H-5200';
  // A steeper exit keeps the school name clear on near-square displays.
  return bend + (narrow ? '640 143 l-4000 -4000' : `585 105 l-5400 ${-5400 * 473.4 / 1061}`);
}

export const compactLayout = matchMedia('(max-width: 900px), (orientation: portrait)');

export function motion(main: HTMLElement) {
  const reduced = matchMedia('(prefers-reduced-motion: reduce)');
  const graphic = get('.graphic'), shade = get('.shade');
  const track = graphic.querySelector<SVGSVGElement>('.track')!, car = graphic.querySelector<SVGSVGElement>('.car')!;
  const line = track.querySelector<SVGPathElement>('#line')!, plate = car.querySelector('#plate')!;
  const overview = get('.overview'), standings = get('#standings'), editor = get('#editor');
  const title = get('#toHome'), navigation = get('.race-nav');
  const rankingList = get('#rankingList');
  const morph = createMorph(main);
  // Board and editor lie on opposite sides of the camera, but share one navigation position.
  const nav: Spring = {x: 0, v: 0, to: 0};
  const camera: Spring = {x: 0, v: 0, to: 0};
  const start = Math.hypot(rest.x - entry.x, rest.y - entry.y);
  const arrivals: Array<() => void> = [];
  const root = document.documentElement.style;

  let width = 0, height = 0, slant = 0, base = 1, unit = 1, frame = 0, last = 0;
  let edges = {home: 0, board: 0, edit: 0};
  let sheetTop = 0, direct = false;
  let homeBottom = 0, tuck = 0, navigationShift = 0;
  let lap: {t: number; out: number; back: number; swap?: () => void} | undefined;

  const mode = () => main.dataset.mode as Focus | 'directory';
  const target = (m: Focus | 'directory') => m === 'directory' ? -1 : stop[m];

  // Everything that costs layout happens here, on resize and on a change of
  // mode. A frame of animation only writes transforms and opacity.
  function layout() {
    const compact = compactLayout.matches;
    rankingList.toggleAttribute('data-wide', compact || mode() === 'board');
    width = main.clientWidth;
    height = main.clientHeight;
    if (!width || !height) return;
    slant = compact ? Math.min(width * .035, 22) : width <= 1150 ? width * .032 : Math.min(width * .04, height * .07);
    if (compact) {
      const content = overview.offsetTop + overview.offsetHeight + (overview.offsetParent as HTMLElement).offsetTop;
      const home = Math.round(Math.max(height * .735, mode() === 'home' ? content + height * .17 : 0));
      const board = Math.min(Math.max(216, height * .26), height * .46);
      edges = {home, board: Math.round(board), edit: height};
    } else edges = {home: width * .715, board: width * .365, edit: Math.min(width * .42, Math.max(276, width * .31))};
    for (const [name, value] of Object.entries({...edges, slant, w: width, h: height})) root.setProperty('--' + name, `${value}px`);
    // offsetLeft ignores the animation transform. Both offsets use the topbar.
    navigationShift = compact ? 0 : Math.min(0, title.offsetLeft + title.offsetWidth + width * .045 - navigation.offsetLeft);
    const bottom = overview.getBoundingClientRect().bottom - main.getBoundingClientRect().top;
    if (mode() === 'home') homeBottom = overview.offsetTop + overview.offsetHeight + (overview.offsetParent as HTMLElement).offsetTop;
    // The road fades out behind the text, however far down that reaches.
    if (mode() !== 'home') root.setProperty('--text', `${bottom}px`);
    if (mode() === 'edit' || mode() === 'directory') {
      sheetTop = bottom;
      root.setProperty('--sheet', `${bottom}px`);
    }
    tuck = compact ? height : width - editor.offsetLeft;
    base = compact ? Math.min(width, Math.max(height * .2, (edges.home - (homeBottom || height * .4) - 4) / .8))
      : Math.min(width * .55, height * 1.06);
    unit = base / 900;
    track.style.width = `${base}px`;
    car.style.width = `${528 * unit}px`;
    car.style.transformOrigin = `${320 * unit}px ${96 * unit}px`;
    const d = road(compact, width < height * 1.68);
    if (line.getAttribute('d') !== d) line.setAttribute('d', d);
  }
  function view() {
    const compact = compactLayout.matches;
    // camera.x = rank - edit; nav.x = 1 - rank - edit.
    const rank = (1 - nav.x + camera.x) / 2, edit = (1 - nav.x - camera.x) / 2;
    const edge = edges.home + (edges.board - edges.home) * rank + (edges.edit - edges.home) * edit;
    const k = 1 - rank * (compact ? .59 : .42) - edit * (compact ? .47 : .55);
    const size = base * k;
    return {
      compact, rank, edit, edge, k, scale: size / 900,
      x: compact ? width - size * .94 : edge - size * (.91 - rank * .045),
      y: compact ? edge - size * .75 : (height - 800 * size / 900) * (.53 + rank * .58 + edit * .44),
    };
  }
  function distance() {
    if (!lap) return 0;
    const u = lap.t < .5 ? lap.t / .5 : (lap.t - .5) / .62;
    return lap.t < .5 ? lap.out * u * u : -lap.back * (1 - Math.min(1, u)) ** 3;
  }
  function draw() {
    if (!width || !height) return;
    const {compact, rank, edit, edge, k, scale, x, y} = view();
    const place = (at: number) => compact ? `translateY(${at}px)` : `translateX(${at}px)`;
    navigation.style.translate = compact ? '' : `${navigationShift * nav.x}px`;
    const gap = edges.board - slant - (compact ? sheetTop : edges.edit - slant);
    standings.style.transform = place(direct ? edges.board - slant - edit * gap
      : edge - slant + edit * ((compact ? height : width) - edges.edit + slant));
    editor.style.transform = place(direct ? rank * gap : (1 - edit) * tuck);
    track.style.transform = `translate(${x}px,${y}px) scale(${k})`;
    graphic.style.opacity = compact ? String(Math.max(0, 1 - 1.8 * (rank + edit))) : '';
    shade.style.opacity = compact ? '0' : String(rank + edit);
    const offset = start + 97 * camera.x + distance();
    const p = line.getPointAtLength(offset), q = line.getPointAtLength(offset + 1);
    car.style.transform = `translate(${x + p.x * scale - 320 * unit}px,${y + p.y * scale - 96 * unit}px) rotate(${Math.atan2(q.y - p.y, q.x - p.x)}rad) scale(${k})`;
  }

  function settle() {
    main.classList.remove('moving');
    if (camera.x > -.001) editor.style.visibility = 'hidden';
    for (const done of arrivals.splice(0)) done();
  }
  function tick(now: number) {
    // A slow frame delays the motion instead of skipping part of it.
    const dt = Math.min(.034, last ? (now - last) / 1000 : 1 / 60);
    last = now;
    let still = advance(camera, dt);
    still = advance(nav, dt) && still;
    still = morph.step(dt) && still;
    if (lap) {
      const before = lap.t;
      lap.t += dt;
      if (before < .5 && lap.t >= .5) lap.swap?.();
      if (lap.t >= 1.12) lap = undefined;
      still = false;
    }
    draw();
    frame = still ? 0 : requestAnimationFrame(tick);
    if (still) settle();
  }
  function wake() {
    if (frame) return;
    last = 0;
    main.classList.add('moving');
    frame = requestAnimationFrame(tick);
  }
  function jump(to: number) {
    Object.assign(nav, {x: nav.to, v: 0});
    Object.assign(camera, {x: to, to, v: 0});
    draw();
    if (!morph.busy) settle();
  }

  function move(next: Focus | 'directory', instant = false) {
    camera.to = target(next);
    nav.to = next === 'home' ? 1 : 0;
    direct = !instant && nav.to === 0 && nav.x < .001;
    editor.style.visibility = camera.to < 0 || (!direct && camera.x < 0) ? 'visible' : 'hidden';
    if (instant || reduced.matches) return jump(camera.to);
    wake();
  }
  // Runs one layout change and hides the seam.
  function change(update: () => void, collapse = false) {
    const still = reduced.matches || !main.hasAttribute('data-ready');
    morph.apply(() => { update(); layout(); }, collapse, still);
    if (!still) wake();
    draw();
  }

  // The car leaves with the old number and comes back with the new one.
  function relay(code?: string) {
    const swap = code === undefined ? undefined : () => { plate.textContent = code; };
    if (reduced.matches || Number(graphic.style.opacity || 1) < .5) {
      swap?.();
      return;
    }
    if (lap && lap.t < .5) {
      lap.swap = swap ?? lap.swap;
      return;
    }
    const {x, y, scale} = view();
    const reach = (step: number) => {
      let s = 0;
      for (; Math.abs(s) < 3200; s += step) {
        const p = line.getPointAtLength(start + 97 * camera.x + s), px = x + p.x * scale, py = y + p.y * scale, m = 330 * scale;
        if (px < -m || px > width + m || py < -m || py > height + m) break;
      }
      return Math.abs(s);
    };
    lap = {t: 0, out: reach(40), back: reach(-40), swap};
    wake();
  }

  const resize = () => {
    layout();
    draw();
  };
  const settleResize = () => { if (!morph.busy) resize(); };
  const dimensions = new ResizeObserver(resize);
  for (const element of [main, title, get('.utilities')]) dimensions.observe(element);
  new ResizeObserver(settleResize).observe(overview);
  compactLayout.addEventListener('change', resize);
  reduced.addEventListener('change', () => move(mode(), true));

  // A full page load continues from where the previous page left the camera.
  const saved = 'raceCamera';
  function resume(from: string | null) {
    const [x, at, position, top] = (from ?? '').split(' ').map(Number);
    if (!at || Date.now() - at >= 8000) return false;
    if (mode() === 'board') sheetTop = top ?? edges.board - slant;
    camera.x = x!;
    nav.x = position ?? (x === 0 ? 1 : 0);
    return true;
  }
  window.addEventListener('pagehide', () => {
    try { sessionStorage.setItem(saved, `${camera.x} ${Date.now()} ${nav.x} ${sheetTop}`); } catch {}
  });
  function enterPage() {
    if (reduced.matches || mode() === 'home' || nav.x >= .001) return;
    const parts = mode() === 'board'
      ? ['.overview', '.ranking-header', '#rankingList']
      : ['.overview', '.directory-title', '#editor .desk'];
    parts.forEach((selector, i) => main.querySelector(selector)?.animate(
      [{opacity: 0, translate: i ? '0 12px' : 'none'}, {opacity: 1, translate: 'none'}],
      {duration: 260, delay: i * 40, easing: 'ease-out', fill: 'backwards'}
    ));
  }
  window.addEventListener('pageshow', event => {
    if (!event.persisted) return;
    try {
      if (!resume(sessionStorage.getItem(saved))) return;
      sessionStorage.removeItem(saved);
    } catch { return; }
    move(mode());
    enterPage();
  });

  return {
    move, change, relay,
    /** Runs once the current motion has come to rest. */
    after(done: () => void) { if (frame) arrivals.push(done); else done(); },
    open(first: Focus | 'directory') {
      layout();
      let continued = false;
      try {
        continued = resume(sessionStorage.getItem(saved));
        sessionStorage.removeItem(saved);
      } catch { /* optional */ }
      main.setAttribute('data-ready', '');
      draw();
      move(first, !continued);
      if (continued) enterPage();
    },
    plate(code: string) { plate.textContent = code; },
  };
}
