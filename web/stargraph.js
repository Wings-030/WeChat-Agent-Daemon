(() => {
  const TAU = Math.PI * 2;
  const TEMPERATURES = ["209,221,241", "126,218,203", "117,198,248", "255,164,109", "186,159,246"];

  // A compact saturated centre with a Gaussian shoulder and faint, extended
  // scattering wings. Only the brightest sources resolve diffraction lines.
  function stellarTexture(rgb, rays) {
    const tile = document.createElement("canvas");
    tile.width = tile.height = 192;
    const c = tile.getContext("2d");
    const pixels = c.createImageData(tile.width, tile.height);
    const tint = rgb.split(",").map(Number);
    for (let i = 0; i < pixels.data.length; i += 4) {
      const x = (i / 4) % 192 - 95.5;
      const y = Math.floor(i / 768) - 95.5;
      const r2 = x * x + y * y;
      const core = 440 * Math.exp(-r2 / 43);
      const halo = 1.12 / Math.pow(1 + r2 / 112, 1.32);
      const line = rays ? 92 * Math.exp(-Math.min(x * x, y * y) / 2.6 - r2 / 1670) : 0;
      const falloff = Math.max(0, 1 - r2 / 9216);
      for (let j = 0; j < 3; j++) pixels.data[i + j] = (core + line + tint[j] * halo) * falloff;
      pixels.data[i + 3] = 255;
    }
    c.putImageData(pixels, 0, 0);
    return tile;
  }

  // Layer seeded, progressively finer noise into a wispy band of dust.
  function dustTexture() {
    const tile = document.createElement("canvas");
    tile.width = 768;
    tile.height = 432;
    const c = tile.getContext("2d");
    const pixels = c.createImageData(tile.width, tile.height);
    const noise = new Float32Array(pixels.data.length / 4);
    let seed = 917;
    const random = () => ((seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0) / 4294967296);
    const smooth = t => t * t * (3 - 2 * t);
    for (let step = 64; step >= 1; step /= 2) {
      const stride = Math.ceil(tile.width / step) + 1;
      const grid = Float32Array.from({length: stride * (Math.ceil(tile.height / step) + 1)}, random);
      for (let y = 0; y < tile.height; y++) {
        const v = smooth(y % step / step);
        for (let x = 0; x < tile.width; x++) {
          const u = smooth(x % step / step);
          const i = Math.floor(y / step) * stride + Math.floor(x / step);
          const a = grid[i] * (1 - u) + grid[i + 1] * u;
          const b = grid[i + stride] * (1 - u) + grid[i + stride + 1] * u;
          noise[y * tile.width + x] += (a * (1 - v) + b * v - .5) * Math.pow(step / 64, .45);
        }
      }
    }
    noise.forEach((value, i) => {
      const x = i % tile.width / tile.width - .5;
      const y = Math.floor(i / tile.width) / tile.height - .5;
      const d = y + .55 * x + .09 * Math.sin(8 * x) + .11 * value;
      const density = Math.exp(-d * d * 24 - x * x * 4) * Math.pow(Math.max(0, .74 + value), 2);
      const violet = .5 + .5 * Math.sin(x * 10 + y * 6 + value);
      pixels.data[4 * i] = 6 + density * (7 + violet * 20);
      pixels.data[4 * i + 1] = 10 + density * (21 - violet * 9);
      pixels.data[4 * i + 2] = 23 + density * 40;
      pixels.data[4 * i + 3] = 255;
    });
    c.putImageData(pixels, 0, 0);
    return tile;
  }

  function hashStr(str) {
    let h = 2166136261 >>> 0;
    for (let i = 0; i < str.length; i++) {
      h ^= str.charCodeAt(i);
      h = Math.imul(h, 16777619);
    }
    return h >>> 0;
  }

  function clamp(v, lo, hi) {
    return v < lo ? lo : v > hi ? hi : v;
  }

  class StarGraph {
    constructor(canvas, opts = {}) {
      this.canvas = canvas;
      this.ctx = canvas.getContext("2d");
      this.onSelect = opts.onSelect || (() => {});
      this.onHover = opts.onHover || (() => {});
      this.reducedMotion = matchMedia("(prefers-reduced-motion: reduce)").matches;

      this.nodes = [];
      this.nodeMap = new Map();
      this.edges = [];
      this.adj = new Map();
      this.clusters = new Map();

      this.filterScope = "all"; // all | 4 | 1 | 0
      this.searchQuery = "";
      this.matchSet = new Set();

      this.hoveredId = null;
      this.selectedId = null;
      this.draggingNode = null;
      this.panning = false;
      this.pointerMoved = false;
      this.pointerDownPos = { x: 0, y: 0 };
      this.lastPointer = { x: 0, y: 0 };

      this.cam = { x: 0, y: 0, scale: 1 };
      this.targetCam = { x: 0, y: 0, scale: 1 };
      this.width = 800;
      this.height = 560;
      this.dpr = Math.min(window.devicePixelRatio || 1, 2);

      this.bgStars = this._createBgStars(1800);
      this.textures = new Map();
      this.aspect = 1;
      this.fitted = true;
      this.fading = [];
      this.energy = 0;
      this.raf = 0;
      this.time = 0;
      this.visible = false;

      this._bindEvents();
      this._ro = new ResizeObserver(() => this.resize());
      this._ro.observe(this.canvas.parentElement || this.canvas);
      this.resize();
    }

    _createBgStars(count) {
      const stars = [];
      const tints = ["226,232,240", "186,230,253", "221,214,254", "254,243,199"];
      let seed = 42911;
      const rand = () => {
        seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0;
        return seed / 4294967296;
      };
      for (let i = 0; i < count; i++) {
        stars.push({
          x: rand(),
          y: rand(),
          r: 0.3 + Math.pow(rand(), 5) * 1.05,
          depth: 0.08 + rand() * 0.22,
          phase: rand() * TAU,
          speed: 0.35 + rand() * 1.1,
          baseAlpha: 0.18 + rand() * 0.61,
          tint: tints[Math.floor(rand() * tints.length)],
        });
      }
      return stars;
    }

    resize() {
      const parent = this.canvas.parentElement;
      if (!parent) return;
      const rect = { width: parent.clientWidth, height: parent.clientHeight };
      if (rect.width < 10 || rect.height < 10) return;
      this.width = rect.width;
      this.height = rect.height;
      this.dpr = Math.min(window.devicePixelRatio || 1, 2);
      this.canvas.width = Math.round(this.width * this.dpr);
      this.canvas.height = Math.round(this.height * this.dpr);
      this.canvas.style.width = this.width + "px";
      this.canvas.style.height = this.height + "px";
      if (this.fitted) this.fitToView(false);
      this._render(0);
    }

    setVisible(v) {
      this.visible = Boolean(v);
      if (this.visible) {
        this.resize();
        this._startLoop();
      } else if (this.raf) {
        cancelAnimationFrame(this.raf);
        this.raf = 0;
      }
    }

    setData(graph, keepSelection = true) {
      const prevPos = this.nodeMap;
      this.nodeMap = new Map();
      this.hoveredId = null;
      this.draggingNode = null;
      const prevSel = keepSelection ? this.selectedId : null;

      this.nodes = [];
      this.edges = [];
      this.adj.clear();
      this.clusters.clear();

      const rawNodes = graph?.nodes || [];
      const rawEdges = graph?.edges || [];

      // Place topic and contact hubs around the owner.
      const clusterNames = [];
      for (const n of rawNodes) {
        if (n.kind === "topic" && !clusterNames.includes(n.cluster)) {
          clusterNames.push(n.cluster);
        }
      }
      for (const n of rawNodes) {
        if (n.cluster && n.cluster !== "核心身份" && !clusterNames.includes(n.cluster)) {
          clusterNames.push(n.cluster);
        }
      }

      for (const name of clusterNames) this.clusters.set(name, {});
      this._placeClusters(0);

      // Instantiate physics nodes.
      const memberIdx = new Map();
      for (const rn of rawNodes) {
        const saved = prevPos.get(rn.id);
        let x = 0, y = 0;
        if (saved) {
          x = saved.x;
          y = saved.y;
        } else if (rn.kind === "person" && rn.id === "person:owner") {
          x = 0;
          y = 0;
        } else {
          const cl = this.clusters.get(rn.cluster);
          const ax = cl ? cl.anchorX : 0;
          const ay = cl ? cl.anchorY : 0;
          if (rn.kind === "topic" || rn.kind === "person") {
            x = ax;
            y = ay;
          } else {
            const k = (memberIdx.get(rn.cluster) || 0);
            memberIdx.set(rn.cluster, k + 1);
            const h = hashStr(rn.id);
            const a = (k * 2.3999632) + ((h % 100) / 100) * 0.4;
            const d = 56 + Math.sqrt(k + 1) * 28;
            x = ax + Math.cos(a) * d;
            y = ay + Math.sin(a) * d;
          }
        }
        const radius = rn.id === "person:owner" ? 13.5
          : rn.kind === "person" ? 10.5
          : rn.kind === "topic" ? 9.5
          : clamp(5.6 + Math.log2((rn.reads || 0) + 1) * 1.4 + (rn.pinned ? 1.8 : 0), 5.6, 10.5);
        const node = {
          ...rn,
          x, y,
          vx: 0, vy: 0,
          r: radius,
          born: prevPos.size && !saved ? this.time : -1,
          recalled: saved && rn.reads > saved.reads ? this.time : -2,
          deg: 0,
          phase: (hashStr(rn.id) % 628) / 100,
        };
        this.nodes.push(node);
        this.nodeMap.set(node.id, node);
        this.adj.set(node.id, new Set());
      }

      for (const re of rawEdges) {
        const s = this.nodeMap.get(re.source);
        const t = this.nodeMap.get(re.target);
        if (!s || !t) continue;
        this.edges.push({ ...re, s, t });
        s.deg++;
        t.deg++;
        this.adj.get(s.id).add(t.id);
        this.adj.get(t.id).add(s.id);
      }

      // Keep only visual properties during a removal transition.
      this.fading = [];
      if (!this.reducedMotion && this.filterScope === "all") {
        for (const {id, x, y, r, kind, level, pinned} of prevPos.values()) {
          if (!this.nodeMap.has(id)) this.fading.push({x, y, r, kind, level, pinned, start: this.time});
        }
      }
      this.selectedId = prevSel && this.nodeMap.has(prevSel) ? prevSel : null;
      this._prewarm(prevPos.size ? 45 : 150);
      this.energy = 0.35;
      this.setSearch(this.searchQuery, false);
      if (!prevPos.size || this.fitted) this.fitToView(false);
      this._startLoop();
    }

    _placeClusters(rotation) {
      // Fill the field instead of lining all contacts up on one orbit.
      let index = 0;
      for (const cl of this.clusters.values()) {
        const angle = rotation + index * 2.3999632 - .4;
        const distance = 190 * Math.sqrt(1 + ((index + Math.floor(this.clusters.size / 3)) % this.clusters.size));
        index++;
        cl.anchorX = Math.cos(angle) * distance;
        cl.anchorY = Math.sin(angle) * distance;
      }
    }

    relayout() {
      this._placeClusters(Math.random() * TAU);
      const memberIdx = new Map();
      for (const n of this.nodes) {
        n.vx = n.vy = 0;
        if (n.kind === "person" && n.id === "person:owner") {
          n.x = 0; n.y = 0;
        } else {
          const cl = this.clusters.get(n.cluster);
          const ax = cl ? cl.anchorX : 0, ay = cl ? cl.anchorY : 0;
          if (n.kind === "topic") {
            n.x = ax; n.y = ay;
          } else {
            const k = memberIdx.get(n.cluster) || 0;
            memberIdx.set(n.cluster, k + 1);
            const a = k * 2.3999632 + Math.random() * 0.2;
            const d = 58 + Math.sqrt(k + 1) * 28;
            n.x = ax + Math.cos(a) * d;
            n.y = ay + Math.sin(a) * d;
          }
        }
      }
      this._prewarm(130);
      this.energy = 0.5;
      this.fitToView(true);
    }

    setFilter(scope) {
      this.filterScope = scope || "all";
      this.hoveredId = null;
      this.fading = [];
      if (this.selectedId && !this._nodeVisible(this.nodeMap.get(this.selectedId))) this.selectNode(null);
      this._render(0);
    }

    setSearch(query, focus = true) {
      this.searchQuery = String(query || "").trim().toLowerCase();
      this.matchSet.clear();
      if (this.searchQuery) {
        for (const n of this.nodes) {
          if (!this._nodeVisible(n)) continue;
          const hay = [n.label, n.content, n.cluster, ...(n.aliases || [])].join(" ").toLowerCase();
          if (hay.includes(this.searchQuery)) this.matchSet.add(n.id);
        }
        if (focus && this.matchSet.size) {
          this.focusNodes([...this.matchSet]);
        }
      }
      return this.matchSet.size;
    }

    selectNode(id, fly = false) {
      this.selectedId = id && this.nodeMap.has(id) ? id : null;
      const node = this.selectedId ? this.nodeMap.get(this.selectedId) : null;
      if (fly && node) {
        this.hoveredId = null;
        this.fitted = false;
        this.targetCam.x = node.x;
        this.targetCam.scale = Math.max(this.targetCam.scale, 1.65);
        const shift = this.width <= 800 ? this.height * .18 : 0;
        this.targetCam.y = node.y + shift / this.targetCam.scale;
      }
      this.onSelect(node, node ? this._neighborsOf(node.id) : []);
      this._render(0);
    }

    _neighborsOf(id) {
      const result = [];
      for (const e of this.edges) {
        if (e.s.id === id) result.push({ node: e.t, edge: e, dir: "out" });
        else if (e.t.id === id) result.push({ node: e.s, edge: e, dir: "in" });
      }
      return result;
    }

    _nodeVisible(n) {
      if (this.filterScope === "all") return true;
      if (n.id === "person:owner") return true;
      const lvl = Number(this.filterScope);
      if (n.kind === "memory") return n.level === lvl;
      if (n.kind === "topic" || n.kind === "person") {
        // Show topic/contact hub if any connected memory passes filter.
        for (const nbId of this.adj.get(n.id) || []) {
          const nb = this.nodeMap.get(nbId);
          if (nb && nb.kind === "memory" && nb.level === lvl) return true;
        }
        return false;
      }
      return true;
    }

    zoomBy(factor, screenX = this.width / 2, screenY = this.height / 2) {
      this.fitted = false;
      const before = this.screenToWorld(screenX, screenY, this.targetCam);
      this.targetCam.scale = clamp(this.targetCam.scale * factor, 0.05, 3.2);
      const after = this.screenToWorld(screenX, screenY, this.targetCam);
      this.targetCam.x += before.x - after.x;
      this.targetCam.y += before.y - after.y;
    }

    fitToView(animate = true) {
      this.fitted = true;
      this._frameNodes(this.nodes.filter(n => this._nodeVisible(n)), true);
      if (!animate) this.cam = { ...this.targetCam };
    }

    focusNodes(ids) {
      this.fitted = false;
      this._frameNodes(ids.map(id => this.nodeMap.get(id)).filter(Boolean), false);
    }

    _frameNodes(nodes, overview) {
      if (!nodes.length) {
        this.targetCam = { x: 0, y: 0, scale: 1 };
        return;
      }
      const xs = nodes.map(n => n.x), ys = nodes.map(n => n.y);
      const minX = Math.min(...xs), maxX = Math.max(...xs);
      const minY = Math.min(...ys), maxY = Math.max(...ys);
      const spanX = Math.max(100, maxX - minX), spanY = Math.max(100, maxY - minY);
      const top = this.width < 560 ? 166 : 134;
      const bottom = 84;
      const w = Math.max(110, this.width - (this.width < 560 ? 78 : 188));
      const h = Math.max(100, this.height - top - bottom);
      // Stretch the layout, never the stars. Keep the inverse transform
      // identical for picking, dragging and pointer-centred zoom.
      if (overview) this.aspect = clamp(w / h * spanY / spanX, .52, 2.8);
      const scale = Math.min(w / (spanX * this.aspect), h / spanY, overview ? 1.48 : 2.1);
      this.targetCam = {
        x: (minX + maxX) / 2,
        y: (minY + maxY) / 2 - (top - bottom) / (2 * scale),
        scale,
      };
    }

    worldToScreen(wx, wy, cam = this.cam) {
      return {
        x: (wx - cam.x) * cam.scale * this.aspect + this.width / 2,
        y: (wy - cam.y) * cam.scale + this.height / 2,
      };
    }

    screenToWorld(sx, sy, cam = this.cam) {
      return {
        x: (sx - this.width / 2) / (cam.scale * this.aspect) + cam.x,
        y: (sy - this.height / 2) / cam.scale + cam.y,
      };
    }

    _prewarm(steps) {
      for (let i = 0; i < steps; i++) this._stepPhysics(1);
    }

    _stepPhysics(alpha) {
      const nodes = this.nodes;
      const nCount = nodes.length;
      if (!nCount) return;

      // 1. Pairwise repulsion (stronger between different clusters so constellations separate clearly).
      for (let i = 0; i < nCount; i++) {
        const a = nodes[i];
        for (let j = i + 1; j < nCount; j++) {
          const b = nodes[j];
          let dx = b.x - a.x;
          let dy = b.y - a.y;
          let d2 = dx * dx + dy * dy;
          if (d2 < 1) {
            dx = (Math.random() - 0.5) * 2;
            dy = (Math.random() - 0.5) * 2;
            d2 = dx * dx + dy * dy;
          }
          const sameCluster = a.cluster === b.cluster;
          const strength = sameCluster ? 1650 : 3400;
          const minDist = (a.r + b.r) * 2.9 + (sameCluster ? 22 : 42);
          const dist = Math.sqrt(d2);
          let f = strength / (d2 + 180);
          if (dist < minDist) f += (minDist - dist) * 0.085;
          const fx = (dx / dist) * f * alpha;
          const fy = (dy / dist) * f * alpha;
          if (a !== this.draggingNode) { a.vx -= fx; a.vy -= fy; }
          if (b !== this.draggingNode) { b.vx += fx; b.vy += fy; }
        }
      }

      // 2. Edge springs.
      for (const e of this.edges) {
        const dx = e.t.x - e.s.x;
        const dy = e.t.y - e.s.y;
        const dist = Math.sqrt(dx * dx + dy * dy) || 1;
        let ideal = 82;
        let k = 0.045;
        if (e.s.kind === "person" || e.t.kind === "person") {
          ideal = e.s.id === "person:owner" ? 185 : 110;
          k = e.s.id === "person:owner" ? .005 : .022;
        } else if (e.kind === "evolved" || e.kind === "derived") {
          ideal = 66;
          k = 0.06;
        } else if (e.kind === "related") {
          ideal = 115;
          k = 0.016;
        }
        const f = (dist - ideal) * k * alpha;
        const fx = (dx / dist) * f;
        const fy = (dy / dist) * f;
        if (e.s !== this.draggingNode) { e.s.vx += fx; e.s.vy += fy; }
        if (e.t !== this.draggingNode) { e.t.vx -= fx; e.t.vy -= fy; }
      }

      // 3. Soft cluster anchor pull + center gravity.
      for (const n of nodes) {
        if (n === this.draggingNode) continue;
        if (n.kind === "person" && n.id === "person:owner") {
          n.vx += (0 - n.x) * 0.03 * alpha;
          n.vy += (0 - n.y) * 0.03 * alpha;
        } else {
          const cl = this.clusters.get(n.cluster);
          if (cl) {
            const pull = n.kind === "memory" ? .014 : .034;
            n.vx += (cl.anchorX - n.x) * pull * alpha;
            n.vy += (cl.anchorY - n.y) * pull * alpha;
          }
        }
      }

      // 4. Integrate velocity with smooth damping.
      let totalSpeed = 0;
      for (const n of nodes) {
        if (n === this.draggingNode) { n.vx = n.vy = 0; continue; }
        n.vx *= 0.82;
        n.vy *= 0.82;
        const sp = Math.hypot(n.vx, n.vy);
        if (sp > 18) { n.vx = (n.vx / sp) * 18; n.vy = (n.vy / sp) * 18; }
        n.x += n.vx;
        n.y += n.vy;
        totalSpeed += sp;
      }

      return totalSpeed / Math.max(1, nCount);
    }

    _hitTest(sx, sy) {
      let best = null;
      let bestDist = Infinity;
      for (let i = this.nodes.length - 1; i >= 0; i--) {
        const n = this.nodes[i];
        if (!this._nodeVisible(n)) continue;
        const p = this.worldToScreen(n.x, n.y);
        const d = Math.hypot(p.x - sx, p.y - sy);
        const hitR = n.r + 8;
        if (d <= hitR && d < bestDist) {
          best = n;
          bestDist = d;
        }
      }
      return best;
    }

    _bindEvents() {
      const getPos = (e) => {
        const rect = this.canvas.getBoundingClientRect();
        return { x: e.clientX - rect.left, y: e.clientY - rect.top };
      };

      this.canvas.addEventListener("pointerdown", (e) => {
        if (e.button !== 0) return;
        const pos = getPos(e);
        this.pointerDownPos = pos;
        this.lastPointer = pos;
        this.pointerMoved = false;
        const hit = this._hitTest(pos.x, pos.y);
        if (hit) {
          this.draggingNode = hit;
          this.energy = Math.max(this.energy, 0.45);
          this.canvas.style.cursor = "grabbing";
        } else {
          this.panning = true;
          this.canvas.style.cursor = "grabbing";
        }
        this.canvas.setPointerCapture(e.pointerId);
      });

      this.canvas.addEventListener("pointermove", (e) => {
        const pos = getPos(e);
        const dx = pos.x - this.lastPointer.x;
        const dy = pos.y - this.lastPointer.y;
        this.lastPointer = pos;

        if (Math.hypot(pos.x - this.pointerDownPos.x, pos.y - this.pointerDownPos.y) > 4) {
          this.pointerMoved = true;
        }

        if (this.draggingNode) {
          const w = this.screenToWorld(pos.x, pos.y);
          this.draggingNode.x = w.x;
          this.draggingNode.y = w.y;
          this.draggingNode.vx = this.draggingNode.vy = 0;
          this.energy = Math.max(this.energy, 0.4);
          return;
        }
        if (this.panning) {
          this.fitted = false;
          this.targetCam.x -= dx / (this.cam.scale * this.aspect);
          this.targetCam.y -= dy / this.cam.scale;
          this.cam.x = this.targetCam.x;
          this.cam.y = this.targetCam.y;
          return;
        }
        const hit = this._hitTest(pos.x, pos.y);
        const nextHover = hit ? hit.id : null;
        if (nextHover !== this.hoveredId) {
          this.hoveredId = nextHover;
          this.canvas.style.cursor = hit ? "pointer" : "grab";
          this.onHover(hit);
        }
      });

      const release = (e) => {
        if (!this.pointerMoved && e.type === "pointerup") {
          const pos = getPos(e);
          const hit = this._hitTest(pos.x, pos.y);
          if (hit) this.selectNode(hit.id, hit.kind === "person" || this.width <= 800);
          else if (this.selectedId) this.selectNode(null, false);
        }
        this.draggingNode = null;
        this.panning = false;
        this.canvas.style.cursor = this.hoveredId ? "pointer" : "grab";
        try { this.canvas.releasePointerCapture(e.pointerId); } catch {}
      };
      this.canvas.addEventListener("pointerleave", () => { this.hoveredId = null; });
      this.canvas.addEventListener("pointerup", release);
      this.canvas.addEventListener("pointercancel", release);

      this.canvas.addEventListener("dblclick", (e) => {
        const pos = getPos(e);
        const hit = this._hitTest(pos.x, pos.y);
        if (hit) {
          this.selectNode(hit.id, true);
        } else {
          this.fitToView(true);
        }
      });

      this.canvas.addEventListener("wheel", (e) => {
        e.preventDefault();
        const pos = getPos(e);
        const factor = e.deltaY < 0 ? 1.13 : 1 / 1.13;
        this.zoomBy(factor, pos.x, pos.y);
      }, { passive: false });
    }

    _startLoop() {
      if (this.raf || !this.visible) return;
      let prev = performance.now();
      const frame = (now) => {
        if (!this.visible) { this.raf = 0; return; }
        // Slow the ambient sky when the camera and simulation are idle.
        const idle = !this.draggingNode && this.energy <= .008 &&
          Math.abs(this.cam.scale - this.targetCam.scale) < .001 &&
          Math.hypot(this.cam.x - this.targetCam.x, this.cam.y - this.targetCam.y) < .1;
        if (idle && now - prev < 40) {
          this.raf = requestAnimationFrame(frame);
          return;
        }
        const dt = Math.min(0.08, (now - prev) / 1000);
        prev = now;
        this.time += this.reducedMotion ? 0 : dt;

        // Smooth camera interpolation.
        const camEase = this.reducedMotion ? 1 : Math.min(1, dt * 11);
        this.cam.x += (this.targetCam.x - this.cam.x) * camEase;
        this.cam.y += (this.targetCam.y - this.cam.y) * camEase;
        this.cam.scale += (this.targetCam.scale - this.cam.scale) * camEase;

        if (this.energy > 0.008 || this.draggingNode) {
          const avgSpeed = this._stepPhysics(Math.min(1, this.energy + 0.15));
          if (!this.draggingNode) {
            this.energy = avgSpeed < 0.08 ? this.energy * 0.92 : Math.max(0.06, this.energy * 0.975);
          }
        }
        this._render(dt);
        this.raf = requestAnimationFrame(frame);
      };
      this.raf = requestAnimationFrame(frame);
    }

    _star(ctx, x, y, radius, color, rays, opacity) {
      const key = color + "/" + Number(rays);
      if (!this.textures.has(key)) this.textures.set(key, stellarTexture(color, rays));
      ctx.globalAlpha = clamp(opacity, 0, 1);
      ctx.drawImage(this.textures.get(key), x - radius, y - radius, radius * 2, radius * 2);
    }

    _drawSky(ctx, W, H) {
      this.dust ||= dustTexture();
      const dx = Math.sin(this.time * .025) * 12 - 32 * Math.tanh(this.cam.x / 450);
      const dy = Math.sin(this.time * .04) * 7 - 20 * Math.tanh(this.cam.y / 450);
      const dustWidth = Math.max(W + 96, H * 1.35);
      ctx.drawImage(this.dust, dx + (W - dustWidth) / 2, dy - 32, dustWidth, H + 64);
      ctx.save();
      ctx.globalCompositeOperation = "lighter";
      const count = Math.min(this.bgStars.length, Math.round(W * H / 410));
      for (let i = 0; i < count; i++) {
        const s = this.bgStars[i];
        const px = ((s.x * W - this.cam.x * s.depth) % W + W) % W;
        const py = ((s.y * H - this.cam.y * s.depth) % H + H) % H;
        const alpha = s.baseAlpha * (.78 + .22 * Math.sin(this.time * s.speed + s.phase));
        if (s.r > 1.16) {
          this._star(ctx, px, py, 8, s.tint, 0, alpha * .74);
        } else {
          ctx.globalAlpha = alpha;
          ctx.fillStyle = "#d7e5ff";
          ctx.fillRect(px, py, s.r * 1.4, s.r * 1.4);
        }
      }
      ctx.restore();
    }

    _drawStar(ctx, n, p, emphasis, alpha) {
      const person = n.kind === "person", topic = n.kind === "topic";
      const color = person ? "255,202,146" : topic ? "123,178,255" : TEMPERATURES[n.level];
      const phase = n.phase || 0;
      const flicker = 1 + .042 * Math.sin(this.time * (1 + phase * .14) + phase)
        + .021 * Math.sin(this.time * 2.31 - phase);
      const size = n.r * clamp(Math.sqrt(this.cam.scale), .45, 1.18) * flicker;
      const rays = Boolean(n.pinned || n.id === "person:owner" || emphasis || (person && n.deg > 4));
      const magnitude = .88 + .15 * Math.sin(phase * 9) + Math.min(.24, (n.deg || 0) * .028);
      const extent = person ? 3.45 : topic ? 3 : n.pinned ? 3.8 : 2.85;
      const radius = Math.max(person ? 15 : 10, size * extent * magnitude) * (emphasis ? 1.2 : 1);
      if (topic) {
        // A tight spray of unresolved companion stars distinguishes a topic.
        for (let i = 1; i <= 11; i++) {
          const a = i * 2.4 + phase;
          const d = Math.sqrt(i) * radius * .16;
          this._star(ctx, p.x + Math.cos(a) * d, p.y + Math.sin(a) * d * .74,
            4 + i % 5, color, 0, alpha * (.29 + i % 4 * .13));
        }
      }
      this._star(ctx, p.x, p.y, radius, color, rays, alpha);
      if (n.disputed || n.id === this.selectedId || this.matchSet.has(n.id)) {
        ctx.strokeStyle = n.disputed ? "#ff819d" : n.id === this.selectedId ? "#fff" : "#83d7ff";
        ctx.lineWidth = 1.3;
        for (let i = 0; i < 4; i++) {
          ctx.beginPath();
          ctx.arc(p.x, p.y, size + 8, i * TAU / 4 + .49, i * TAU / 4 + 1.08);
          ctx.stroke();
        }
      }
    }

    _render() {
      const ctx = this.ctx;
      const W = this.width, H = this.height;
      ctx.save();
      ctx.scale(this.dpr, this.dpr);
      this._drawSky(ctx, W, H);

      // Focus / dimming state.
      const focusId = this.hoveredId || (this.searchQuery ? null : this.selectedId);
      const focusNeighbors = focusId ? (this.adj.get(focusId) || new Set()) : null;
      const hasSearch = Boolean(this.searchQuery);
      const isHighlighted = (id) => {
        if (focusId) return id === focusId || focusNeighbors.has(id);
        if (hasSearch) return this.matchSet.has(id);
        return true;
      };

      const visibleNodes = this.nodes.filter(n => this._nodeVisible(n));
      const positions = new Map(visibleNodes.map(n => [n.id, this.worldToScreen(n.x, n.y)]));
      // Diffuse light traces the density of visible memories only.
      ctx.save();
      ctx.globalCompositeOperation = "lighter";
      const density = clamp(26 / visibleNodes.length, .12, 1);
      for (const n of visibleNodes) {
        if (n.kind === "memory") continue;
        const p = positions.get(n.id);
        const radius = clamp(105 + Math.sqrt(n.deg) * 45, 110, 320) * Math.min(1, this.cam.scale);
        this._star(ctx, p.x, p.y, radius, n.kind === "person" ? "211,127,80" : "69,112,234",
          0, (isHighlighted(n.id) ? .12 : .035) * density);
      }
      ctx.restore();

      // 5. Constellation silk edges.
      for (const e of this.edges) {
        const ps = positions.get(e.s.id), pt = positions.get(e.t.id);
        if (!ps || !pt) continue;
        const recalled = !this.reducedMotion && this.time - Math.max(e.s.recalled, e.t.recalled) < 1.8;
        const active = recalled || (focusId
          ? (e.s.id === focusId || e.t.id === focusId)
          : hasSearch
            ? (this.matchSet.has(e.s.id) && this.matchSet.has(e.t.id))
            : false);
        const alpha = recalled ? .8 : focusId ? (active ? 0.85 : 0.07) : hasSearch ? (active ? 0.72 : 0.1) : (e.kind === "related" ? 0.12 : 0.19);

        const mx = (ps.x + pt.x) / 2;
        const my = (ps.y + pt.y) / 2;
        const dx = pt.x - ps.x;
        const dy = pt.y - ps.y;
        const bend = e.kind === "related" ? 0.14 : e.kind === "evolved" ? 0.18 : 0.08;
        const cx = mx - dy * bend;
        const cy = my + dx * bend;

        ctx.save();
        if (e.kind === "evolved") {
          ctx.setLineDash([5, 4]);
          ctx.strokeStyle = `rgba(192, 132, 252, ${alpha})`;
          ctx.lineWidth = active ? 1.8 : 1.15;
        } else if (e.kind === "derived") {
          ctx.strokeStyle = `rgba(52, 211, 153, ${alpha})`;
          ctx.lineWidth = active ? 1.9 : 1.25;
        } else if (e.kind === "related") {
          ctx.setLineDash([2, 5]);
          ctx.strokeStyle = `rgba(125, 211, 252, ${alpha})`;
          ctx.lineWidth = active ? 1.5 : 1;
        } else {
          ctx.strokeStyle = `rgba(175, 205, 248, ${alpha})`;
          ctx.lineWidth = active ? 1.2 : 0.76;
        }
        ctx.beginPath();
        ctx.moveTo(ps.x, ps.y);
        ctx.quadraticCurveTo(cx, cy, pt.x, pt.y);
        ctx.stroke();
        ctx.setLineDash([]);

        if (active && !this.reducedMotion) {
          const t = (this.time * 0.55 + (e.s.phase % 1)) % 1;
          const it = 1 - t;
          const lx = it * it * ps.x + 2 * it * t * cx + t * t * pt.x;
          const ly = it * it * ps.y + 2 * it * t * cy + t * t * pt.y;
          const pg = ctx.createRadialGradient(lx, ly, 0, lx, ly, 6);
          pg.addColorStop(0, "rgba(255, 255, 255, 0.95)");
          pg.addColorStop(1, "rgba(56, 189, 248, 0)");
          ctx.fillStyle = pg;
          ctx.beginPath();
          ctx.arc(lx, ly, 6, 0, TAU);
          ctx.fill();
        }
        ctx.restore();
      }

      ctx.save();
      ctx.globalCompositeOperation = "lighter";
      this.fading = this.fading.filter(n => this.time - n.start < .65);
      for (const n of this.fading) {
        this._drawStar(ctx, n, this.worldToScreen(n.x, n.y), false, 1 - (this.time - n.start) / .65);
      }
      for (const n of visibleNodes) {
        const p = positions.get(n.id);
        if (p.x < -128 || p.x > W + 128 || p.y < -128 || p.y > H + 128) continue;
        const emphasis = n.id === focusId || this.matchSet.has(n.id) ||
          (!this.reducedMotion && this.time - n.recalled < 1.8);
        const fade = this.reducedMotion ? 1 : Math.min(1, (this.time - n.born) / .72);
        this._drawStar(ctx, n, p, emphasis, fade * (isHighlighted(n.id) ? 1 : .23) * (n.superseded ? .5 : 1));
      }
      ctx.restore();
      this._drawLabels(ctx, visibleNodes, focusId, focusNeighbors, hasSearch, W, H);
      ctx.restore();
    }

    _drawLabels(ctx, nodes, focusId, focusNeighbors, hasSearch, W, H) {
      const scored = nodes.map(n => {
        let prio = 10;
        if (n.id === this.selectedId) prio = 1000;
        else if (n.id === this.hoveredId) prio = 950;
        else if (hasSearch && this.matchSet.has(n.id)) prio = 880;
        else if (focusId && focusNeighbors?.has(n.id)) prio = 800;
        else if (n.id === "person:owner") prio = 780;
        else if (n.kind === "person") prio = 720;
        else if (n.kind === "topic") prio = 640;
        else if (n.pinned) prio = 520;
        else prio = 200 + Math.min(200, (n.deg || 0) * 35 + (n.reads || 0) * 15);
        return { n, prio };
      }).sort((a, b) => b.prio - a.prio);

      const placed = nodes.map(n => {
        const {x, y} = this.worldToScreen(n.x, n.y);
        return {x1: x - 10, y1: y - 10, x2: x + 10, y2: y + 10};
      });
      const overlaps = (box) => placed.some(b =>
        !(box.x2 < b.x1 || box.x1 > b.x2 || box.y2 < b.y1 || box.y1 > b.y2)
      );

      for (const { n, prio } of scored) {
        const hi = focusId
          ? (n.id === focusId || focusNeighbors.has(n.id))
          : hasSearch
            ? this.matchSet.has(n.id)
            : true;
        if (!hi && prio < 700) continue;
        if (prio < 800 && this.cam.scale < .55 && n.id !== "person:owner" && n.deg < 3) continue;
        if (n.kind === "memory" && this.cam.scale < 1.6 && prio < 800) continue;

        const p = this.worldToScreen(n.x, n.y);
        if (p.x < -80 || p.x > W + 80 || p.y < -30 || p.y > H + 30) continue;

        const isMajor = n.kind === "person" || n.kind === "topic" || n.id === focusId || n.id === this.selectedId;
        const fontSize = n.kind === "person" && W > 550 ? 13 : isMajor ? 12 : 11.5;
        ctx.font = `${prio >= 950 ? 600 : 450} ${fontSize}px Inter, "PingFang SC", "Microsoft YaHei", sans-serif`;
        const text = n.label;
        const tw = Math.min(ctx.measureText(text).width, W - 24);
        const offset = n.kind === "person" ? 19 : 16;
        const candidates = [
          [p.x + offset, p.y - 14], [p.x - tw - offset, p.y - 14],
          [p.x - tw / 2, p.y + offset + 7], [p.x - tw / 2, p.y - offset - 7],
        ];
        const boxes = candidates.map(([x, y]) => ({x1: x - 4, y1: y - 10, x2: x + tw + 4, y2: y + 10}));
        const box = boxes.find(b => b.x1 > 0 && b.x2 < W && b.y1 > 0 && b.y2 < H && !overlaps(b));
        if (!box && prio < 950 && n.id !== "person:owner") continue;
        const lx = box ? box.x1 + 4 : clamp(p.x - tw / 2, 8, W - tw - 8);
        const ly = box ? box.y1 + 10 : p.y + 25;
        placed.push(box || {x1: lx, y1: ly - 10, x2: lx + tw, y2: ly + 10});
        ctx.save();
        ctx.globalAlpha = hi ? (n.superseded ? .58 : .96) : .24;
        ctx.shadowColor = "#030715";
        ctx.shadowBlur = 5;
        ctx.fillStyle = n.kind === "person" ? "#fef3c7"
          : n.kind === "topic" ? "#bae6fd"
          : isMajor ? "#ffffff" : "#e2e8f0";
        ctx.textAlign = "left";
        ctx.textBaseline = "middle";
        ctx.fillText(text, lx, ly, tw);
        ctx.restore();
      }
    }
  }

  window.WxagdStarGraph = StarGraph;
})();
