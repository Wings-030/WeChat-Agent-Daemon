(() => {
  const $ = (id) => document.getElementById(id);

  let currentOverview = null;
  let currentConfig = null;
  let shadowTimer = null;
  let nativeQRTimer = null;
  let weixinocQRTimer = null;

  function showToast(msg, isError = false) {
    const el = $("toast");
    el.textContent = msg;
    el.className = "toast" + (isError ? " error" : "");
    clearTimeout(el._t);
    el._t = setTimeout(() => el.classList.add("hidden"), 3500);
  }

  async function api(path, options = {}) {
    const opts = {
      credentials: "same-origin",
      headers: { "Content-Type": "application/json", ...(options.headers || {}) },
      ...options,
    };
    const resp = await fetch(path, opts);
    if (resp.status === 401) {
      showLogin();
      throw new Error("未登录或会话已过期");
    }
    const text = await resp.text();
    let data = {};
    try {
      data = text ? JSON.parse(text) : {};
    } catch {
      data = { error: text };
    }
    if (!resp.ok) {
      throw new Error(data.error || `请求失败 (${resp.status})`);
    }
    return data;
  }

  function showLogin() {
    stopTimers();
    $("app-view").classList.add("hidden");
    $("login-view").classList.remove("hidden");
  }

  function showApp() {
    $("login-view").classList.add("hidden");
    $("app-view").classList.remove("hidden");
  }

  function stopTimers() {
    if (shadowTimer) clearInterval(shadowTimer);
    if (nativeQRTimer) clearInterval(nativeQRTimer);
    if (weixinocQRTimer) clearInterval(weixinocQRTimer);
    shadowTimer = nativeQRTimer = weixinocQRTimer = null;
  }

  function splitList(str) {
    return (str || "")
      .split(/[\n,，]+/)
      .map((s) => s.trim())
      .filter(Boolean);
  }

  function joinList(arr) {
    return Array.isArray(arr) ? arr.join(", ") : "";
  }

  function formatDuration(sec) {
    const h = Math.floor(sec / 3600);
    const m = Math.floor((sec % 3600) / 60);
    const s = sec % 60;
    if (h > 0) return `${h}h ${m}m`;
    if (m > 0) return `${m}m ${s}s`;
    return `${s}s`;
  }

  async function loadOverview() {
    const data = await api("/api/overview");
    currentOverview = data;

    $("stat-engine").textContent = data.engine || "agy";
    $("stat-sessions").textContent = String(data.activeSessions ?? 0);
    $("stat-memories").textContent = String(data.memoryCount ?? 0);
    $("stat-uptime").textContent = formatDuration(data.uptimeSeconds ?? 0);

    const statusBadge = $("badge-status");
    const pauseBtn = $("btn-toggle-pause");
    if (data.paused) {
      statusBadge.textContent = "已紧急暂停";
      statusBadge.className = "badge badge-danger";
      pauseBtn.textContent = "恢复自动发送";
    } else {
      statusBadge.textContent = "运行中";
      statusBadge.className = "badge badge-ok";
      pauseBtn.textContent = "紧急暂停";
    }

    $("badge-shadow").classList.toggle("hidden", !data.shadowEnabled);

    const byName = {};
    (data.channels || []).forEach((c) => { byName[c.channel] = c; });

    renderChannelCard("native", byName.native, data.nativeEnabled);
    renderChannelCard("weixinoc", byName.weixinoc, data.weixinocEnabled);

    $("btn-weixinoc-toggle").textContent = data.weixinocEnabled ? "停用 weixin_oc" : "启用 weixin_oc";
  }

  function renderChannelCard(name, st, enabled) {
    const badge = $(`${name}-status-badge`);
    const detail = $(`${name}-status-detail`);
    if (!enabled) {
      badge.textContent = "未启用";
      badge.className = "badge";
      detail.textContent = "当前处于停用状态。";
      return;
    }
    if (!st) {
      badge.textContent = "待连接";
      badge.className = "badge badge-warn";
      detail.textContent = "已配置启用，等待适配器状态上报。";
      return;
    }
    if (st.connected) {
      badge.textContent = "在线";
      badge.className = "badge badge-ok";
    } else if (st.authRequired) {
      badge.textContent = "需扫码登录";
      badge.className = "badge badge-warn";
    } else {
      badge.textContent = "断开";
      badge.className = "badge badge-danger";
    }
    detail.textContent = `账号: ${st.accountId || "-"} · ${st.detail || "-"}`;
  }

  async function loadShadow() {
    const chatID = $("shadow-filter-chat").value.trim();
    const q = new URLSearchParams({ limit: "50" });
    if (chatID) q.set("chat_id", chatID);
    const data = await api(`/api/shadow?${q.toString()}`);
    const list = $("shadow-list");
    const items = data.items || [];
    if (items.length === 0) {
      list.innerHTML = `<p class="muted">暂无 Shadow 拦截记录。</p>`;
      return;
    }
    list.innerHTML = "";
    for (const item of items) {
      const card = document.createElement("div");
      card.className = "shadow-item";

      let bubbles = [];
      try { bubbles = JSON.parse(item.bubblesJson || "[]"); } catch {}
      let tools = [];
      try { tools = JSON.parse(item.toolCallsJson || "[]"); } catch {}

      const meta = document.createElement("div");
      meta.className = "shadow-meta";
      meta.innerHTML = `
        <span class="badge">${escapeHtml(item.channel)}</span>
        <strong>${escapeHtml(item.chatId)}</strong>
        <span>触发: ${escapeHtml(item.triggerReason || "-")}</span>
        <span>耗时: ${item.latencyMs ?? 0}ms</span>
        ${item.skipped ? '<span class="badge badge-warn">[SKIP] 静默</span>' : ""}
        <span>${new Date(item.createdAt).toLocaleString()}</span>
      `;
      card.appendChild(meta);

      if (item.inputSummary) {
        const inp = document.createElement("div");
        inp.className = "muted";
        inp.textContent = `入站摘要：${item.inputSummary}`;
        card.appendChild(inp);
      }

      if (Array.isArray(bubbles) && bubbles.length > 0) {
        const stack = document.createElement("div");
        stack.className = "bubble-stack";
        for (const b of bubbles) {
          const el = document.createElement("div");
          el.className = "bubble";
          el.textContent = b;
          stack.appendChild(el);
        }
        card.appendChild(stack);
      } else if (item.draftReply) {
        const raw = document.createElement("div");
        raw.className = "bubble";
        raw.textContent = item.draftReply;
        card.appendChild(raw);
      }

      if (Array.isArray(tools) && tools.length > 0) {
        const tDiv = document.createElement("div");
        tDiv.className = "muted";
        tDiv.textContent = "工具调用：" + tools.map((t) => `${t.name}(${t.status || t.decision || "ok"})`).join(", ");
        card.appendChild(tDiv);
      }

      list.appendChild(card);
    }
  }

  async function loadChats() {
    try {
      const data = await api("/api/chats");
      const sel = $("proactive-chat-select");
      sel.innerHTML = `<option value="">-- 手动输入或从列表选择 --</option>`;
      for (const c of data.chats || []) {
        const opt = document.createElement("option");
        opt.value = `${c.channel}|${c.chatId}`;
        opt.textContent = `[${c.channel}] ${c.name || c.chatId} (${c.chatId})`;
        sel.appendChild(opt);
      }
    } catch {}
  }

  async function loadConfig() {
    const data = await api("/api/config");
    currentConfig = data;
    const c = data.config;

    $("cfg-persona-prompt").value = c.persona?.system_prompt || "";
    $("cfg-shadow-enabled").checked = Boolean(c.shadow?.enabled);
    $("cfg-shadow-chats").value = joinList(c.shadow?.chat_ids);
    $("cfg-admin-native").value = joinList(c.admins?.native_ids);
    $("cfg-admin-weixinoc").value = joinList(c.admins?.weixinoc_ids);

    $("cfg-dm-mode").value = c.access?.dm_mode || "whitelist";
    $("cfg-dm-whitelist").value = joinList(c.access?.dm_whitelist);
    $("cfg-group-mode").value = c.access?.group_mode || "mention_or_prefix";
    $("cfg-group-whitelist").value = joinList(c.access?.group_whitelist);
    $("cfg-wake-prefixes").value = joinList(c.access?.wake_prefixes);
    $("cfg-prob-enabled").checked = Boolean(c.access?.probability_reply?.enabled);
    $("cfg-prob-value").value = c.access?.probability_reply?.probability ?? 0.15;
    $("cfg-prob-cooldown").value = c.access?.probability_reply?.cooldown || "3m";
    $("cfg-prob-groups").value = joinList(c.access?.probability_reply?.allowed_groups);

    $("cfg-debounce").value = c.pipeline?.debounce_window || "3s";
    $("cfg-max-bubbles").value = c.pipeline?.max_bubbles ?? 4;
    $("cfg-long-threshold").value = c.pipeline?.long_text_threshold ?? 250;
    $("cfg-delay-base").value = c.pipeline?.delay_log_base ?? 2.0;
    $("cfg-delay-min").value = c.pipeline?.delay_min || "400ms";
    $("cfg-delay-max").value = c.pipeline?.delay_max || "3500ms";
    $("cfg-strip-md").checked = Boolean(c.pipeline?.strip_markdown);
    $("cfg-strip-period").checked = Boolean(c.pipeline?.strip_trailing_period);

    $("cfg-agy-model").value = c.runtime?.agy?.default_model || "";
    $("cfg-concurrency").value = c.runtime?.global_concurrency ?? 5;
    $("cfg-public-rpm").value = c.security?.public_rate_limit_per_min ?? 12;
    $("cfg-image-rph").value = c.security?.image_gen_rate_limit_per_hour ?? 6;

    $("cfg-stt-enabled").checked = Boolean(c.peripherals?.stt?.enabled);
    $("cfg-stt-key").value = "";
    $("cfg-stt-key").placeholder = data.secrets?.stt_api_key ? "已配置（留空保持不变）" : "未配置";

    $("cfg-emb-enabled").checked = Boolean(c.peripherals?.embedding?.enabled);
    $("cfg-emb-key").value = "";
    $("cfg-emb-key").placeholder = data.secrets?.embedding_api_key ? "已配置（留空保持不变）" : "未配置";
  }

  function escapeHtml(s) {
    return String(s || "")
      .replaceAll("&", "&amp;")
      .replaceAll("<", "&lt;")
      .replaceAll(">", "&gt;")
      .replaceAll('"', "&quot;");
  }

  // Event bindings
  $("login-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    $("login-error").classList.add("hidden");
    try {
      await api("/api/auth/login", {
        method: "POST",
        body: JSON.stringify({ token: $("login-token").value }),
      });
      $("login-token").value = "";
      showApp();
      await initDashboard();
      showToast("登录成功");
    } catch (err) {
      $("login-error").textContent = err.message;
      $("login-error").classList.remove("hidden");
    }
  });

  $("btn-logout").addEventListener("click", async () => {
    try { await api("/api/auth/logout", { method: "POST" }); } catch {}
    showLogin();
  });

  $("btn-toggle-pause").addEventListener("click", async () => {
    try {
      const nextPause = !(currentOverview && currentOverview.paused);
      await api(nextPause ? "/api/control/pause" : "/api/control/resume", { method: "POST" });
      await loadOverview();
      showToast(nextPause ? "已进入紧急暂停状态" : "已恢复自动外发");
    } catch (err) {
      showToast(err.message, true);
    }
  });

  document.querySelectorAll(".tab").forEach((btn) => {
    btn.addEventListener("click", async () => {
      document.querySelectorAll(".tab").forEach((b) => b.classList.remove("active"));
      document.querySelectorAll(".tab-panel").forEach((p) => p.classList.add("hidden"));
      btn.classList.add("active");
      const name = btn.dataset.tab;
      $(`tab-${name}`).classList.remove("hidden");
      if (name === "overview") await loadOverview();
      if (name === "shadow") await loadShadow();
      if (name === "proactive") await loadChats();
      if (name === "config") await loadConfig();
    });
  });

  $("btn-native-connect").addEventListener("click", async () => {
    try {
      await api("/api/channels/native/connect", { method: "POST" });
      showToast("已发送重连请求");
      await loadOverview();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  $("btn-native-qr").addEventListener("click", async () => {
    try {
      const res = await api("/api/channels/native/qr", { method: "POST" });
      const opId = res.operationId;
      $("native-qr-box").classList.remove("hidden");
      $("native-qr-state").textContent = `登录操作已创建 (${opId})，正在拉取二维码…`;
      if (nativeQRTimer) clearInterval(nativeQRTimer);
      const poll = async () => {
        try {
          const st = await api(`/api/channels/native/qr/${encodeURIComponent(opId)}`);
          $("native-qr-state").textContent = `当前状态：${st.status}`;
          if (st.qrPngBase64) {
            $("native-qr-img").src = `data:image/png;base64,${st.qrPngBase64}`;
          }
          if (st.status === "succeeded" || st.status === "failed") {
            clearInterval(nativeQRTimer);
            nativeQRTimer = null;
            await loadOverview();
          }
        } catch (e) {
          $("native-qr-state").textContent = e.message;
        }
      };
      await poll();
      nativeQRTimer = setInterval(poll, 3000);
    } catch (err) {
      showToast(err.message, true);
    }
  });

  $("btn-weixinoc-toggle").addEventListener("click", async () => {
    try {
      const target = !(currentOverview && currentOverview.weixinocEnabled);
      await api("/api/channels/weixinoc/toggle", {
        method: "POST",
        body: JSON.stringify({ enabled: target }),
      });
      await loadOverview();
      showToast(target ? "weixin_oc 已启用" : "weixin_oc 已停用");
    } catch (err) {
      showToast(err.message, true);
    }
  });

  $("btn-weixinoc-qr").addEventListener("click", async () => {
    try {
      const res = await api("/api/channels/weixinoc/qr", { method: "POST" });
      $("weixinoc-qr-box").classList.remove("hidden");
      $("weixinoc-qr-url").textContent = res.qrCodeUrl || res.operationId || "-";
      $("weixinoc-qr-state").textContent = "等待扫码确认…";
      if (weixinocQRTimer) clearInterval(weixinocQRTimer);
      const qrCode = res.operationId;
      if (qrCode) {
        weixinocQRTimer = setInterval(async () => {
          try {
            const st = await api(`/api/channels/weixinoc/qr/${encodeURIComponent(qrCode)}`);
            $("weixinoc-qr-state").textContent = `扫码状态：${st.status}`;
            if (st.status === "confirmed" || st.status === "expired" || st.status === "cancel") {
              clearInterval(weixinocQRTimer);
              weixinocQRTimer = null;
              await loadOverview();
            }
          } catch {}
        }, 3000);
      }
    } catch (err) {
      showToast(err.message, true);
    }
  });

  $("btn-shadow-refresh").addEventListener("click", () => loadShadow().catch((e) => showToast(e.message, true)));
  $("shadow-filter-chat").addEventListener("change", () => loadShadow().catch(() => {}));

  $("proactive-chat-select").addEventListener("change", (e) => {
    if (!e.target.value) return;
    const [ch, cid] = e.target.value.split("|");
    $("proactive-channel").value = ch;
    $("proactive-chat-id").value = cid;
  });

  document.querySelectorAll(".chip").forEach((chip) => {
    chip.addEventListener("click", () => {
      $("proactive-prompt").value = chip.dataset.preset;
    });
  });

  $("proactive-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const btn = $("btn-proactive-send");
    btn.disabled = true;
    btn.textContent = "生成中…";
    try {
      const res = await api("/api/proactive/send", {
        method: "POST",
        body: JSON.stringify({
          channel: $("proactive-channel").value,
          chatId: $("proactive-chat-id").value.trim(),
          prompt: $("proactive-prompt").value.trim(),
          bypassShadow: $("proactive-bypass-shadow").checked,
        }),
      });
      const box = $("proactive-result");
      box.classList.remove("hidden");
      box.textContent = [
        `状态：${res.shadowIntercepted ? "已被 试运行模式拦截（未真实发送）" : res.skipped ? "[SKIP] 模型决定不发送" : "已发送"}`,
        `耗时：${res.latencyMs}ms · 会话：${res.sessionId}`,
        `拆条结果：\n${(res.bubbles || []).map((b, i) => `${i + 1}. ${b}`).join("\n") || "(无)"}`,
      ].join("\n\n");
      showToast("主动发言执行完成");
    } catch (err) {
      showToast(err.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = "立即触发";
    }
  });

  $("config-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    if (!currentConfig) return;
    const next = structuredClone(currentConfig.config);

    next.persona.system_prompt = $("cfg-persona-prompt").value;
    next.shadow.enabled = $("cfg-shadow-enabled").checked;
    next.shadow.chat_ids = splitList($("cfg-shadow-chats").value);
    next.admins.native_ids = splitList($("cfg-admin-native").value);
    next.admins.weixinoc_ids = splitList($("cfg-admin-weixinoc").value);

    next.access.dm_mode = $("cfg-dm-mode").value;
    next.access.dm_whitelist = splitList($("cfg-dm-whitelist").value);
    next.access.group_mode = $("cfg-group-mode").value;
    next.access.group_whitelist = splitList($("cfg-group-whitelist").value);
    next.access.wake_prefixes = splitList($("cfg-wake-prefixes").value);
    next.access.probability_reply.enabled = $("cfg-prob-enabled").checked;
    next.access.probability_reply.probability = parseFloat($("cfg-prob-value").value || "0");
    next.access.probability_reply.cooldown = $("cfg-prob-cooldown").value.trim();
    next.access.probability_reply.allowed_groups = splitList($("cfg-prob-groups").value);

    next.pipeline.debounce_window = $("cfg-debounce").value.trim();
    next.pipeline.max_bubbles = parseInt($("cfg-max-bubbles").value || "4", 10);
    next.pipeline.long_text_threshold = parseInt($("cfg-long-threshold").value || "250", 10);
    next.pipeline.delay_log_base = parseFloat($("cfg-delay-base").value || "2");
    next.pipeline.delay_min = $("cfg-delay-min").value.trim();
    next.pipeline.delay_max = $("cfg-delay-max").value.trim();
    next.pipeline.strip_markdown = $("cfg-strip-md").checked;
    next.pipeline.strip_trailing_period = $("cfg-strip-period").checked;

    next.runtime.agy.default_model = $("cfg-agy-model").value.trim();
    next.runtime.global_concurrency = parseInt($("cfg-concurrency").value || "5", 10);
    next.security.public_rate_limit_per_min = parseInt($("cfg-public-rpm").value || "12", 10);
    next.security.image_gen_rate_limit_per_hour = parseInt($("cfg-image-rph").value || "6", 10);

    next.peripherals.stt.enabled = $("cfg-stt-enabled").checked;
    next.peripherals.stt.api_key = $("cfg-stt-key").value;
    next.peripherals.embedding.enabled = $("cfg-emb-enabled").checked;
    next.peripherals.embedding.api_key = $("cfg-emb-key").value;

    try {
      await api("/api/config", {
        method: "PUT",
        body: JSON.stringify({ config: next }),
      });
      await loadConfig();
      await loadOverview();
      showToast("配置校验通过并已热生效");
    } catch (err) {
      showToast(err.message, true);
    }
  });

  async function initDashboard() {
    await Promise.all([loadOverview(), loadShadow(), loadConfig(), loadChats()]);
    if (shadowTimer) clearInterval(shadowTimer);
    shadowTimer = setInterval(() => {
      if ($("shadow-auto-refresh").checked && !$("tab-shadow").classList.contains("hidden")) {
        loadShadow().catch(() => {});
      }
    }, 5000);
  }

  // Boot: check existing session cookie
  api("/api/auth/me")
    .then(async () => {
      showApp();
      await initDashboard();
    })
    .catch(() => showLogin());
})();
