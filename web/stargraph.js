(() => {
  const TAU = Math.PI * 2;
  const CLUSTER_PALETTE = [
    { hue: 204, rgb: "56, 189, 248" },  // sapphire
    { hue: 160, rgb: "52, 211, 153" },  // aurora emerald
    { hue: 264, rgb: "167, 139, 250" }, // amethyst
    { hue: 38,  rgb: "251, 191, 36" },  // warm gold
    { hue: 332, rgb: "244, 114, 182" }, // rose nebula
    { hue: 188, rgb: "34, 211, 238" },  // cyan starlight
  ];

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

      this.bgStars = this._createBgStars(150);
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
          r: 0.45 + rand() * 1.35,
          depth: 0.08 + rand() * 0.22,
          phase: rand() * TAU,
          speed: 0.35 + rand() * 1.1,
          baseAlpha: 0.16 + rand() * 0.55,
          tint: tints[Math.floor(rand() * tints.length)],
        });
      }
      return stars;
    }

    resize() {
      const parent = this.canvas.parentElement;
      if (!parent) return;
      const rect = parent.getBoundingClientRect();
      if (rect.width < 10 || rect.height < 10) return;
      this.width = rect.width;
      this.height = rect.height;
      this.dpr = Math.min(window.devicePixelRatio || 1, 2);
      this.canvas.width = Math.round(this.width * this.dpr);
      this.canvas.height = Math.round(this.height * this.dpr);
      this.canvas.style.width = this.width + "px";
      this.canvas.style.height = this.height + "px";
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
      const prevPos = new Map(this.nodes.map(n => [n.id, { x: n.x, y: n.y }]));
      const prevSel = keepSelection ? this.selectedId : null;

      this.nodes = [];
      this.nodeMap.clear();
      this.edges = [];
      this.adj.clear();
      this.clusters.clear();

      const rawNodes = graph?.nodes || [];
      const rawEdges = graph?.edges || [];

      // Assign cluster color & radial anchor positions.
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

      const ringR = Math.max(210, 150 + clusterNames.length * 24);
      clusterNames.forEach((name, idx) => {
        const angle = -Math.PI / 2 + (idx / Math.max(1, clusterNames.length)) * TAU;
        const pal = CLUSTER_PALETTE[idx % CLUSTER_PALETTE.length];
        this.clusters.set(name, {
          name,
          rgb: pal.rgb,
          anchorX: Math.cos(angle) * ringR,
          anchorY: Math.sin(angle) * ringR,
          cx: Math.cos(angle) * ringR,
          cy: Math.sin(angle) * ringR,
          radius: 88,
          count: 0,
        });
      });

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

      this.selectedId = prevSel && this.nodeMap.has(prevSel) ? prevSel : null;
      this._prewarm(prevPos.size ? 45 : 150);
      this.energy = 0.35;
      this.setSearch(this.searchQuery, false);
      if (!prevPos.size) this.fitToView(false);
      this._startLoop();
    }

    relayout() {
      // Reset to fresh golden-angle constellation layout and re-settle smoothly.
      const clusterNames = [...this.clusters.keys()];
      const ringR = Math.max(210, 150 + clusterNames.length * 24);
      const memberIdx = new Map();
      clusterNames.forEach((name, idx) => {
        const angle = -Math.PI / 2 + (idx / Math.max(1, clusterNames.length)) * TAU + 0.18;
        const cl = this.clusters.get(name);
        cl.anchorX = Math.cos(angle) * ringR;
        cl.anchorY = Math.sin(angle) * ringR;
      });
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
        this.targetCam.x = node.x;
        this.targetCam.y = node.y;
        this.targetCam.scale = Math.max(this.targetCam.scale, 1.15);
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
      const before = this.screenToWorld(screenX, screenY, this.targetCam);
      this.targetCam.scale = clamp(this.targetCam.scale * factor, 0.35, 3.2);
      const after = this.screenToWorld(screenX, screenY, this.targetCam);
      this.targetCam.x += before.x - after.x;
      this.targetCam.y += before.y - after.y;
    }

    fitToView(animate = true) {
      const vis = this.nodes.filter(n => this._nodeVisible(n));
      if (!vis.length) {
        this.targetCam = { x: 0, y: 0, scale: 1 };
        if (!animate) this.cam = { ...this.targetCam };
        return;
      }
      let minX = Infinity, maxX = -Infinity, minY = Infinity, maxY = -Infinity;
      for (const n of vis) {
        minX = Math.min(minX, n.x - 95);
        maxX = Math.max(maxX, n.x + 95);
        minY = Math.min(minY, n.y - 75);
        maxY = Math.max(maxY, n.y + 75);
      }
      const spanX = Math.max(220, maxX - minX);
      const spanY = Math.max(220, maxY - minY);
      const pad = 64;
      const scale = clamp(Math.min((this.width - pad * 2) / spanX, (this.height - pad * 2) / spanY), 0.42, 1.45);
      this.targetCam = { x: (minX + maxX) / 2, y: (minY + maxY) / 2, scale };
      if (!animate) this.cam = { ...this.targetCam };
    }

    focusNodes(ids) {
      const list = ids.map(id => this.nodeMap.get(id)).filter(Boolean);
      if (!list.length) return;
      if (list.length === 1) {
        this.targetCam = { x: list[0].x, y: list[0].y, scale: clamp(this.targetCam.scale, 1.1, 1.65) };
        return;
      }
      let minX = Infinity, maxX = -Infinity, minY = Infinity, maxY = -Infinity;
      for (const n of list) {
        minX = Math.min(minX, n.x - 80);
        maxX = Math.max(maxX, n.x + 80);
        minY = Math.min(minY, n.y - 80);
        maxY = Math.max(maxY, n.y + 80);
      }
      const scale = clamp(Math.min((this.width - 140) / Math.max(180, maxX - minX), (this.height - 140) / Math.max(180, maxY - minY)), 0.55, 1.5);
      this.targetCam = { x: (minX + maxX) / 2, y: (minY + maxY) / 2, scale };
    }

    worldToScreen(wx, wy, cam = this.cam) {
      return {
        x: (wx - cam.x) * cam.scale + this.width / 2,
        y: (wy - cam.y) * cam.scale + this.height / 2,
      };
    }

    screenToWorld(sx, sy, cam = this.cam) {
      return {
        x: (sx - this.width / 2) / cam.scale + cam.x,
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
          ideal = 185;
          k = 0.022;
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
            const pull = n.kind === "topic" ? 0.026 : 0.014;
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

      // 5. Update cluster bounding circles.
      for (const cl of this.clusters.values()) {
        cl.cx = 0; cl.cy = 0; cl.count = 0; cl.radius = 60;
      }
      for (const n of nodes) {
        if (n.id === "person:owner" || !this._nodeVisible(n)) continue;
        const cl = this.clusters.get(n.cluster);
        if (!cl) continue;
        cl.cx += n.x;
        cl.cy += n.y;
        cl.count++;
      }
      for (const cl of this.clusters.values()) {
        if (cl.count > 0) {
          cl.cx /= cl.count;
          cl.cy /= cl.count;
        }
      }
      for (const n of nodes) {
        if (n.id === "person:owner" || !this._nodeVisible(n)) continue;
        const cl = this.clusters.get(n.cluster);
        if (!cl) continue;
        const d = Math.hypot(n.x - cl.cx, n.y - cl.cy) + n.r + 34;
        if (d > cl.radius) cl.radius = d;
      }

      return totalSpeed / Math.max(1, nCount);
    }

    _hitTest(sx, sy) {
      const w = this.screenToWorld(sx, sy);
      let best = null;
      let bestDist = Infinity;
      const pad = 10 / this.cam.scale;
      for (let i = this.nodes.length - 1; i >= 0; i--) {
        const n = this.nodes[i];
        if (!this._nodeVisible(n)) continue;
        const d = Math.hypot(n.x - w.x, n.y - w.y);
        const hitR = n.r + pad;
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
          this.targetCam.x -= dx / this.cam.scale;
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
        if (!this.pointerMoved) {
          const pos = getPos(e);
          const hit = this._hitTest(pos.x, pos.y);
          if (hit) this.selectNode(hit.id, false);
          else if (this.selectedId) this.selectNode(null, false);
        }
        this.draggingNode = null;
        this.panning = false;
        this.canvas.style.cursor = this.hoveredId ? "pointer" : "grab";
        try { this.canvas.releasePointerCapture(e.pointerId); } catch {}
      };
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
        const dt = Math.min(0.05, (now - prev) / 1000);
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

    _nodeColor(n) {
      if (n.id === "person:owner") return { core: "#fbbf24", glow: "251, 191, 36", ring: "#fde68a" };
      if (n.kind === "person") return { core: "#f59e0b", glow: "245, 158, 11", ring: "#fed7aa" };
      if (n.kind === "topic") return { core: "#38bdf8", glow: "56, 189, 248", ring: "#bae6fd" };
      if (n.level === 0) return { core: "#e2e8f0", glow: "203, 213, 225", ring: "#f8fafc" };
      if (n.level === 1) return { core: "#34d399", glow: "52, 211, 153", ring: "#a7f3d0" };
      if (n.level === 2) return { core: "#22d3ee", glow: "34, 211, 238", ring: "#a5f3fc" };
      if (n.level === 3) return { core: "#fb923c", glow: "251, 146, 60", ring: "#fed7aa" };
      return { core: "#a78bfa", glow: "167, 139, 250", ring: "#ddd6fe" }; // L4 private
    }

    _render() {
      const ctx = this.ctx;
      const W = this.width, H = this.height;
      ctx.save();
      ctx.scale(this.dpr, this.dpr);

      // 1. Deep midnight astronomical sky backdrop.
      const sky = ctx.createRadialGradient(W * 0.52, H * 0.44, 20, W * 0.5, H * 0.5, Math.max(W, H) * 0.82);
      sky.addColorStop(0, "#101930");
      sky.addColorStop(0.55, "#090e1c");
      sky.addColorStop(1, "#05070f");
      ctx.fillStyle = sky;
      ctx.fillRect(0, 0, W, H);

      // Ambient cosmic dust clouds (soft parallax).
      const nebulae = [
        { wx: -260, wy: -140, r: 320, col: "56, 189, 248", a: 0.06 },
        { wx: 280,  wy: -110, r: 340, col: "139, 92, 246", a: 0.065 },
        { wx: 60,   wy: 220,  r: 300, col: "16, 185, 129", a: 0.05 },
      ];
      for (const nb of nebulae) {
        const sx = W / 2 + (nb.wx - this.cam.x * 0.35) * Math.min(1.2, this.cam.scale);
        const sy = H / 2 + (nb.wy - this.cam.y * 0.35) * Math.min(1.2, this.cam.scale);
        const g = ctx.createRadialGradient(sx, sy, 0, sx, sy, nb.r);
        g.addColorStop(0, `rgba(${nb.col}, ${nb.a})`);
        g.addColorStop(1, `rgba(${nb.col}, 0)`);
        ctx.fillStyle = g;
        ctx.fillRect(0, 0, W, H);
      }

      // 2. Subtle astronomical dot grid (aligned to world space).
      this._drawDotGrid(ctx, W, H);

      // 3. Twinkling background micro-stars with gentle parallax.
      for (const s of this.bgStars) {
        const px = ((s.x * W - this.cam.x * s.depth) % W + W) % W;
        const py = ((s.y * H - this.cam.y * s.depth) % H + H) % H;
        const twinkle = this.reducedMotion ? 1 : (0.55 + 0.45 * Math.sin(this.time * s.speed + s.phase));
        ctx.fillStyle = `rgba(${s.tint}, ${(s.baseAlpha * twinkle).toFixed(3)})`;
        ctx.beginPath();
        ctx.arc(px, py, s.r, 0, TAU);
        ctx.fill();
      }

      // Focus / dimming state.
      const focusId = this.hoveredId || this.selectedId;
      const focusNeighbors = focusId ? (this.adj.get(focusId) || new Set()) : null;
      const hasSearch = Boolean(this.searchQuery);
      const isHighlighted = (id) => {
        if (focusId) return id === focusId || focusNeighbors.has(id);
        if (hasSearch) return this.matchSet.has(id);
        return true;
      };

      // 4. Constellation cluster halos & dashed orbit circles.
      for (const cl of this.clusters.values()) {
        if (cl.count < 1) continue;
        const p = this.worldToScreen(cl.cx, cl.cy);
        const r = cl.radius * this.cam.scale;
        if (p.x + r < -40 || p.x - r > W + 40 || p.y + r < -40 || p.y - r > H + 40) continue;

        const dim = focusId && this.nodeMap.get(focusId)?.cluster !== cl.name ? 0.35 : 1;
        const aura = ctx.createRadialGradient(p.x, p.y, r * 0.1, p.x, p.y, r);
        aura.addColorStop(0, `rgba(${cl.rgb}, ${(0.075 * dim).toFixed(3)})`);
        aura.addColorStop(0.75, `rgba(${cl.rgb}, ${(0.028 * dim).toFixed(3)})`);
        aura.addColorStop(1, `rgba(${cl.rgb}, 0)`);
        ctx.fillStyle = aura;
        ctx.beginPath();
        ctx.arc(p.x, p.y, r, 0, TAU);
        ctx.fill();

        ctx.save();
        ctx.setLineDash([4, 6]);
        ctx.strokeStyle = `rgba(${cl.rgb}, ${(0.22 * dim).toFixed(3)})`;
        ctx.lineWidth = 1;
        ctx.beginPath();
        ctx.arc(p.x, p.y, r, 0, TAU);
        ctx.stroke();
        ctx.restore();

        // Cluster header badge at top of circle.
        if (r > 34) {
          ctx.save();
          ctx.font = `600 11px Inter, "PingFang SC", "Microsoft YaHei", sans-serif`;
          ctx.fillStyle = `rgba(${cl.rgb}, ${(0.72 * dim).toFixed(3)})`;
          ctx.textAlign = "center";
          ctx.textBaseline = "bottom";
          ctx.fillText("✦ " + cl.name, p.x, p.y - r - 6);
          ctx.restore();
        }
      }

      // 5. Constellation silk edges.
      for (const e of this.edges) {
        if (!this._nodeVisible(e.s) || !this._nodeVisible(e.t)) continue;
        const ps = this.worldToScreen(e.s.x, e.s.y);
        const pt = this.worldToScreen(e.t.x, e.t.y);
        const active = focusId
          ? (e.s.id === focusId || e.t.id === focusId)
          : hasSearch
            ? (this.matchSet.has(e.s.id) && this.matchSet.has(e.t.id))
            : false;
        const alpha = focusId ? (active ? 0.85 : 0.07) : hasSearch ? (active ? 0.72 : 0.1) : (e.kind === "related" ? 0.24 : 0.34);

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
          ctx.strokeStyle = `rgba(148, 163, 184, ${alpha})`;
          ctx.lineWidth = active ? 1.5 : 0.95;
        }
        ctx.beginPath();
        ctx.moveTo(ps.x, ps.y);
        ctx.quadraticCurveTo(cx, cy, pt.x, pt.y);
        ctx.stroke();
        ctx.setLineDash([]);

        // Midpoint starlight bead (like image 1!).
        const bx = 0.25 * ps.x + 0.5 * cx + 0.25 * pt.x;
        const by = 0.25 * ps.y + 0.5 * cy + 0.25 * pt.y;
        ctx.fillStyle = `rgba(226, 232, 240, ${(alpha * 0.75).toFixed(3)})`;
        ctx.beginPath();
        ctx.arc(bx, by, active ? 2 : 1.25, 0, TAU);
        ctx.fill();

        // Traveling starlight pulse along active edges!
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

      // 6. Luminous star nodes.
      const visibleNodes = this.nodes.filter(n => this._nodeVisible(n));
      for (const n of visibleNodes) {
        const p = this.worldToScreen(n.x, n.y);
        const r = n.r * clamp(this.cam.scale, 0.72, 1.38);
        if (p.x + r * 4 < 0 || p.x - r * 4 > W || p.y + r * 4 < 0 || p.y - r * 4 > H) continue;

        const col = this._nodeColor(n);
        const hi = isHighlighted(n.id);
        const isFocus = n.id === focusId || n.id === this.selectedId;
        const isMatch = hasSearch && this.matchSet.has(n.id);
        const baseAlpha = n.superseded ? 0.45 : 1;
        const alpha = hi ? baseAlpha : baseAlpha * 0.18;

        ctx.save();
        ctx.globalAlpha = alpha;

        // Soft stellar corona.
        const pulse = this.reducedMotion ? 1 : (0.9 + 0.1 * Math.sin(this.time * 1.9 + n.phase));
        const glowR = r * (isFocus || isMatch ? 3.8 : n.kind === "person" ? 3.3 : 2.4) * pulse;
        const corona = ctx.createRadialGradient(p.x, p.y, r * 0.2, p.x, p.y, glowR);
        corona.addColorStop(0, `rgba(${col.glow}, ${isFocus ? 0.62 : 0.36})`);
        corona.addColorStop(0.5, `rgba(${col.glow}, ${isFocus ? 0.22 : 0.1})`);
        corona.addColorStop(1, `rgba(${col.glow}, 0)`);
        ctx.fillStyle = corona;
        ctx.beginPath();
        ctx.arc(p.x, p.y, glowR, 0, TAU);
        ctx.fill();

        // Pinned golden orbit ring.
        if (n.pinned) {
          ctx.save();
          ctx.strokeStyle = "rgba(251, 191, 36, 0.75)";
          ctx.lineWidth = 1.2;
          ctx.setLineDash([3, 3]);
          ctx.beginPath();
          ctx.arc(p.x, p.y, r + 5, 0, TAU);
          ctx.stroke();
          ctx.restore();
        }

        // Disputed warning halo.
        if (n.disputed) {
          ctx.strokeStyle = "rgba(251, 113, 133, 0.85)";
          ctx.lineWidth = 1.6;
          ctx.beginPath();
          ctx.arc(p.x, p.y, r + 4.5, 0, TAU);
          ctx.stroke();
        }

        // Selection or search ring.
        if (n.id === this.selectedId || isMatch) {
          ctx.strokeStyle = n.id === this.selectedId ? "#ffffff" : "#38bdf8";
          ctx.lineWidth = 1.8;
          ctx.beginPath();
          ctx.arc(p.x, p.y, r + 6.5, 0, TAU);
          ctx.stroke();
        }

        // Node body shape by kind.
        if (n.kind === "person") {
          // 4-point diffraction star flare behind warm gold star.
          ctx.strokeStyle = "rgba(254, 243, 199, 0.55)";
          ctx.lineWidth = 1.2;
          const spike = r * 1.95;
          ctx.beginPath();
          ctx.moveTo(p.x - spike, p.y); ctx.lineTo(p.x + spike, p.y);
          ctx.moveTo(p.x, p.y - spike); ctx.lineTo(p.x, p.y + spike);
          ctx.stroke();

          ctx.fillStyle = col.core;
          ctx.beginPath();
          ctx.arc(p.x, p.y, r, 0, TAU);
          ctx.fill();
          ctx.fillStyle = "#fffbeb";
          ctx.beginPath();
          ctx.arc(p.x, p.y, r * 0.42, 0, TAU);
          ctx.fill();
        } else if (n.kind === "topic") {
          // Crisp diamond beacon.
          ctx.fillStyle = col.core;
          ctx.beginPath();
          ctx.moveTo(p.x, p.y - r);
          ctx.lineTo(p.x + r, p.y);
          ctx.lineTo(p.x, p.y + r);
          ctx.lineTo(p.x - r, p.y);
          ctx.closePath();
          ctx.fill();
          ctx.strokeStyle = col.ring;
          ctx.lineWidth = 1.2;
          ctx.stroke();
        } else {
          // Luminous circular star with bright specular center.
          ctx.fillStyle = col.core;
          ctx.beginPath();
          ctx.arc(p.x, p.y, r, 0, TAU);
          ctx.fill();
          ctx.fillStyle = "rgba(255,255,255,0.72)";
          ctx.beginPath();
          ctx.arc(p.x - r * 0.22, p.y - r * 0.22, r * 0.34, 0, TAU);
          ctx.fill();
        }
        ctx.restore();
      }

      // 7. Priority-ordered anti-overlap labels.
      this._drawLabels(ctx, visibleNodes, focusId, focusNeighbors, hasSearch, W, H);
      ctx.restore();
    }

    _drawDotGrid(ctx, W, H) {
      const step = clamp(44 * this.cam.scale, 24, 96);
      const ox = ((W / 2 - this.cam.x * this.cam.scale) % step + step) % step;
      const oy = ((H / 2 - this.cam.y * this.cam.scale) % step + step) % step;
      ctx.fillStyle = "rgba(148, 163, 184, 0.14)";
      for (let x = ox; x < W; x += step) {
        for (let y = oy; y < H; y += step) {
          ctx.fillRect(x - 0.6, y - 0.6, 1.2, 1.2);
        }
      }
    }

    _drawLabels(ctx, nodes, focusId, focusNeighbors, hasSearch, W, H) {
      const scored = nodes.map(n => {
        let prio = 10;
        if (n.id === this.selectedId) prio = 1000;
        else if (n.id === this.hoveredId) prio = 950;
        else if (hasSearch && this.matchSet.has(n.id)) prio = 880;
        else if (focusId && focusNeighbors?.has(n.id)) prio = 800;
        else if (n.kind === "person") prio = 720;
        else if (n.kind === "topic") prio = 640;
        else if (n.pinned) prio = 520;
        else prio = 200 + Math.min(200, (n.deg || 0) * 35 + (n.reads || 0) * 15);
        return { n, prio };
      }).sort((a, b) => b.prio - a.prio);

      const placed = [];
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
        if (n.kind === "memory" && this.cam.scale < 0.58 && prio < 520) continue;

        const p = this.worldToScreen(n.x, n.y);
        if (p.x < -80 || p.x > W + 80 || p.y < -30 || p.y > H + 30) continue;

        const isMajor = n.kind === "person" || n.kind === "topic" || n.id === focusId || n.id === this.selectedId;
        const fontSize = n.kind === "person" ? 13 : isMajor ? 12 : 11.5;
        ctx.font = `${isMajor ? 600 : 450} ${fontSize}px Inter, "PingFang SC", "Microsoft YaHei", sans-serif`;
        const text = n.label;
        const tw = ctx.measureText(text).width;
        const r = n.r * clamp(this.cam.scale, 0.72, 1.38);
        const lx = p.x + r + 8;
        const ly = p.y;
        const box = { x1: lx - 4, y1: ly - fontSize * 0.75, x2: lx + tw + 6, y2: ly + fontSize * 0.75 };

        if (prio < 800 && overlaps(box)) continue;
        placed.push(box);

        ctx.save();
        ctx.globalAlpha = hi ? (n.superseded ? 0.58 : 0.96) : 0.22;
        if (n.id === focusId || n.id === this.selectedId || n.kind === "person") {
          ctx.fillStyle = "rgba(8, 13, 27, 0.78)";
          ctx.strokeStyle = n.kind === "person" ? "rgba(251, 191, 36, 0.42)" : "rgba(148, 163, 184, 0.35)";
          ctx.lineWidth = 1;
          ctx.beginPath();
          ctx.roundRect(box.x1, box.y1, box.x2 - box.x1, box.y2 - box.y1, 4);
          ctx.fill();
          ctx.stroke();
        } else {
          ctx.shadowColor = "rgba(4, 7, 15, 0.95)";
          ctx.shadowBlur = 5;
        }
        ctx.fillStyle = n.kind === "person" ? "#fef3c7"
          : n.kind === "topic" ? "#bae6fd"
          : isMajor ? "#ffffff" : "#e2e8f0";
        ctx.textAlign = "left";
        ctx.textBaseline = "middle";
        ctx.fillText(text, lx, ly);
        ctx.restore();
      }
    }
  }

  window.WxagdStarGraph = StarGraph;
})();
