window.memoryPanel = ({$, all, node, api, adminPost, showToast, dateTime, isPaused}) => {
  const {tr, english} = window.wxLocale;
  let memoryRequest = 0, memoryOffset = 0, memoryQuery = "";
  let memoryViewMode = "graph";
  let memoryBound = false;
  let starGraph = null;
  function ensureStarGraph() {
    if (!starGraph && window.WxagdStarGraph && $("star-canvas")) {
      starGraph = new window.WxagdStarGraph($("star-canvas"), {
        onSelect: renderStarInspector,
      });
    }
    return starGraph;
  }

  function refreshMemoryView() {
    if (memoryViewMode === "graph") loadMemoryGraph();
    else loadMemory(memoryOffset, memoryQuery);
  }

  function renderStarInspector(n, neighbors = []) {
    const panel = $("star-inspector");
    if (!n) {
      panel.hidden = true;
      return;
    }
    panel.hidden = false;
    const tag = $("star-detail-kind");
    tag.className = "star-tag";
    if (n.kind === "person") {
      tag.textContent = n.id === "person:owner" ? tr("管理员主星") : tr("联系人主星");
      tag.classList.add("is-person");
    } else if (n.kind === "topic") {
      tag.textContent = tr("主题星团");
      tag.classList.add("is-topic");
    } else if (n.level === 0) {
      tag.textContent = tr("L0 · 全局规则");
      tag.classList.add("is-l0");
    } else if (n.level === 1) {
      tag.textContent = tr("L1 · 可社交使用");
      tag.classList.add("is-l1");
    } else if (n.level === 2) {
      tag.textContent = tr("L2 · 群聊记忆");
      tag.classList.add("is-l2");
    } else if (n.level === 3) {
      tag.textContent = tr("L3 · 联系人私聊");
      tag.classList.add("is-l3");
    } else {
      tag.textContent = tr("L4 · 管理员私密");
    }

    $("star-detail-title").textContent = n.kind === "memory" ? (n.personName && n.level !== 0 ? `${n.personName} · ${n.cluster}` : n.cluster) : n.label;

    const metaParts = [];
    if (n.kind === "person" && n.aliases?.length) metaParts.push(tr("别名：") + n.aliases.join(" / "));
    if (n.kind === "topic") metaParts.push((english ? `Linked memories: ${neighbors.filter(x => x.node.kind === "memory").length}` : `共 ${neighbors.filter(x => x.node.kind === "memory").length} 条关联记忆`));
    if (n.kind === "memory") {
      const expired = n.expires > 0 && n.expires <= Date.now();
      if (n.personName) metaParts.push(tr("归属 ") + n.personName);
      if (n.created) metaParts.push(dateTime.format(n.created));
      if (n.reads > 0) metaParts.push((english ? `Recalls: ${n.reads}` : `已召回 ${n.reads} 次`));
      if (n.pinned) metaParts.push(tr("✦ 长期保留"));
      if (n.superseded || expired) metaParts.push(tr("历史版本"));
      else if (n.expires > 0) metaParts.push(tr("有效期至 ") + dateTime.format(n.expires));
      if (n.disputed) metaParts.push(tr("⚠ 待确认"));
    }
    $("star-detail-meta").textContent = metaParts.join(" · ");

    const body = $("star-detail-body");
    if (n.kind === "memory") {
      body.hidden = false;
      body.textContent = n.content;
    } else if (n.kind === "person") {
      body.hidden = false;
      body.textContent = n.id === "person:owner"
        ? tr("已核验的跨渠道管理员主体。点击下方星团或记忆节点可快速穿梭查看。")
        : tr("该联系人在对话中沉淀的独立记忆星团（聊天时仍严格执行跨会话隐私隔离，仅管理员后台可见全貌）。");
    } else {
      body.hidden = true;
      body.textContent = "";
    }

    const linksWrap = $("star-detail-links-wrap");
    const linksBox = $("star-detail-links");
    linksBox.replaceChildren();
    if (neighbors.length) {
      linksWrap.hidden = false;
      for (const { node: nb, edge } of neighbors.slice(0, 18)) {
        const prefix = edge.kind === "evolved" ? "↺ " : edge.kind === "derived" ? "◈ " : edge.kind === "related" ? "≈ " : "· ";
        const chip = node("button", prefix + nb.label, "star-link-chip");
        chip.type = "button";
        chip.title = (edge.label || "") + (nb.content ? " · " + nb.content : "");
        chip.onclick = () => ensureStarGraph()?.selectNode(nb.id, true);
        linksBox.append(chip);
      }
    } else {
      linksWrap.hidden = true;
    }

    const provWrap = $("star-detail-prov-wrap");
    const provList = $("star-detail-prov");
    provList.replaceChildren();
    if (n.kind === "memory") {
      const rows = [
        [tr("编号"), n.id], [tr("上一版"), n.previous], [tr("关系方"), n.other],
        [tr("窗口"), n.window], [tr("来源"), n.source],
      ].filter(([, v]) => Boolean(v));
      provWrap.hidden = !rows.length;
      for (const [k, v] of rows) {
        const dt = document.createElement("dt"), dd = document.createElement("dd");
        dt.textContent = k;
        dd.textContent = v;
        provList.append(dt, dd);
      }
    } else {
      provWrap.hidden = true;
    }

    const actions = $("star-detail-actions");
    actions.replaceChildren();
    if (n.kind === "memory") {
      const entry = {
        ID: n.id, Content: n.content, Kind: n.category || "person",
        Previous: n.previous || "", Window: n.window || "", Source: n.source || "",
        Other: n.other || "", Level: n.level, Created: n.created || 0,
        Expires: n.expires || 0, Pinned: Boolean(n.pinned), Disputed: Boolean(n.disputed),
      };
      const expired = entry.Expires > 0 && entry.Expires <= Date.now();
      const shareable = entry.Level === 4 && entry.Window.startsWith("webui:") &&
        /^(我)?(喜欢|爱喝|不喜欢|偏好)[一-龥a-zA-Z ]{1,16}$/.test(entry.Content);
      if (memoryBound && n.isOwner && !entry.Previous && !expired && !entry.Disputed && !n.superseded && entry.Kind === "person" && (entry.Level === 1 || shareable)) {
        const btn = node("button", shareable ? tr("授权社交使用") : tr("收回至私聊"));
        btn.type = "button";
        btn.onclick = async () => {
          if (!confirm(shareable ? tr("允许在你参与的群聊中使用这条偏好？") : tr("将这条偏好收回至管理员私聊，并清理相关窗口的旧上下文？"))) return;
          const request = memoryRequest;
          try {
            await api("/api/memory/change", {
              method: "POST", headers: { "X-Wxagd-Action": "memory", "Content-Type": "application/json" },
              body: JSON.stringify({ action: shareable ? "share" : "restrict", id: entry.ID, confirm: entry.ID }),
            });
            if (request === memoryRequest) refreshMemoryView();
          } catch (err) { showToast(err.message, true); }
        };
        actions.append(btn);
      }
      if (memoryBound && n.isOwner && [3, 4].includes(entry.Level) && !expired && !n.superseded) {
        const btn = node("button", tr("更正"));
        btn.type = "button";
        btn.onclick = () => editMemory("correct", entry);
        actions.append(btn);
      }
      const del = node("button", tr("遗忘"), "memory-forget");
      del.type = "button";
      del.onclick = () => editMemory("forget", entry);
      actions.append(del);
    }
    actions.hidden = !actions.childElementCount;
  }

  function renderMemorySummary({ bound, aliases, pendingResets }, pending, pairs, paired, request) {
    memoryBound = Boolean(bound);
    $("owner-pairs").replaceChildren();
    for (const pair of pairs || []) {
      const label = paired ? tr("拆分身份") : tr("合并本人身份");
      const suffix = pairs.length > 1 ? " · …" + pair[1].slice(-5) : "";
      const btn = node("button", label + suffix);
      const details = node("details");
      details.append(node("summary", tr("身份详情") + suffix),
        node("div", "Native · " + pair[0] + " / " + pair[1]),
        node("div", "OC · " + pair[2] + " / " + pair[3]));
      btn.onclick = async () => {
        if (!isPaused()) return showToast(tr("请先在顶部暂停自动回复"), true);
        if (!confirm(label + tr("？请核实这两个私聊账号均属于本人。\nNative ") + pair[0] + " / " + pair[1] + "\nOC " + pair[2] + " / " + pair[3] + tr("\n合并后，两端私聊都能读取本人此前的私密记忆。旧记忆及其更正保留原归属。拆分后各端仅保留自己的访问权限，共享记忆暂停使用，重新合并同一对身份后恢复。操作会清理相关会话上下文和待整理样本。"))) return;
        btn.disabled = true;
        try {
          await adminPost("memory/pair", { action: paired ? "split" : "link", pair });
          if (request === memoryRequest) refreshMemoryView();
        } catch (err) { btn.disabled = false; showToast(err.message, true); }
      };
      $("owner-pairs").append(btn, details);
    }
    $("memory-scope").className = "badge badge-ok";
    $("memory-scope").textContent = tr("全量记忆（含联系人与群聊）");
    $("memory-pending").textContent = pending + tr(" 条");
    $("memory-resets").textContent = pendingResets + tr(" 个");
    $("memory-owner").textContent = bound
      ? [tr("Native 与 OC 管理员身份已核验"), aliases?.[0] || tr("管理员本人")].join(" · ")
      : tr("核验 Native 与 OC 管理员绑定后，可管理本人私密记忆。");
    $("memory-add").hidden = !bound;
  }

  function setMemoryView(mode, load = true) {
    memoryViewMode = mode === "list" ? "list" : "graph";
    const isGraph = memoryViewMode === "graph";
    $("memory-view-graph").classList.toggle("active", isGraph);
    $("memory-view-list").classList.toggle("active", !isGraph);
    $("memory-view-graph").setAttribute("aria-selected", String(isGraph));
    $("memory-view-list").setAttribute("aria-selected", String(!isGraph));
    $("memory-graph-panel").hidden = !isGraph;
    $("memory-list-panel").hidden = isGraph;
    $("memory-form").hidden = isGraph;
    const g = ensureStarGraph();
    if (g) g.setVisible(isGraph && !$("tab-memory").classList.contains("hidden"));
    if (load) refreshMemoryView();
  }

  function editMemory(action, entry = {}) {
    const removing = action === "forget";
    const field = $("memory-content");
    const submit = $("memory-submit");
    $("memory-title").textContent = {create: tr("新增私密记忆"), correct: tr("更正私密记忆"), forget: tr("遗忘记忆")}[action];
    $("memory-hint").textContent = {
      create: tr("仅已核验的管理员本人可见。"),
      correct: tr("保存后将生成新版本，原记录保留在历史版本中。"),
      forget: tr("所有版本、同来源记录及派生摘要都会永久删除。此操作无法撤销。"),
    }[action];
    $("memory-error").textContent = "";
    $("memory-preview").hidden = !removing;
    $("memory-preview").textContent = removing ? entry.Content : "";
    $("memory-field").hidden = field.disabled = removing;
    field.value = removing ? "" : entry.Content || "";
    const expiry = $("memory-expiry"), pin = $("memory-pin");
    $("memory-retention").hidden = action !== "create";
    expiry.value = "";
    pin.checked = expiry.disabled = false;
    pin.onchange = () => { expiry.disabled = pin.checked; };
    submit.textContent = removing ? tr("确认遗忘") : tr("保存记忆");
    submit.classList.toggle("memory-danger", removing);
    submit.disabled = false;
    const editor = $("memory-editor");
    editor.onsubmit = async event => {
      event.preventDefault();
      const request = memoryRequest;
      const handler = editor.onsubmit;
      submit.disabled = true;
      $("memory-error").textContent = "";
      try {
        await api("/api/memory/change", {
          method: "POST", headers: {"Content-Type": "application/json", "X-Wxagd-Action": "memory"},
          body: JSON.stringify({
            action, id: entry.ID, content: field.value, pinned: pin.checked,
            expires: !pin.checked && expiry.value ? new Date(expiry.value).getTime() : 0,
            confirm: removing ? entry.ID : undefined,
          }),
        });
        if (request !== memoryRequest) return;
        showToast(removing ? tr("记忆已遗忘") : tr("记忆已保存"));
        $("memory-query").value = "";
        $("memory-dialog").close();
        refreshMemoryView();
      } catch (err) {
        if (request !== memoryRequest || editor.onsubmit !== handler) return;
        $("memory-error").textContent = err.message;
        submit.disabled = false;
        if (err.status === 409) { refreshMemoryView(); showToast(err.message, true); }
      }
    };
    $("memory-dialog").showModal();
    (removing ? $("memory-cancel") : field).focus();
  }
  $("memory-export").onclick = async () => {
    if (!confirm(tr("下载全部可见的有效记忆？文件可能含私密正文，请妥善保管。历史、争议和疑似凭据内容会跳过。"))) return;
    const request = memoryRequest;
    try {
      const data = await adminPost("memory/export", {});
      if (request !== memoryRequest) return;
      const link = node("a");
      link.href = URL.createObjectURL(new Blob([JSON.stringify(data, null, 2)], {type:"application/json"}));
      link.download = "wxagd-memory.json";
      link.click();
      setTimeout(() => URL.revokeObjectURL(link.href), 30000);
    } catch (err) { showToast(err.message); }
  };
  $("memory-add").onclick = () => editMemory("create");
  $("memory-cancel").onclick = () => $("memory-dialog").close();

  function clearMemory() {
    memoryRequest++;
    $("memory-dialog").close();
    $("memory-editor").onsubmit = null;
    $("memory-content").value = "";
    $("memory-add").hidden = $("memory-pager").hidden = true;
    $("star-inspector").hidden = true;
    $("star-empty").hidden = true;
    $("star-search-meta").hidden = true;
    expandGraph(false);
    if (starGraph) starGraph.setVisible(false);
    for (const id of ["memory-list", "owner-pairs", "memory-owner", "memory-status", "memory-preview", "memory-error"]) $(id).replaceChildren();
    for (const id of ["memory-scope", "memory-pending", "memory-resets"]) $(id).textContent = "—";
    $("memory-scope").className = "badge";
    $("memory-status").className = "";
  }

  function memoryRow(entry, bound) {
    const row = $("memory-row").content.firstElementChild.cloneNode(true);
    const find = selector => row.querySelector(selector);
    const expired = entry.Expires > 0 && entry.Expires <= Date.now();
    const badge = find(".badge");
    badge.textContent = expired ? tr("历史版本") : entry.Disputed ? tr("待确认") : tr("已记录");
    if (!expired) badge.classList.add(entry.Disputed ? "badge-warn" : "badge-ok");
    find("time").dateTime = new Date(entry.Created).toISOString();
    find("time").textContent = dateTime.format(entry.Created);
    const kind = {person: tr("人物"), relationship: tr("关系"), event: tr("事件"), summary: tr("摘要"), self: tr("自身"), admin: tr("管理员"), fact: tr("事实"), rule: tr("规则")};
    const level = {0: tr("公开"), 1: tr("社交"), 2: tr("群聊"), 3: tr("联系人"), 4: tr("私密")};
    find("small").textContent = [
      entry.PersonName,
      kind[entry.Kind] || entry.Kind, ("L" + entry.Level + " " + (level[entry.Level] || "")).trim(),
      entry.Pinned && tr("长期保留"), !expired && entry.Expires > 0 && tr("有效期至 ") + dateTime.format(entry.Expires),
    ].filter(Boolean).join(" · ");
    find("p").textContent = entry.Content;
    for (const [name, value] of [
      [tr("编号"), entry.ID], [tr("上一版"), entry.Previous], [tr("关系方"), entry.Other],
      [tr("窗口"), entry.Window], [tr("来源"), entry.Source],
    ]) {
      if (!value) continue;
      const term = document.createElement("dt"), detail = document.createElement("dd");
      term.textContent = name;
      detail.textContent = value;
      find("dl").append(term, detail);
    }
    const shareable = entry.Level === 4 && entry.Window.startsWith("webui:") &&
      /^(我)?(喜欢|爱喝|不喜欢|偏好)[一-龥a-zA-Z ]{1,16}$/.test(entry.Content);
    if (bound && entry.IsOwner && !entry.Previous && !expired && !entry.Disputed && entry.Kind === "person" && (entry.Level === 1 || shareable)) {
      const button = node("button", shareable ? tr("授权社交使用") : tr("收回至私聊"));
      button.onclick = async () => {
        if (!confirm(shareable ? tr("允许在你参与的群聊中使用这条偏好？") : tr("将这条偏好收回至管理员私聊，并清理相关窗口的旧上下文？"))) return;
        const request = memoryRequest;
        try {
          await api("/api/memory/change", {method:"POST", headers:{"X-Wxagd-Action":"memory","Content-Type":"application/json"},
            body: JSON.stringify({action:shareable ? "share" : "restrict", id:entry.ID, confirm:entry.ID})});
          if (request === memoryRequest) loadMemory(memoryOffset, memoryQuery);
        } catch (err) { showToast(err.message,true); }
      };
      find(".actions").append(button);
    }
    if (bound && entry.IsOwner && [3, 4].includes(entry.Level) && !expired) {
      const button = document.createElement("button");
      button.textContent = tr("更正");
      button.onclick = () => editMemory("correct", entry);
      find(".actions").append(button);
    }
    const delBtn = document.createElement("button");
    delBtn.textContent = tr("遗忘");
    delBtn.className = "memory-forget";
    delBtn.onclick = () => editMemory("forget", entry);
    find(".actions").append(delBtn);
    return row;
  }

  async function loadMemoryGraph() {
    const request = ++memoryRequest;
    $("star-empty").hidden = false;
    $("star-empty").textContent = tr("正在点亮记忆星图…");
    const g = ensureStarGraph();
    if (g) g.setVisible(true);
    try {
      const { graph, pending, pairs, paired } = await api("/api/memory/graph", { method: "POST", body: "{}" });
      if (request !== memoryRequest) return;
      renderMemorySummary(graph, pending, pairs, paired, request);
      const count = (graph.nodes || []).length;
      $("star-empty").hidden = count > 0;
      if (!count) $("star-empty").textContent = tr("当前范围内暂无记忆星点，新增一条私密记忆试试吧。");
      if (g) {
        // Only topic hubs have system labels. Person and memory labels are user data.
        const topics = new Set(graph.nodes?.filter(n => n.kind === "topic").map(n => n.cluster));
        for (const n of graph.nodes || []) {
          if (n.kind === "topic") n.label = tr(n.label);
          if (topics.has(n.cluster)) n.cluster = tr(n.cluster);
        }
        for (const edge of graph.edges || []) edge.label = tr(edge.label);
        g.setData(graph, true);
        runStarSearch(false);
        if (g.selectedId) g.selectNode(g.selectedId, false);
        else $("star-inspector").hidden = true;
      }
    } catch (err) {
      if (request !== memoryRequest) return;
      $("star-empty").hidden = false;
      $("star-empty").textContent = err.message;
    }
  }

  async function loadMemory(offset, query = $("memory-query").value.trim()) {
    const request = ++memoryRequest;
    $("memory-status").className = "";
    $("memory-status").textContent = tr("正在读取记忆…");
    try {
      const {center, pending, pairs, paired} = await api("/api/memory", {method: "POST", body: JSON.stringify({query, offset})});
      if (request !== memoryRequest) return;
      renderMemorySummary({ bound: center.Bound, aliases: center.Aliases, pendingResets: center.PendingResets }, pending, pairs, paired, request);
      memoryOffset = offset;
      memoryQuery = query;
      const entries = center.Entries || [];
      $("memory-status").textContent = entries.length ? "" : query ? tr("没有匹配的记录，请尝试其他关键词。") : tr("当前范围内暂无记忆。");
      $("memory-list").replaceChildren(...entries.map(entry => memoryRow(entry, center.Bound)));
      $("memory-pager").hidden = !entries.length && !offset;
      $("memory-page").textContent = tr("第 ") + (offset / 30 + 1) + tr(" 页 · 本页 ") + entries.length + tr(" 条");
      $("memory-prev").disabled = offset === 0;
      $("memory-next").disabled = !center.More;
    } catch (err) {
      if (request !== memoryRequest) return;
      $("memory-status").className = "error";
      $("memory-status").textContent = err.message;
    }
  }
  $("memory-view-graph").onclick = () => setMemoryView("graph", true);
  $("memory-view-list").onclick = () => setMemoryView("list", true);
  $("star-inspector-close").onclick = () => ensureStarGraph()?.selectNode(null, false);
  $("star-zoom-in").onclick = () => ensureStarGraph()?.zoomBy(1.25);
  $("star-zoom-out").onclick = () => ensureStarGraph()?.zoomBy(0.8);
  $("star-fit").onclick = () => ensureStarGraph()?.fitToView(true);
  const stage = $("star-canvas").parentElement;
  const expand = $("star-fullscreen");
  function expandGraph(open) {
    stage.classList.toggle("expanded", open);
    expand.setAttribute("aria-pressed", String(open));
    expand.title = open ? tr("退出全屏 (Esc)") : tr("全屏星图");
    expand.setAttribute("aria-label", expand.title);
    expand.textContent = open ? "×" : "⛶";
  }
  expand.onclick = () => expandGraph(!stage.classList.contains("expanded"));
  document.addEventListener("keydown", e => {
    if (e.key === "Escape" && stage.classList.contains("expanded") && !document.querySelector("dialog[open]")) {
      expandGraph(false);
    }
  });
  $("star-relayout").onclick = () => ensureStarGraph()?.relayout();
  const runStarSearch = (focus) => {
    const g = ensureStarGraph();
    if (!g) return;
    const q = $("star-search").value.trim();
    const hits = g.setSearch(q, focus);
    const meta = $("star-search-meta");
    if (!q) {
      meta.hidden = true;
    } else {
      meta.hidden = false;
      meta.textContent = hits ? (english ? `Matching stars: ${hits}` : `命中 ${hits} 颗星点`) : tr("未找到匹配星点");
    }
  };
  $("star-search-form").onsubmit = (e) => { e.preventDefault(); runStarSearch(true); };
  $("star-search").oninput = () => runStarSearch(false);
  for (const pill of all("[data-star-filter]")) {
    pill.onclick = () => {
      for (const p of all("[data-star-filter]")) p.classList.toggle("active", p === pill);
      const g = ensureStarGraph();
      if (!g) return;
      g.setFilter(pill.dataset.starFilter);
      runStarSearch(false);
      g.fitToView(true);
    };
  }
  $("memory-form").onsubmit = event => { event.preventDefault(); loadMemory(0); };
  function pageMemory(step) {
    $("memory-query").value = memoryQuery;
    loadMemory(memoryOffset + step, memoryQuery);
    $("memory-form").scrollIntoView({block: "start"});
  }
  $("memory-prev").onclick = () => pageMemory(-30);
  $("memory-next").onclick = () => pageMemory(30);

  return {
    open(contact) {
      if (contact !== undefined) {
        $("memory-query").value = contact;
        memoryQuery = contact;
        memoryOffset = 0;
        memoryViewMode = "list";
      }
      setMemoryView(memoryViewMode);
    },
    clear: clearMemory,
    reset() {
      clearMemory();
      $("memory-form").reset();
      memoryQuery = "";
    },
  };
};
