/*
 * home.ts — the landing page's three moving parts:
 *   1. reveal-on-scroll for each section,
 *   2. the live "reactions" feed in the hero,
 *   3. the ambient signal mesh drawn behind everything.
 *
 * All of it is decorative and degrades: with JS off the page reads fine, and
 * every animation stops under `prefers-reduced-motion`. It runs on
 * `astro:page-load` (first load + after a view transition) and no-ops on any
 * page that isn't the landing, since it looks for landing-only elements.
 */

const prefersReducedMotion = () =>
  matchMedia('(prefers-reduced-motion: reduce)').matches;

/** Fade each `.reveal` section in as it scrolls into view, with a small stagger. */
type Cleanup = () => void;
const noop: Cleanup = () => {};

function revealSectionsOnScroll(): Cleanup {
  const sections = document.querySelectorAll<HTMLElement>('.viff-home .reveal');
  if (sections.length === 0) return noop;

  if (!('IntersectionObserver' in window)) {
    sections.forEach((el) => el.classList.add('in'));
    return noop;
  }

  const observer = new IntersectionObserver(
    (entries) => {
      for (const entry of entries) {
        if (!entry.isIntersecting) continue;
        entry.target.classList.add('in');
        observer.unobserve(entry.target);
      }
    },
    { threshold: 0.12 },
  );

  sections.forEach((el, i) => {
    el.style.transitionDelay = `${Math.min(i % 6, 5) * 55}ms`;
    observer.observe(el);
  });

  return () => observer.disconnect();
}

/** A looping stream of example reactions — what viff looks like while it runs. */
function runReactionFeed(): Cleanup {
  const feed = document.getElementById('viff-feed');
  if (!feed) return noop;

  // [subject, what changed, what viff did, gate mode, or hold for a suspension]
  const events: [string, string, string, 'auto' | 'ask' | 'hold'][] = [
    ['github.pr.42', 'checks failed', 'agent started', 'auto'],
    ['task.fix-ci.a91', 'pushed branch', 'checks rerun', 'auto'],
    ['github.pr.42', 'checks passed', 'merge to main?', 'ask'],
    ['linear.ENG-204', 'moved to review', 'comment posted', 'auto'],
    ['release.7', 'suspended · robin', 'deploy held', 'hold'],
    ['git.main', 'tag deploy/prod.7', 'image built', 'auto'],
    ['github.pr.57', 'opened by robin', 'reviewer asked', 'ask'],
    ['question.q-18', 'approved · dana', 'merge done', 'auto'],
    ['secret.api-key', 'rotation due', 'rotate key?', 'ask'],
    ['github.issue.88', 'labeled bug', 'triage agent', 'auto'],
  ];

  const VISIBLE_ROWS = 7;
  let next = 0;

  // A stable, made-up clock so the timestamps look live without needing Date.
  const timestamp = () => {
    const seconds = (34201 + next * 17) % 3600;
    const mm = String(Math.floor(seconds / 60)).padStart(2, '0');
    const ss = String(seconds % 60).padStart(2, '0');
    return `09:${mm}:${ss}`;
  };

  const makeRow = () => {
    const [subject, change, result, gate] = events[next % events.length];
    next += 1;
    const row = document.createElement('div');
    row.className = 'ev';
    row.innerHTML =
      `<span class="t">${timestamp()}</span>` +
      `<span class="body"><b>${subject}</b> ${change} <span class="arw">&rarr;</span> ${result}</span>` +
      `<span class="chip ${gate}">${gate}</span>`;
    return row;
  };

  // Seed the panel full, then stream a new row in at the top on an interval.
  for (let i = 0; i < VISIBLE_ROWS - 1; i++) feed.appendChild(makeRow());
  if (prefersReducedMotion()) return noop;

  const timer = window.setInterval(() => {
    feed.insertBefore(makeRow(), feed.firstChild);
    while (feed.children.length > VISIBLE_ROWS) feed.lastChild?.remove();
  }, 2100);

  return () => clearInterval(timer);
}

/**
 * The faint moving network behind the page: drifting nodes joined by lines,
 * with the occasional pulse of light traveling an edge in a gate colour.
 */
function animateSignalMesh(): Cleanup {
  const canvas = document.getElementById('viff-mesh') as HTMLCanvasElement | null;
  const ctx = canvas?.getContext('2d');
  if (!canvas || !ctx) return noop;

  const dpr = Math.min(window.devicePixelRatio || 1, 2);
  const LINK_DISTANCE = 150 * dpr; // nodes closer than this are joined
  const PULSE_COLORS = ['59,215,154', '255,194,75', '111,184,224', '111,184,224'];

  type Node = { x: number; y: number; vx: number; vy: number };
  type Pulse = { from: Node; to: Node; t: number; speed: number; color: string };

  let width = 0;
  let height = 0;
  let nodes: Node[] = [];
  let pulses: Pulse[] = [];
  let frameHandle = 0;
  let frameCount = 0;

  const resize = () => {
    width = canvas.width = innerWidth * dpr;
    height = canvas.height = innerHeight * dpr;
    canvas.style.width = `${innerWidth}px`;
    canvas.style.height = `${innerHeight}px`;
    const count = Math.min(64, Math.floor((innerWidth * innerHeight) / 24000));
    nodes = Array.from({ length: count }, () => ({
      x: Math.random() * width,
      y: Math.random() * height,
      vx: (Math.random() - 0.5) * 0.08 * dpr,
      vy: (Math.random() - 0.5) * 0.08 * dpr,
    }));
    pulses = [];
  };

  const withinReach = (a: Node, b: Node) => {
    const dx = a.x - b.x;
    const dy = a.y - b.y;
    return dx * dx + dy * dy < LINK_DISTANCE * LINK_DISTANCE;
  };

  const drawNodesAndEdges = () => {
    ctx.lineWidth = dpr;
    for (let i = 0; i < nodes.length; i++) {
      for (let j = i + 1; j < nodes.length; j++) {
        const a = nodes[i];
        const b = nodes[j];
        if (!withinReach(a, b)) continue;
        const distance = Math.hypot(a.x - b.x, a.y - b.y);
        ctx.strokeStyle = `rgba(142,161,184,${(1 - distance / LINK_DISTANCE) * 0.14})`;
        ctx.beginPath();
        ctx.moveTo(a.x, a.y);
        ctx.lineTo(b.x, b.y);
        ctx.stroke();
      }
    }
    for (const node of nodes) {
      ctx.fillStyle = 'rgba(142,161,184,.35)';
      ctx.beginPath();
      ctx.arc(node.x, node.y, 1.1 * dpr, 0, Math.PI * 2);
      ctx.fill();
    }
  };

  const drawPulses = () => {
    for (let i = pulses.length - 1; i >= 0; i--) {
      const pulse = pulses[i];
      pulse.t += pulse.speed;
      if (pulse.t >= 1) {
        pulses.splice(i, 1);
        continue;
      }
      const x = pulse.from.x + (pulse.to.x - pulse.from.x) * pulse.t;
      const y = pulse.from.y + (pulse.to.y - pulse.from.y) * pulse.t;
      const fade = Math.sin(pulse.t * Math.PI); // bright in the middle of the trip
      const glow = ctx.createRadialGradient(x, y, 0, x, y, 7 * dpr);
      glow.addColorStop(0, `rgba(${pulse.color},${0.9 * fade})`);
      glow.addColorStop(1, `rgba(${pulse.color},0)`);
      ctx.fillStyle = glow;
      ctx.beginPath();
      ctx.arc(x, y, 7 * dpr, 0, Math.PI * 2);
      ctx.fill();
      ctx.fillStyle = `rgba(${pulse.color},${fade})`;
      ctx.beginPath();
      ctx.arc(x, y, 1.6 * dpr, 0, Math.PI * 2);
      ctx.fill();
    }
  };

  const spawnPulseOccasionally = () => {
    if (++frameCount % 36 !== 0 || pulses.length >= 7) return;
    const from = nodes[(Math.random() * nodes.length) | 0];
    const to = nodes[(Math.random() * nodes.length) | 0];
    if (from !== to && withinReach(from, to)) {
      pulses.push({
        from,
        to,
        t: 0,
        speed: 0.012 + Math.random() * 0.02,
        color: PULSE_COLORS[(Math.random() * PULSE_COLORS.length) | 0],
      });
    }
  };

  const frame = () => {
    ctx.clearRect(0, 0, width, height);
    for (const node of nodes) {
      node.x += node.vx;
      node.y += node.vy;
      if (node.x < 0 || node.x > width) node.vx *= -1;
      if (node.y < 0 || node.y > height) node.vy *= -1;
    }
    drawNodesAndEdges();
    spawnPulseOccasionally();
    drawPulses();
    frameHandle = requestAnimationFrame(frame);
  };

  resize();
  if (prefersReducedMotion()) {
    drawNodesAndEdges(); // one still frame
  } else {
    frame();
  }

  let resizeTimer: number;
  const handleResize = () => {
    clearTimeout(resizeTimer);
    resizeTimer = window.setTimeout(() => {
      cancelAnimationFrame(frameHandle);
      resize();
      if (prefersReducedMotion()) drawNodesAndEdges();
      else frame();
    }, 200);
  };
  addEventListener('resize', handleResize);

  return () => {
    cancelAnimationFrame(frameHandle);
    clearTimeout(resizeTimer);
    removeEventListener('resize', handleResize);
  };
}

// Astro's ClientRouter re-fires astro:page-load on every navigation, so tear down
// the previous page's feed interval, animation loop and listeners before re-init.
let landingCleanups: Cleanup[] = [];

function initLanding(): void {
  landingCleanups.forEach((cleanup) => cleanup());
  landingCleanups = [];
  if (!document.querySelector('.viff-home')) return; // not the landing
  landingCleanups.push(revealSectionsOnScroll(), runReactionFeed(), animateSignalMesh());
}

document.addEventListener('astro:page-load', initLanding);
