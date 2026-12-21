(() => {
  const {tr, language, english} = window.wxLocale;
  const $ = (id) => document.getElementById(id);
  const all = (selector) => [...document.querySelectorAll(selector)];
  const theme = $("theme");
  const system = matchMedia("(prefers-color-scheme: dark)");
  function applyTheme() {
    document.documentElement.dataset.theme = theme.value === "system"
      ? (system.matches ? "dark" : "light") : theme.value;
  }
  try { theme.value = localStorage.getItem("wxagd.theme") || "system"; } catch {}
  theme.onchange = () => {
    applyTheme();
    try { localStorage.setItem("wxagd.theme", theme.value); } catch {}
  };
  system.addEventListener("change", applyTheme);
  applyTheme();

  let currentOverview;
  let overviewRequest = 0;
  let session = 0;
  let polling;
  let qrRequest = 0;
  let uptimeStart;
  let lastRefresh = 0;
  let liveModels = [];
  let cachedChats = [];

  function modelLabel(id) {
    const model = liveModels.find(m => (m.ID || m.id) === id);
    return model?.Name || model?.name || id;
  }

  function buildModelFamilies(selectedID) {
    const families = new Map();
    for (const item of liveModels) {
      const id = item.ID || item.id;
      if (!id) continue;
      const name = item.Name || item.name || id;
      // Keep unstructured names intact. Only group variants labelled by the CLI.
      const parts = name.match(/^(.+?)\s+\(([^()]+)\)$/);
      const familyName = parts ? parts[1] : name;
      const key = parts ? "family:" + familyName : "id:" + id;
      if (!families.has(key)) families.set(key, {base:key, name:familyName, variants:[]});
      families.get(key).variants.push({id, effort:parts?.[2] || ""});
    }
    const result = [...families.values()];
    if (selectedID && !result.some(f => f.variants.some(v => v.id === selectedID))) {
      result.push({base:"missing", name:selectedID+tr("（当前配置，未验证）"),
        variants:[{id:selectedID, effort:"", unavailable:true}]});
    }
    return result;
  }

  function syncModelPicker(wrap, selectedID, onChange, disabled = false) {
    if (!wrap) return;
    const famSel = wrap.querySelector(".model-family");
    const effSel = wrap.querySelector(".model-effort");
    const families = buildModelFamilies(selectedID);
    const target = selectedID || families[0]?.variants[0]?.id || "";

    let currentFam = families.find(f => f.variants.some(v => v.id === target))
      || families[0];

    if (!currentFam) {
      famSel.replaceChildren(new Option(tr("暂无模型"),""));
      effSel.replaceChildren();
      famSel.disabled = effSel.disabled = true;
      return;
    }
    famSel.replaceChildren(...families.map(f => Object.assign(new Option(f.name, f.base),{disabled:f.variants.every(v=>v.unavailable)})));
    famSel.value = currentFam.base;

    const fillEfforts = (fam, preferredEffort, initial=false) => {
      const hasEfforts = fam.variants.length > 1 || Boolean(fam.variants[0]?.effort);
      effSel.hidden = !hasEfforts;
      effSel.replaceChildren(...fam.variants.map(v => Object.assign(new Option(v.effort || v.id, v.id),{disabled:!!v.unavailable})));
      const match = fam.variants.find(v => v.id === target && initial)
        || fam.variants.find(v => !v.unavailable && v.effort === preferredEffort)
        || fam.variants.find(v => !v.unavailable)
        || fam.variants[0];
      effSel.value = match ? match.id : "";
      return effSel.value;
    };

    fillEfforts(currentFam, "", true);
    famSel.disabled = effSel.disabled = disabled;

    famSel.onchange = () => {
      const prevEffort = effSel.selectedOptions[0]?.text;
      const nextFam = families.find(f => f.base === famSel.value) || families[0];
      const nextID = fillEfforts(nextFam, prevEffort);
      onChange?.(nextID);
    };
    effSel.onchange = () => onChange?.(effSel.value);
  }

  function modelPicker(selectedID, onChange, disabled = false) {
    const wrap = document.createElement("div");
    wrap.className = "model-picker";
    const family = document.createElement("select");
    family.className = "model-family";
    family.setAttribute("aria-label", tr("识图模型"));
    const effort = document.createElement("select");
    effort.className = "model-effort";
    effort.setAttribute("aria-label", tr("推理档位"));
    wrap.append(family, effort);
    syncModelPicker(wrap, selectedID, onChange, disabled);
    if (!selectedID && !family.disabled) {
      family.prepend(Object.assign(new Option(tr("请选择模型"),""),{disabled:true}));
      family.value="";
      effort.replaceChildren();
      effort.hidden=true;
    }
    return wrap;
  }

  function chatNameByID(id) {
    const found = cachedChats.find(c => c.channel === "native" && c.chatId === id);
    return found ? chatLabel(found) : id;
  }

  function chatLabel(c) {
    const name = c.name || c.chatId;
    const duplicate = cachedChats.some(x => x !== c && (x.name || x.chatId) === name);
    return name + (duplicate ? " · " + c.chatId : "") + (c.channel === "weixinoc" ? " · OC" : "");
  }

  function searchable(sel) {
    if (!sel.filterInput) {
      const q = node("input");
      q.type = "search";
      q.placeholder = tr("搜索昵称、备注或群聊");
      q.setAttribute("aria-label", q.placeholder);
      q.oninput = () => {
        const term = q.value.trim().toLowerCase();
        for (const o of sel.options) o.hidden = !!o.value && ![o.text,o.value].join(" ").toLowerCase().includes(term);
      };
      sel.before(q);
      sel.filterInput = q;
    }
    sel.filterInput.oninput();
  }

  function fillChats(sel, candidates, selected = "", nativeOnly = false) {
    sel.replaceChildren(new Option(nativeOnly ? tr("选择聊天…") : tr("手动输入"), ""));
    for (const c of candidates) {
      if (c.channel === "weixinoc" && c.chatId !== owner) continue;
      sel.add(new Option(chatLabel(c), nativeOnly ? c.chatId : c.channel + "|" + c.chatId));
    }
    sel.value = selected;
    searchable(sel);
  }

  function pickNative(input, groupsOnly = false) {
    const wrap = node("div"), sel = node("select"), manual = node("details");
    sel.setAttribute("aria-label", tr("选择微信聊天"));
    manual.append(node("summary",tr("手动填写 ID")));
    input.replaceWith(wrap);
    manual.append(input);
    wrap.append(sel, manual);
    const refresh = () => {
      if (!wrap.isConnected) return;
      fillChats(sel, cachedChats.filter(c => c.channel === "native" && (!groupsOnly || c.chatId.endsWith("@chatroom"))), input.value, true);
      manual.open = !!input.value && !sel.value;
    };
    sel.onchange = () => {
      input.value = sel.value;
      input.dispatchEvent(new Event("input"));
    };
    input.addEventListener("input", () => sel.value = input.value);
    refresh();
    if (!cachedChats.length) ensureChatCache().then(refresh);
    return sel;
  }

  function syncModelControls() {
    const field = $("cfg-agy-model");
    if (!field) return;
    syncModelPicker(
      $("default-model-picker"),
      field.value,
      nextID => {
        field.value = nextID;
        field.dispatchEvent(new Event("input"));
      },
      field.disabled
    );
    const hint = field.closest(".row")?.querySelector(".hint");
    if (hint && !field.validationMessage) {
      hint.textContent = liveModels.some(m => (m.ID || m.id) === field.value)
        ? tr("使用 agy 返回的模型与推理档位。")
        : tr("当前配置未在可用清单中确认，保留原值。请刷新后再选择。");
      hint.hidden = false;
    }
  }

  function syncChatPickerFor(field) {
    const sel = field.closest(".row")?.querySelector(".chat-quick-select");
    if (!sel) return;
    const mode = field.dataset.chatPicker;
    const existing = new Set(listItems(field));
    const candidates = cachedChats.filter(c => {
      if (c.channel !== "native") return false;
      const isGroup = c.chatId.endsWith("@chatroom");
      if (mode === "native-dm") return !isGroup;
      if (mode === "native-group") return isGroup;
      return true;
    });
    sel.replaceChildren(new Option(
      candidates.length ? tr("从已有会话快速添加…") : tr("暂无已同步会话（可手动输入）"),
      ""
    ));
    for (const c of candidates) {
      const label = chatLabel(c) + (existing.has(c.chatId) ? tr(" · 已添加") : "");
      const opt = new Option(label, c.chatId);
      if (existing.has(c.chatId)) opt.disabled = true;
      sel.append(opt);
    }
    sel.value = "";
    sel.disabled = field.disabled || !candidates.length;
    searchable(sel);
  }

  function syncChatPickers() {
    for (const field of all("[data-chat-picker]")) {
      syncChatPickerFor(field);
      showItems(field);
    }
  }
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
    const caller = session;
    const resp = await fetch(path, opts);
    if (caller !== session) throw new Error(tr("会话已切换"));
    if (resp.status === 401) {
      showLogin();
      throw new Error(path.endsWith("/login") ? tr("账号或密码错误") : tr("会话已过期"));
    }
    const text = await resp.text();
    if (caller !== session) throw new Error(tr("会话已切换"));
    let data = {};
    try {
      data = text ? JSON.parse(text) : {};
    } catch {
      data = { error: text };
    }
    if (!resp.ok) {
      const raw = String(data.error || "").trim();
      const message = raw.replace(/^[^:]+(?=: |$)/, tr);
      throw Object.assign(new Error(message || (english ? `Request failed (${resp.status})` : `请求失败 (${resp.status})`)), { status: resp.status });
    }
    return data;
  }

  function actionLabel(key) {
    return ({"native.forward":tr("转发消息"),forward:tr("转发消息"),sticker_sync:tr("同步收藏表情"),sticker_add:tr("收藏表情"),sticker_download:tr("下载表情"),update_contact:tr("修改联系人"),refresh_contact:tr("同步联系人"),apply:tr("发送好友申请"),accept:tr("通过好友申请"),inspect_graph:tr("查看记忆关联"),inspect:tr("查看记忆"),save:tr("保存记忆"),incoming:tr("收到消息"),reply_check:tr("自动回复"),text:tr("文字消息"),image:tr("图片"),voice:tr("语音"),schedule_create:tr("创建任务"),schedule_delete:tr("删除任务"),wechat_send_text:tr("发送文字")})[key] || tr("其他操作");
  }
  function stateLabel(key) {
    return ({incoming:tr("收到"),outgoing:tr("发出"),allowed:tr("已允许"),denied:tr("已拦截"),failed:tr("失败"),partial:tr("部分完成"),unknown:tr("结果待确认，请先查看微信"),queued:tr("等待处理"),running:tr("正在处理"),succeeded:tr("执行成功"),available:tr("可用"),accepted:tr("渠道已受理"),request_received:tr("等待你通过"),request_sent:tr("等待对方通过")})[key] || key;
  }
  function seconds(v) {
    const units = {h:3600,m:60,s:1,ms:.001,us:1e-6,"µs":1e-6,"μs":1e-6,ns:1e-9};
    return Array.from(String(v).matchAll(/([\d.]+)([a-zµμ]+)/g)).reduce((n,[,value,unit]) => n+Number(value)*units[unit],0);
  }

  const nativePanel = window.nativePanel({
    post: adminPost, node, stateLabel, actionLabel, pickNative, chatNameByID, toast: showToast, modelPicker, modelLabel,
    replySettings() { openTab("config"); selectGroup(2); },
    history(id) {
      $("activity-view").value = "messages";
      openTab("activity", id);
    },
    memory(id) {
      $("memory-query").value = id;
      setMemoryView("list", false);
      openTab("memory");
      loadMemory(0, id);
    }
  });
  function showLogin() {
    nativePanel.clear();
    $("health-alert").hidden = true;
    clearOps();
    session++;
    clearTasks();
    clearActivity();
    setMenu(false);
    clearMemory();
    $("memory-form").reset();
    memoryQuery = "";
    overviewRequest++;
    currentOverview = null;
    $("usage-breakdown").replaceChildren();
    $("native-account").replaceChildren();
    $("native-login-state").textContent="";
    uptimeStart = null;
    liveModels = [];
    ticket = "";
    clearDraft();
    cachedChats = [];
    $("qr").close();
    for (const tags of all(".tags")) tags.replaceChildren();
    $("app-view").classList.add("hidden");
    $("login-view").classList.remove("hidden");
    $("badge-status").textContent = tr("连接中");
    $("badge-status").className = "badge";
    owner = "";
    $("config-form").reset();
    $("proactive-chat-select").replaceChildren(new Option(tr("手动输入"), ""));
    $("proactive-result").textContent = "";
    $("btn-weixinoc-toggle").disabled = $("btn-toggle-pause").disabled = true;
    $("proactive-form").reset();
    $("proactive-result").classList.add("hidden");
    baseline.clear();
    $("account-dialog").close();
    $("account-form").reset();
    $("password-notice").hidden=true;
    $("login-password").value="";
    $("login-password").focus();
  }

  async function showApp() {
    $("login-view").classList.add("hidden");
    $("app-view").classList.remove("hidden");
    $("search").value = "";
    selectGroup(0);
    openTab("overview");
    updateRecipient();
    await readConfig();
  }

  function tick() {
    updateQuotaCountdown();
    if (uptimeStart == null) return;
    const seconds = Math.floor((performance.now() - uptimeStart) / 1000);
    $("stat-uptime").textContent = [Math.floor(seconds / 3600), Math.floor(seconds / 60) % 60, seconds % 60]
      .map(n => String(n).padStart(2, "0")).join(":");
  }
  setInterval(tick, 1000);

  $("refresh-models").onclick = async () => {
    const button=$("refresh-models");
    button.disabled=true;
    try {
      const models=await adminPost("models",{});
      if (!models?.length) throw Error(tr("暂无模型，已保留原清单"));
      liveModels=models;
      syncModelControls();
      showToast(tr("已刷新可用模型"));
    } catch (err) { showToast(err.message,true); }
    finally { button.disabled=false; }
  };
  let quotaBusy = false;
  function updateQuotaCountdown() {
    for (const el of all("#quota-holds [data-until]")) {
      const seconds = Math.ceil((Number(el.dataset.until) - Date.now()) / 1000);
      const days = Math.floor(seconds / 86400);
      const clock = [Math.floor(seconds / 3600) % 24, Math.floor(seconds / 60) % 60, seconds % 60]
        .map(n => String(n).padStart(2, "0")).join(":");
      el.textContent = seconds > 0 ? tr("剩余 ") + (days ? days + tr(" 天 ") : "") + clock : tr("等待状态更新");
    }
  }
  async function quotaAction(action, hold) {
    if (quotaBusy) return;
    quotaBusy = true;
    const refresh = $("refresh-quota");
    refresh.disabled = true;
    if (!hold) refresh.textContent = tr("查询中…");
    try {
      await adminPost("quota", {action, group:hold?.Group, model:hold?.Model});
      showToast(hold ? tr("已解除本次熔断，自动保护仍开启") : tr("已刷新额度"));
    } catch (err) { showToast(err.message, true); }
    finally {
      quotaBusy = false;
      refresh.disabled = false;
      refresh.textContent = tr("立即刷新额度");
      await loadOverview();
    }
  }
  $("refresh-quota").onclick = () => quotaAction("refresh");

  function renderQuotaHolds(m) {
    const panel = $("quota-holds");
    const rows = (m.Holds || []).map(h => {
      const scope = h.Group || h.Model || tr("CLI 默认模型");
      const windows = (h.Windows || []).map(w => ({"5h":tr("5 小时额度"),weekly:tr("周额度")}[w] || w));
      const reason = windows.length ? windows.join(tr("、")) + tr("已用完") : h.Reason === "rate_limit" ? tr("临时限流") : tr("额度不足");
      const row = node("article", "", "quota-hold");
      row.append(node("strong", scope + tr(" · 已熔断 · ") + reason));
      const target = h.CheckAt || h.Until;
      if (target) {
        const label = !h.CheckAt ? tr("退避至") : h.Until === target ? tr("预计恢复") : tr("下次复查");
        const countdown = node("p");
        countdown.dataset.until = target;
        row.append(node("p", label + " " + new Date(target).toLocaleString(language)), countdown);
      }
      const release = node("button", tr("解除本次熔断"));
      release.type = "button";
      release.title = tr("立即允许调用，若上游再次拒绝将重新熔断");
      release.onclick = () => quotaAction("release", h);
      row.append(release);
      return row;
    });
    for (const group of m.Released || []) rows.push(node("p", group + tr(" · 已解除本次熔断，允许尝试调用"), "hint"));
    panel.replaceChildren(...rows);
    panel.hidden = !rows.length;
    const actions = $("quota-actions");
    actions.hidden = !rows.length;
    const container = rows.length ? actions : $("quota-header");
    if ($("refresh-quota").parentElement !== container) container.append($("refresh-quota"));
    updateQuotaCountdown();
  }

  function renderQuota(m) {
    const stamp = $("quota-time");
    liveModels = (m.ModelOptions && m.ModelOptions.length)
      ? m.ModelOptions
      : (m.Models || []).map(id => ({ ID: id, Name: "" }));
    syncModelControls();
    stamp.textContent = m.Sampled ? (m.Stale ? tr("上次数据 · ") : tr("采样于 ")) + new Date(m.Sampled).toLocaleString(language) : tr("等待采样或查询不可用");
    stamp.classList.toggle("error", Boolean(m.Stale && m.Sampled));
    $("agy-calls").textContent = (m.Calls || 0) + " / " + (m.Failures || 0);
    $("agy-active").textContent = (m.Active || 0) + " / " + (m.Calls ? (m.ElapsedMS / m.Calls / 1000).toFixed(1) + " s" : "—");
    $("agy-tokens").textContent = m.Tokens ? m.Tokens.toLocaleString() : "—";
    const labels = {dm:tr("私聊"), group:tr("群聊"), proactive:tr("主动发言"), draft:tr("草稿"), scheduled:tr("定时任务"), learning:tr("记忆学习"), sticker:tr("表情分析")};
    const rows = (m.Usage || []).map(row => {
      const panel = node("article", "", "binding");
      panel.append(node("strong", (labels[row.Purpose] || row.Purpose) + " · " + (row.Model || tr("CLI 默认模型"))));
      const tokens = row.Reported ? (english ? `Input ${row.Input} · Output ${row.Output} · Total ${row.Total}` : `输入 ${row.Input} · 输出 ${row.Output} · 总计 ${row.Total}`) : tr("暂无用量报告");
      const cached = row.CacheReports ? (english ? ` · Cached ${row.Cached} (${row.CacheReports} reports)` : ` · 缓存读取 ${row.Cached}（${row.CacheReports} 次报告）`) : "";
      panel.append(node("p", tokens + cached));
      panel.append(node("p", (english ? `Calls ${row.Calls} · Failures ${row.Failures} · Reused sessions ${row.Reused} · Average ${(row.ElapsedMS / row.Calls / 1000).toFixed(1)} s · Usage reports ${row.Reported}` : `调用 ${row.Calls} · 失败 ${row.Failures} · 会话复用 ${row.Reused} · 平均 ${(row.ElapsedMS / row.Calls / 1000).toFixed(1)} s · 有用量报告 ${row.Reported} 次`), "hint"));
      return panel;
    });
    $("usage-breakdown").replaceChildren(...(rows.length ? rows : [node("p",tr("暂无调用记录"),"hint")]));
    const groups = new Map();
    for (const b of m.Buckets || []) {
      if (!groups.has(b.Group)) {
        const row = document.createElement("article");
        row.className = "channel quota-row";
        const title = document.createElement("h3");
        title.textContent = b.Group;
        if (m.Buckets.some(q => q.Group === b.Group && q.Remaining === 0)) {
          title.append(node("span", tr(" · 额度已用完"), "error"));
        }
        row.append(title);
        groups.set(b.Group, row);
      }
      const cell = document.createElement("div");
      const name = document.createElement("span");
      name.textContent = ({weekly:tr("每周"), "5h":tr("5 小时")}[b.Window] || b.Window) + tr("剩余");
      const pct = document.createElement("b");
      pct.textContent = (b.Remaining * 100).toFixed(1) + "%";
      const bar = document.createElement("progress");
      bar.value = b.Remaining;
      bar.setAttribute("aria-label", b.Group + " " + name.textContent);
      const reset = document.createElement("p");
      reset.textContent = b.Reset ? new Date(b.Reset).toLocaleString(language) + tr(" 重置") : tr("未提供重置时间");
      cell.classList.toggle("low", b.Remaining <= 0.15);
      cell.append(name, pct, bar, reset);
      groups.get(b.Group).append(cell);
    }
    renderQuotaHolds(m);
    $("quota-groups").replaceChildren(...groups.values());
  }

  $("edit-scope").onclick = () => { openTab("config"); selectGroup(2); };
  async function loadOverview() {
    const request = ++overviewRequest;
    try {
      const data = await api("/api/overview");
      if (request !== overviewRequest) return;
      currentOverview = data;
      $("demo-mode").hidden = !data.preview;
      const m=data.monitor||{};
      $("ai-health").textContent=!m.Sampled||m.Stale?tr("暂时无法确认最新额度"):(m.Buckets||[]).filter(b=>b.Window==="5h").map(b=>b.Group+" · "+Math.round(b.Remaining*100)+"%").join("　") || tr("已获取用量 · 展开查看详情");
      if (m.QuotaDisabled) {
        $("ai-health").textContent = tr("自动额度熔断已关闭 · ") + $("ai-health").textContent;
      } else if (m.DefaultBlocked) {
        $("ai-health").textContent = tr("默认模型已暂停调用，确认额度恢复后自动继续");
      }
      $("health-alert").textContent = (data.alerts || []).map(tr).join(" · ");
      $("health-alert").hidden = !data.alerts?.length;
      renderQuota(data.monitor || {});
      lastRefresh = Date.now();
      uptimeStart = performance.now() - data.uptimeSeconds * 1000;
      tick();
      $("version").textContent = data.version || "dev";
      $("stat-engine").textContent = data.engine === "agy" ? "Antigravity" : data.engine;
      $("stat-sessions").textContent = data.activeSessions.toLocaleString();
      $("stat-memories").textContent = data.memoryCount.toLocaleString();
      $("badge-status").textContent = data.paused ? tr("自动回复已暂停") : tr("自动回复已开启");
      $("badge-status").className = data.paused ? "badge badge-danger" : "badge badge-ok";
      $("btn-toggle-pause").textContent = data.paused ? tr("恢复自动回复") : tr("紧急暂停");
      $("btn-toggle-pause").disabled = false;
      const states = data.channels || [];
      renderChannelCard("native", states.find(c => c.channel === "native"), data.nativeEnabled);
      renderChannelCard("weixinoc", states.find(c => c.channel === "weixinoc"), data.weixinocEnabled);
      $("connected").textContent = states.filter(c => c.connected).length + tr(" / 2 在线");
      $("updated").textContent = tr("更新于 ") + new Date().toLocaleTimeString(language);
      $("btn-native-connect").hidden = !data.nativeEnabled;
      $("btn-native-connect").disabled = !data.nativeEnabled || data.preview;
      refreshNativeLogin(data, request);
      $("btn-weixinoc-toggle").disabled = false;
      $("btn-weixinoc-toggle").textContent = data.weixinocEnabled ? tr("停用渠道") : tr("启用渠道");
    } catch (err) {
      if (request !== overviewRequest) return;
      uptimeStart = null;
      $("badge-status").className = "badge badge-warn";
      $("badge-status").textContent = tr("状态未知");
      $("updated").textContent = tr("状态刷新失败");
      $("health-alert").textContent = tr("无法连接守护进程，请检查网络和服务状态");
      $("health-alert").hidden = false;
      showToast(err.message, true);
    }
  }

  setInterval(() => {
    if (!document.hidden && !$("app-view").classList.contains("hidden") && Date.now() - lastRefresh >= 15000) {
      lastRefresh = Date.now();
      loadOverview();
    }
  }, 5000);

  async function refreshNativeLogin(data, request) {
    const pick = $("native-account"), info = $("native-login-state");
    const toggle = $("btn-native-toggle"), scan = $("btn-native-qr");
    toggle.textContent = data.nativeEnabled ? tr("停用渠道") : tr("启用渠道");
    const bound = data.channels?.find(c => c.channel === "native")?.accountId;
    toggle.dataset.account = bound || "";
    toggle.disabled = data.preview || !data.nativeEnabled || !bound;
    scan.disabled = true;
    if (data.preview) { info.textContent = tr("演示模式不连接 Agent WeChat"); return; }
    try {
      const {items, selected, bound: saved} = await api("/api/channels/native/account");
      if (request !== overviewRequest) return;
      const previous = pick.value;
      pick.replaceChildren(new Option(tr("选择微信账号"), ""), ...items.map(a =>
        new Option(a.id + (a.authenticated ? tr(" · 已登录") : tr(" · 未登录")), a.id)));
      pick.hidden = data.nativeEnabled || (items.length <= 1 && !saved) || (items.length === 1 && !!selected);
      pick.value = !data.nativeEnabled && items.some(a => a.id === previous) ? previous : selected;
      pick.onchange = () => {
        const account = items.find(a => a.id === pick.value);
        const create = !items.length && !saved;
        info.textContent = account ? account.id + (account.authenticated ? tr(" · 已登录") :
          account.connection === "reconnecting" ? tr(" · 正在重连") : tr(" · 未登录")) :
          create ? tr("尚未创建 Agent WeChat 账号") : tr("请选择要使用的 Agent WeChat 账号");
        toggle.dataset.account = data.nativeEnabled ? saved : pick.value;
        toggle.disabled = !toggle.dataset.account;
        scan.hidden = !!account?.authenticated;
        scan.disabled = !create && !account;
        scan.textContent = create ? tr("创建账号并扫码") : tr("扫码登录");
        scan.dataset.create = create ? "1" : "0";
      };
      pick.onchange();
    } catch (err) {
      if (request !== overviewRequest) return;
      pick.hidden = true;
      info.textContent = err.message;
    }
  }

  function renderChannelCard(name, st, enabled) {
    const badge = $(`${name}-status-badge`);
    const detail = $(`${name}-status-detail`);
    if (!enabled) {
      badge.textContent = tr("未启用");
      badge.className = "badge";
      detail.textContent = tr("渠道已关闭");
      return;
    }
    if (!st) {
      badge.textContent = tr("待连接");
      badge.className = "badge badge-warn";
      detail.textContent = tr("已配置启用，等待适配器状态上报。");
      return;
    }
    if (st.connected) {
      badge.textContent = tr("在线");
      badge.className = "badge badge-ok";
    } else if (st.authRequired) {
      badge.textContent = tr("需扫码登录");
      badge.className = "badge badge-warn";
    } else {
      badge.textContent = tr("断开");
      badge.className = "badge badge-danger";
    }
    detail.textContent = (english ? `Account: ${st.accountId || "-"} · ${tr(st.detail) || "-"}` : `账号: ${st.accountId || "-"} · ${st.detail || "-"}`);
  }

  async function loadChats() {
    try {
      const data = await api("/api/chats");
      cachedChats = data.chats || [];
      const sel = $("proactive-chat-select");
      fillChats(sel, cachedChats, sel.value);
      syncChatPickers();
    } catch (err) { showToast(err.message, true); }
  }

  let memoryRequest = 0, memoryOffset = 0, memoryQuery = "";
  let memoryViewMode = "graph";
  let memoryBound = false;
  let starGraph = null;
  const memoryDate = new Intl.DateTimeFormat(language, {
    year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hour12: false,
  });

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
      if (n.created) metaParts.push(memoryDate.format(n.created));
      if (n.reads > 0) metaParts.push((english ? `Recalls: ${n.reads}` : `已召回 ${n.reads} 次`));
      if (n.pinned) metaParts.push(tr("✦ 长期保留"));
      if (n.superseded || expired) metaParts.push(tr("历史版本"));
      else if (n.expires > 0) metaParts.push(tr("有效期至 ") + memoryDate.format(n.expires));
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
      if (memoryBound && !entry.Previous && !expired && !entry.Disputed && !n.superseded && entry.Kind === "person" && (entry.Level === 1 || shareable)) {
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
      if (memoryBound && entry.Level === 4 && !expired && !n.superseded) {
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
      const btn = node("button", label + " · " + pair[1] + " / " + pair[3]);
      btn.onclick = async () => {
        if (!currentOverview?.paused) return showToast(tr("请先在顶部暂停自动回复"), true);
        if (!confirm(label + tr("？请核实这两个私聊账号均属于本人。\nNative ") + pair[0] + " / " + pair[1] + "\nOC " + pair[2] + " / " + pair[3] + tr("\n清理相关会话上下文和待整理样本，历史事实保留原归属。拆分后共享事实暂停使用，重新合并同一对身份可恢复访问。"))) return;
        btn.disabled = true;
        try {
          await adminPost("memory/pair", { action: paired ? "split" : "link", pair });
          if (request === memoryRequest) refreshMemoryView();
        } catch (err) { btn.disabled = false; showToast(err.message, true); }
      };
      $("owner-pairs").append(btn);
    }
    $("memory-scope").className = "badge badge-ok";
    $("memory-scope").textContent = tr("全量记忆（含联系人与群聊）");
    $("memory-pending").textContent = pending + tr(" 条");
    $("memory-resets").textContent = pendingResets + tr(" 个");
    $("memory-owner").textContent = bound
      ? [tr("Native 与 OC 管理员身份已核验"), ...(aliases || [])].join(" · ")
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
    find("time").textContent = memoryDate.format(entry.Created);
    const kind = {person: tr("人物"), relationship: tr("关系"), event: tr("事件"), summary: tr("摘要"), self: tr("自身"), admin: tr("管理员"), fact: tr("事实"), rule: tr("规则")};
    const level = {0: tr("公开"), 1: tr("社交"), 2: tr("群聊"), 3: tr("联系人"), 4: tr("私密")};
    find("small").textContent = [
      entry.PersonName,
      kind[entry.Kind] || entry.Kind, ("L" + entry.Level + " " + (level[entry.Level] || "")).trim(),
      entry.Pinned && tr("长期保留"), !expired && entry.Expires > 0 && tr("有效期至 ") + memoryDate.format(entry.Expires),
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
    if (bound && !entry.Previous && !expired && !entry.Disputed && entry.Kind === "person" && (entry.Level === 1 || shareable)) {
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
    if (bound && entry.Level === 4 && !expired) {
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

  function node(tag, text, cls) {
    const el = document.createElement(tag);
    if (cls) el.className = cls;
    el.textContent = text || "";
    return el;
  }
  const errorFilters = {feature:tr("全部功能"), category:tr("全部错误类型"), model:tr("全部模型")};
  const errorLabels = {
    draft:tr("AI 草稿"), dm:tr("私聊回复"), group:tr("群聊回复"), proactive:tr("主动发言"), scheduled:tr("定时任务"),
    raw:tr("原文发送"), confirm:tr("确认发送"), learning:tr("记忆学习"), sticker:tr("表情包分析"), models:tr("模型列表"),
    quota:tr("额度与限流"), permission:tr("工具与权限"), response:tr("响应异常"), runtime:tr("模型运行"),
    pipeline:tr("消息处理"), http:tr("接口错误"), tool:tr("工具执行"), auth:tr("登录认证"), WARN:tr("警告"), ERROR:tr("错误"),
    backups:tr("数据备份"), tasks:tr("任务管理"), channels:tr("渠道设置"), mail:tr("邮件"), config:tr("配置"), native:tr("微信管理"),
    overview:tr("系统总览"), activity:tr("活动记录"), control:tr("自动回复开关"), chats:tr("会话列表"),
    public_default_deny:tr("不在普通会话工具白名单"), public_forbidden_kind:tr("普通会话禁止此类工具"),
    hard_denylist_forbidden_tool:tr("工具命中禁止列表"), hard_denylist_credential_path:tr("禁止访问凭证路径"),
    tool_failed:tr("工具执行失败"), tool_call:tr("工具调用"), tool_not_permitted_for_profile_or_capabilities:tr("会话权限或渠道能力不足"), rpc_error:tr("ACP 接口异常"),
    process_start:tr("启动 agy"), mcp_bind:tr("绑定工具"), session_new:tr("创建会话"), set_model:tr("选择模型"), refresh:tr("刷新"),
    daemon:tr("系统服务"), memory:tr("记忆"), webui:tr("管理界面"), "channel.native":tr("原生微信"), "channel.weixinoc":tr("微信 OC"),
    draft_not_allowed:tr("草稿模式不允许此工具"), tool_name_missing:tr("授权请求缺少工具名"),
    tool_name_missing_title_only:tr("工具名缺失，仅显示标题匹配只读工具"), mcp_unbound:tr("未绑定 MCP 服务"),
    channel_or_permission_unavailable:tr("渠道不可用或无发言权限"), channel_disabled:tr("渠道未启用"), binding_expired:tr("会话或发言权限已失效"), tools_disabled:tr("本任务禁用工具"), task_denied:tr("定时任务未获授权"),
    quota_paused:tr("额度熔断中"), quota_exceeded:tr("额度不足"), rate_limit:tr("触发限流"), auth_required:tr("需要重新登录"),
    timeout:tr("超时"), incomplete_turn:tr("模型未正常结束"), empty_response:tr("模型未返回正文"), model_skipped:tr("模型选择跳过"),
    invalid_response:tr("响应格式异常"), response_too_large:tr("响应超出长度上限"), cancelled:tr("已取消"),
    outgoing_history_failed:tr("已发消息写入历史失败"), history:tr("聊天记录"), sent:tr("已发送"), operation_failed:tr("操作失败"), permission_denied:tr("权限不足"), process_exited:tr("模型进程退出"),
    not_sent:tr("未发送"), unconfirmed:tr("发送结果待确认"), request_permission:tr("工具授权"), delivery:tr("消息投递"),
    prompt:tr("模型生成"), validate:tr("结果校验"), quota_check:tr("额度检查"), network_error:tr("网络错误")
  };
  const errorLabel = key => Object.hasOwn(errorLabels,key) ? errorLabels[key] : key;
  function showIncident(row) {
    const item=node("article","","ops-row"), info=node("div"), detail=node("details");
    const fields=[row.Source,errorLabel(row.Stage),row.Model,row.Tool,row.Kind,row.Stop,
      row.Code && String(row.Code),row.DurationMS && row.DurationMS+" ms",errorLabel(row.Outcome)].filter(Boolean);
    detail.append(node("summary",tr("技术详情")),node("code",[
      row.Feature,row.Category,row.Stage,row.Reason,row.Trace && tr("调用编号 ")+row.Trace
    ].filter(Boolean).join(" · ")));
    info.append(node("h3",errorLabel(row.Feature)+" · "+errorLabel(row.Reason)),node("p",fields.join(" · ")),detail);
    item.append(node("time",new Date(row.When).toLocaleString(language)),info,node("span",errorLabel(row.Category),"error"));
    return item;
  }
  let activityRequest = 0;
  function clearActivity() {
    activityRequest++;
    $("activity-chat").replaceChildren();
    $("activity-rows").replaceChildren();
    $("forward-controls").replaceChildren();
    $("activity-hint").textContent = "";
  }
  async function loadActivity(refresh = false, contact) {
    const id = ++activityRequest;
    $("forward-controls").replaceChildren();
    const view = $("activity-view").value, chat = $("activity-chat");
    const hint = $("activity-hint"), list = $("activity-rows");
    chat.hidden = view !== "messages";
    for (const key in errorFilters) $("error-"+key).hidden = view !== "errors";
    if (chat.filterInput) chat.filterInput.hidden=chat.hidden;
    list.replaceChildren();
    hint.textContent = tr("正在读取…");
    try {
      const params = new URLSearchParams({view});
      if (!chat.hidden) {
        if (refresh || !chat.options.length) {
          const previous = contact ? JSON.stringify(["native",contact]) : chat.value;
          const data = await api("/api/chats");
          if (id !== activityRequest) return;
          cachedChats=data.chats||[];
          chat.replaceChildren(...cachedChats.map(c=>new Option(chatLabel(c),JSON.stringify([c.channel,c.chatId]))));
          searchable(chat);
          if ([...chat.options].some(o => o.value === previous)) chat.value = previous;
          else if (contact) { chat.selectedIndex = -1; hint.textContent = tr("该联系人暂无流水"); return; }
        }
        if (!chat.value) { hint.textContent = tr("暂无会话"); return; }
        const [channel, target] = JSON.parse(chat.value);
        params.set("channel", channel);
        params.set("chat", target);
      }
      if (view==="errors") {
        params.set("hours",$("activity-period").value);
        for (const key in errorFilters) params.set(key,$("error-"+key).value);
      }
      const data = await api("/api/activity?" + params);
      if (id !== activityRequest) return;
      if (view==="errors") {
        for (const [key,label] of Object.entries(errorFilters)) {
          const select=$("error-"+key), selected=select.value;
          select.replaceChildren(new Option(label,""),...(data.filters[key]||[]).map(v=>new Option(key==="model"?v:errorLabel(v),v,false,v===selected)));
        }
        list.replaceChildren(...(data.rows||[]).map(showIncident));
        hint.textContent=(list.children.length ? tr("最近 ")+list.children.length+tr(" 条") : tr("暂无错误记录"))+tr(" · 保留 30 天，最多 10,000 条 · 每小时清理");
        return;
      }
      const {account,preview}=data;
      const hours=Number($("activity-period").value);
      const rows=(data.rows||[]).filter(r=>!hours||Date.now()-Date.parse(r.When)<=hours*3600000);
      if (id !== activityRequest) return;
      hint.textContent = !rows?.length ? tr("暂无记录") : chat.hidden ? tr("最近 ") + rows.length + tr(" 条记录") : preview ? tr("本地预览 · 以下为模拟聊天记录") : tr("仅展示当前管理员私聊的脱敏正文，其他会话仅显示收发信息。");
      const forward = params.get("channel")==="native" ? nativePanel.forward(account,params.get("chat"),$("forward-controls")) : null;
      for (const row of rows || []) {
        const item = node("article", "", "ops-row");
        const info = node("div");
        const parts=row.Detail.split(" · ");
        const reason=({group_not_triggered:tr("没有 @ 或使用助手称呼"),group_prob_skipped:tr("本次未主动接话"),group_prob_not_allowed:tr("此群未开启主动接话"),group_disabled:tr("群聊回复已关闭"),group_not_whitelisted:tr("群聊不在回复范围"),dm_disabled:tr("仅管理员可私聊"),dm_not_whitelisted:tr("好友不在回复范围"),paused:tr("自动回复已暂停"),rate_limit:tr("请求过于频繁，请稍后再试"),outside_event_window:tr("消息已过期")})[parts[2]];
        const detail=node("details");
        detail.append(node("summary",tr("技术详情")),node("code",[row.Name,row.Detail,row.State].join(" · ")));
        const name=actionLabel(row.Name);
        info.append(node("h3",name),node("p",view==="messages"||view==="memory"?row.Detail:
          [chatNameByID(parts[1]),reason||(row.State==="denied"?tr("原因暂时无法确认"):"")].filter(Boolean).join(" · ")));
        if (["group_disabled","group_not_whitelisted","dm_disabled","dm_not_whitelisted"].includes(parts[2])) {
          const edit=node("button",tr("修改回复范围"));
          edit.onclick=()=>$("edit-scope").click();
          info.append(edit);
        }
        if(view!=="messages") info.append(detail);
        item.append(node("time",new Date(row.When).toLocaleString(language)),info,
          node("span",view==="memory"?"":stateLabel(row.State),row.State==="denied"?"error":""));
        if (forward) forward(info,row.nativeId);
        list.append(item);
      }
    } catch (err) { if (id === activityRequest) hint.textContent = err.message; }
  }
  $("activity-period").onchange = $("activity-view").onchange = $("activity-chat").onchange = () => loadActivity();
  for (const key in errorFilters) $("error-"+key).onchange=()=>loadActivity();
  $("activity-refresh").onclick = () => loadActivity(true);
  function adminPost(path, data) {
    return api("/api/" + path, {method: "POST", headers: {"Content-Type":"application/json","X-Wxagd-Action":"admin"}, body: JSON.stringify(data)});
  }
  let taskOffset = 0, taskRequest = 0;
  function clearTasks() {
    taskRequest++;
    $("task-dialog").close();
    clearTimeout(taskTimer);
    timeRequest++;
    $("task-form").reset();
    $("task-chat-select").replaceChildren(new Option(tr("手动输入"), ""));
    $("task-chat-select").onchange();
    $("task-rows").replaceChildren();
  }
  const taskState = {completed:tr("已执行"), unconfirmed:tr("结果未确认"), skipped:tr("未发言"), denied:tr("权限失效"), pending:tr("待执行")};
  const taskChannelNames = {native:"WeChat Native", weixinoc:"Weixin OC"};
  function taskChannelLabel(channel) {
    return taskChannelNames[channel] || channel || tr("未知渠道");
  }
  function taskChatLabel(channel, chat) {
    const found = cachedChats.find(c => c.channel === channel && c.chatId === chat);
    return found && found.name && found.name !== chat ? found.name : (chat || tr("未指定会话"));
  }
  function taskCronLabel(expr) {
    if (!expr) return tr("单次");
    const parts = expr.trim().split(/\s+/), weekdays = [tr("日"),tr("一"),tr("二"),tr("三"),tr("四"),tr("五"),tr("六")];
    if (parts.length !== 5) return tr("自定义周期（") + expr + tr("）");
    const [minute, hour, day, month, weekday] = parts, isNum = s => /^\d+$/.test(s);
    const time = isNum(minute) && isNum(hour) && +minute < 60 && +hour < 24
      ? String(+hour).padStart(2, "0") + ":" + String(+minute).padStart(2, "0") : "";
    if (time && day === "*" && month === "*") {
      if (weekday === "*") return tr("每天 ") + time;
      if (/^[0-7]$/.test(weekday)) return tr("每周") + (english ? " " : "") + weekdays[+weekday % 7] + " " + time;
      if (weekday === "1-5") return tr("工作日 ") + time;
      if (/^\d(,\d)+$/.test(weekday) && weekday.split(",").every(d => +d <= 7)) {
        return tr("每周") + (english ? " " : "") + weekday.split(",").map(d => weekdays[+d % 7]).join(tr("、")) + " " + time;
      }
    }
    if (time && weekday === "*" && month === "*" && isNum(day) && +day >= 1 && +day <= 31) {
      return tr("每月 ") + (+day) + tr(" 日 ") + time;
    }
    if (time && weekday === "*" && isNum(day) && isNum(month) && +day >= 1 && +day <= 31 && +month >= 1 && +month <= 12) {
      return tr("每年 ") + (+month) + tr(" 月 ") + (+day) + tr(" 日 ") + time;
    }
    if (day === "*" && month === "*" && weekday === "*" && hour === "*" && isNum(minute) && +minute < 60) {
      return tr("每小时第 ") + (+minute) + tr(" 分");
    }
    return tr("自定义周期（") + expr + tr("）");
  }
  async function ensureChatCache() {
    if (cachedChats.length) return;
    try { cachedChats = (await api("/api/chats")).chats || []; } catch { /* fall back to raw ids */ }
  }
  async function loadTasks(offset = 0) {
    const request = ++taskRequest;
    const list = $("task-rows"), status = $("task-status");
    status.textContent = tr("读取中…");
    $("task-prev").disabled = $("task-next").disabled = true;
    list.replaceChildren();
    try {
      await ensureChatCache();
      if (request !== taskRequest) return;
      const data = await adminPost("tasks", {action:"list", offset});
      if (request !== taskRequest) return;
      taskOffset = offset;
      $("task-zone").textContent = tr("服务器时间 ") + data.zone + " · UTC" + (data.offset >= 0 ? "+" : "") + data.offset / 3600;
      $("task-page").textContent = tr("第 ") + (offset / 30 + 1) + tr(" 页");
      $("task-prev").disabled = !offset;
      $("task-next").disabled = !data.more;
      status.textContent = data.tasks.length ? "" : tr("暂无定时任务");
      for (const t of data.tasks) {
        const row = node("article", "", "task-item");
        const head = node("div"), main = node("div"), actions = node("div", "", "actions");
        const channel = taskChannelLabel(t.Channel), place = taskChatLabel(t.Channel, t.Chat);
        const prompt = t.Prompt === "正文受限" ? tr("内容不可展示（受权限或安全策略限制）") : t.Prompt;
        head.append(node("small", channel+" · "+(({web:tr("管理页创建"),wechat:tr("微信创建")})[t.Source]||tr("来源未知"))), node("h3", place), node("code", taskCronLabel(t.Cron)));
        if (place !== t.Chat) head.querySelector("h3").title = tr("会话 ID：") + t.Chat;
        const next = t.Next === 1 ? tr("等待调度") : t.Next ? tr("下次 ") + data.dates[t.ID] : tr("无后续计划");
        main.append(node("span", t.Paused ? tr("已暂停") : taskState[t.Status] || t.Status,
          "badge " + (t.Paused || ["denied","unconfirmed"].includes(t.Status) ? "badge-warn" : "badge-ok")), node("p", prompt), node("code", next));
        const history = node("details");
        history.append(node("summary",tr("执行记录")));
        history.ontoggle = async () => {
          if (!history.open) return;
          try {
            const runs = await adminPost("tasks", {action:"history", id:t.ID});
            history.replaceChildren(node("summary",tr("执行记录")));
            if (!runs.length) history.append(node("p",tr("尚未执行")));
            for (const run of runs) history.append(node("p", memoryDate.format(run.Started) + " · " + taskState[run.Status]));
          } catch (err) { showToast(err.message,true); }
        };
        main.append(history);
        if (t.Prompt !== "正文受限" && t.Next>1 && t.Status!=="unconfirmed") {
          const edit=node("button",tr("编辑"));
          edit.onclick=()=>openTask(t,data.dates[t.ID]);
          actions.append(edit);
        }
        for (const [action, label] of [[t.Paused ? "resume":"pause",t.Paused ? tr("恢复"):tr("暂停")],["run",t.Cron?tr("立即执行"):tr("提前执行")],["delete",tr("删除")]]) {
          if ((!t.Next && action === "pause") || (action === "run" && (t.Paused || t.Next <= 1 || t.Status==="unconfirmed" || t.Prompt==="正文受限"))) continue;
          const btn = node("button", label);
          btn.onclick = async () => {
            if (["run","delete"].includes(action) && !confirm((english ? `${label} task for “${place}”? ` : `确认${label}「${place}」的任务？`)+(action!=="run"?"":t.Cron?tr("将真实执行，后续按原周期调度。"):tr("原定时间不会再次执行。")))) return;
            btn.disabled = true;
            try {
              await adminPost("tasks",{id:t.ID, action});
              if (request === taskRequest) loadTasks(action === "delete" && data.tasks.length === 1 ? Math.max(0, offset - 30) : offset);
            } catch (err) { btn.disabled = false; showToast(err.message,true); }
          };
          actions.append(btn);
        }
        row.append(head,main,actions);
        list.append(row);
      }
    } catch (err) { if (request === taskRequest) status.textContent = err.message; }
  }
  $("task-prev").onclick = () => loadTasks(taskOffset - 30);
  $("task-next").onclick = () => loadTasks(taskOffset + 30);
  $("task-refresh").onclick = () => loadTasks(taskOffset);
  $("task-close").onclick = () => $("task-dialog").close();
  let editing, taskTimer, timeRequest = 0;
  for (const [i,day] of [tr("日"),tr("一"),tr("二"),tr("三"),tr("四"),tr("五"),tr("六")].entries()) {
    const label=node("label",english ? day : "周"+day), check=node("input");
    check.type="checkbox"; check.value=i;
    label.prepend(check);
    $("task-week").append(label);
  }
  function taskWhen() {
    const mode=$("task-mode").value;
    if (mode==="once") return {at:$("task-at").value};
    if (mode==="cron") return {cron:$("task-cron").value.trim()};
    const [hour,min]=$("task-time").value.split(":").map(Number);
    const days=all("#task-week input:checked").map(e=>e.value).join(",");
    const weekday=mode==="week"?days:mode==="work"?"1-5":"*";
    return {cron:[min,hour,mode==="month"?$("task-day").value:"*","*",weekday].join(" ")};
  }
  function syncTaskTime() {
    const mode=$("task-mode").value, seq=++timeRequest;
    for (const [id,show] of Object.entries({once:mode==="once",week:mode==="week",month:mode==="month",clock:!["once","cron"].includes(mode),"cron-wrap":mode==="cron"})) {
      const el=$("task-"+id);
      el.hidden=!show;
      for(const input of el.querySelectorAll("input")) input.disabled=!show;
    }
    const note=$("task-next-time");
    note.textContent=$("task-zone").textContent;
    clearTimeout(taskTimer);
    taskTimer=setTimeout(async()=>{
      try {
        const result=await adminPost("tasks",{action:"preview",...taskWhen()});
        if(seq===timeRequest) note.textContent=tr("下次计划时间 ")+result.next;
      } catch { if(seq===timeRequest) note.textContent=tr("请补全时间和周期 · ")+$("task-zone").textContent; }
    },350);
  }
  $("task-form").oninput=e=>{
    if(e.target.closest("#task-week")||["task-mode","task-at","task-time","task-day","task-cron"].includes(e.target.id))syncTaskTime();
  };
  $("task-chat-select").onchange=()=>{
    const [ch,...rest]=$("task-chat-select").value.split("|");
    $("task-manual-wrap").hidden=!!ch;
    $("task-channel").value=ch||"native";
    $("task-chat").value=rest.join("|");
  };
  $("task-new").onclick=()=>openTask();
  async function openTask(t,date) {
    editing=t;
    $("task-form").reset();
    $("task-error").textContent="";
    $("task-title").textContent=t?tr("编辑任务 · ")+taskChatLabel(t.Channel,t.Chat):tr("新建任务");
    $("task-save").textContent=t?tr("保存修改"):tr("创建任务");
    const sel=$("task-chat-select");
    sel.closest("label").hidden=!!t;
    $("task-manual-wrap").hidden=!!t;
    $("task-chat").disabled=!!t;
    if (t) {
      $("task-prompt").value=t.Prompt;
      $("task-mode").value=t.Cron?"cron":"once";
      if(t.Cron) $("task-cron").value=t.Cron;
      else $("task-at").value=date.slice(0,16).replace(" ","T");
    } else {
      fillChats(sel,cachedChats);
      sel.onchange();
    }
    syncTaskTime();
    $("task-dialog").showModal();
    if(!t&&!cachedChats.length) {
      await ensureChatCache();
      if(!editing && !sel.value) fillChats(sel,cachedChats);
    }
  }
  $("task-form").onsubmit=async event=>{
    event.preventDefault();
    const save=$("task-save");
    if(save.disabled)return;
    save.disabled=true;
    const req={action:editing?"edit":"create",id:editing?.ID,channel:$("task-channel").value,chat:$("task-chat").value.trim(),prompt:$("task-prompt").value,...taskWhen()};
    try {
      const preview=await adminPost("tasks",{action:"preview",at:req.at,cron:req.cron});
      if(!$("task-dialog").open)return;
      if(req.at)req.at=preview.at;
      await adminPost("tasks",req);
      $("task-dialog").close();
      showToast(tr("任务已保存 · 计划时间 ")+preview.next);
      loadTasks(editing?taskOffset:0);
    } catch(err){$("task-error").textContent=err.message;}
    finally{save.disabled=false;}
  };
  let opsRequest = 0;
  function clearOps() {
    opsRequest++;
    $("backup-list").replaceChildren();
    $("cleanup-report").textContent = "";
    $("backup-status").textContent = "";
    for (const id of ["core-size","mem-size","backup-interval","backup-root","backup-latest","backup-failure"]) $(id).textContent = "—";
  }
  async function snapshots(action, id, interval) {
    if (action === "create" && !confirm(tr("立即在服务器生成快照？超过七份时将移除最早的一份。"))) return;
    const request = ++opsRequest, status = $("backup-status");
    status.textContent = tr("处理中…");
    const lock = busy => {
      for (const el of all("#tab-ops button,#tab-ops input")) el.disabled=busy;
      $("backup-hours").disabled=busy||!$("backup-auto").checked;
    };
    lock(true);
    const date=value=>new Date(value).toLocaleString(language);
    const size = bytes => (bytes / 1048576).toFixed(2) + " MiB";
    try {
      const data = await adminPost("backups", {action, id, interval});
      if (request !== opsRequest) return;
      const report = data.cleanup;
      $("cleanup-report").textContent = (report.At.startsWith("0001") ? tr("等待首次巡检") :
        new Date(report.At).toLocaleString(language) + tr(" · 清理 ") + report.Removed + tr(" 个文件") + (report.Failed ? tr(" · 部分文件处理失败") : "")) + tr(" · 保留最近 24 小时");
      $("core-size").textContent = size(data.sizes[0]);
      $("mem-size").textContent = size(data.sizes[1]);
      $("backup-interval").textContent = data.hours ? tr("每 ")+data.hours+tr(" 小时") : tr("已关闭");
      $("backup-auto").checked=!!data.hours;
      $("backup-hours").value=data.hours||24;
      $("backup-root").textContent=data.root;
      $("backup-latest").textContent=tr("最近成功备份 · ")+(data.items.length?date(data.items[0].Created):tr("暂无"));
      $("backup-failure").textContent=tr("本次启动后最近失败 · ")+(data.failure?date(data.failure.At)+" · "+data.failure.Reason:tr("暂无"));
      status.textContent = action === "interval" ? tr("间隔已保存") : action === "verify" ? id + tr(" 校验通过") : action === "create" ? tr("备份完成") : data.items.length ? "" : tr("还没有快照");
      $("backup-list").replaceChildren(...data.items.map(item => {
        const row = node("article", "", "ops-row"), button = node("button", tr("检查完整性"));
        button.onclick = () => snapshots("verify", item.ID);
        const detail=node("details");
        detail.append(node("summary",date(item.Created)),node("code",item.ID));
        row.append(detail, node("span",size(item.Bytes)), button);
        return row;
      }));
    } catch (err) { if (request === opsRequest) status.textContent = err.message; }
    finally { if (request===opsRequest) lock(false); }
  }
  $("backup-auto").onchange=()=>{ $("backup-hours").disabled=!$("backup-auto").checked; };
  $("backup-form").onsubmit=e=>{
    e.preventDefault();
    const hours=$("backup-auto").checked?$("backup-hours").valueAsNumber:0;
    snapshots("interval",undefined,(hours*3600).toFixed(9)+"s");
  };
  $("backup-create").onclick = () => snapshots("create");
  $("backup-refresh").onclick = () => snapshots("list");
  const menu=$("menu-toggle");
  function setMenu(open) {
    menu.setAttribute("aria-expanded",String(open));
    if (open) document.querySelector("#main-nav .active").focus();
    else if ($("main-nav").contains(document.activeElement) && menu.offsetWidth) menu.focus();
  }
  menu.onclick=()=>setMenu(menu.getAttribute("aria-expanded")!=="true");
  document.addEventListener("keydown",e=>{
    if (e.key==="Escape" && menu.getAttribute("aria-expanded")==="true") setMenu(false);
  });
  function openTab(name, contact) {
    setMenu(false);
    nativePanel.clear();
    if (name === 'native') nativePanel.load();
    clearOps();
    if (name === "ops") snapshots("list");
    clearTasks();
    if (name === "tasks") loadTasks();
    clearActivity();
    if (name === "activity") loadActivity(false, contact);
    if (name === "memory") {
      setMemoryView(memoryViewMode, false);
    } else clearMemory();
    for (const btn of all(".tab")) {
      const active = btn.dataset.tab === name;
      btn.classList.toggle("active", active);
      if (active) {
        btn.setAttribute("aria-current", "page");
        $("menu-title").textContent=btn.lastChild.textContent;
        document.title=$("menu-title").textContent+" · WXAGD";
      }
      else btn.removeAttribute("aria-current");
      $("tab-" + btn.dataset.tab).classList.toggle("hidden", !active);
    }
    window.scrollTo(0, 0);
    if (name === "memory") {
      const g = ensureStarGraph();
      if (g) g.setVisible(memoryViewMode === "graph");
      refreshMemoryView();
    }
    if (name === "overview") loadOverview();
    if (name === "proactive") loadChats();
    if (name === "config") {
      readConfig();
      loadChats();
      if (!currentOverview) loadOverview();
    }
  }
  for (const btn of all(".tab")) btn.onclick = () => openTab(btn.dataset.tab);
  $("refresh").onclick = () => {
    loadOverview();
    readConfig();
  };

  $("login-form").onsubmit = async (e) => {
    e.preventDefault();
    $("login-error").classList.add("hidden");
    try {
      await api("/api/auth/login", { method: "POST", body: JSON.stringify({
        username: $("login-username").value.trim(), password: $("login-password").value
      }) });
      $("login-password").value = "";
      await showApp();
    } catch (err) {
      $("login-error").textContent = err.message;
      $("login-error").classList.remove("hidden");
    }
  };
  $("account-edit").onclick = $("password-link").onclick = () => {
    $("account-error").textContent="";
    $("account-name").value=$("account-user").textContent;
    $("account-dialog").showModal();
    $("account-current").focus();
  };
  $("account-cancel").onclick=()=>$("account-dialog").close();
  $("account-dialog").onclose=()=>$("account-form").reset();
  $("account-form").onsubmit=async e=>{
    e.preventDefault();
    const save=$("account-save"), error=$("account-error");
    if (save.disabled) return;
    const username=$("account-name").value.trim(), newPassword=$("account-new").value;
    if (newPassword!==$("account-repeat").value) {
      error.textContent=tr("两次输入的新密码不一致");
      return;
    }
    if (dirty().length && !confirm(tr("重新登录会放弃其他未保存的设置，继续吗？"))) return;
    save.disabled=true;
    error.textContent="";
    try {
      await adminPost("auth/account",{username,currentPassword:$("account-current").value,newPassword});
      $("login-username").value=username;
      showLogin();
      showToast(tr("登录信息已更新，请使用新密码登录"));
    } catch (err) { error.textContent=err.message; }
    finally { save.disabled=false; }
  };
  $("btn-logout").onclick = async () => {
    if (dirty().length && !confirm(tr("退出后未保存的配置将丢失，继续退出？"))) return;
    try {
      await api("/api/auth/logout", { method: "POST" });
      showLogin();
    } catch (err) { showToast(err.message, true); }
  };

  function action(id, run) {
    const btn = $(id);
    btn.onclick = async () => {
      if (btn.dataset.busy) return;
      btn.dataset.busy = "true";
      btn.disabled = true;
      try {
        await run();
      } catch (err) {
        showToast(err.message, true);
      } finally {
        delete btn.dataset.busy;
        btn.disabled = false;
      }
    };
  }
  action("btn-toggle-pause", async () => {
    await api(currentOverview?.paused ? "/api/control/resume" : "/api/control/pause", { method: "POST" });
    await loadOverview();
  });
  action("btn-native-toggle", async () => {
    const account = $("btn-native-toggle").dataset.account;
    const enabled = !currentOverview.nativeEnabled;
    if (!account || (enabled && !confirm(tr("启用 ") + account + tr(" 后可真实收发微信消息。已确认回复范围？")))) return;
    await adminPost("channels/native/toggle", {account, enabled});
    await loadOverview();
  });
  action("btn-native-connect", async () => {
    await api("/api/channels/native/connect", { method: "POST" });
    showToast(tr("已发送重连请求"));
    await loadOverview();
  });
  action("btn-weixinoc-toggle", async () => {
    const enabled = !currentOverview.weixinocEnabled;
    if (enabled && !confirm(tr("请确认其他客户端已停止轮询同一账号。启用 Weixin OC？"))) return;
    await api("/api/channels/weixinoc/toggle", { method: "POST", body: JSON.stringify({ enabled }) });
    await loadOverview();
  });

  let qrController;
  const qr = $("qr");
  $("close-qr").onclick = () => qr.close();
  qr.onclose = () => {
    qrRequest++;
    qrController?.abort();
    clearTimeout(polling);
    $("qr-img").removeAttribute("src");
    $("qr-url").removeAttribute("href");
    $("qr-url").textContent = "";
  };
  async function openQR(name) {
    const id = ++qrRequest;
    qrController?.abort();
    qrController = new AbortController();
    const { signal } = qrController;
    let retries = 0;
    const path = "/api/channels/" + name + "/qr";
    $("qr-title").textContent = (name === "native" ? "WeChat Native" : "Weixin OC") + tr(" 扫码登录");
    const state = $("qr-state");
    const link = $("qr-url");
    link.hidden = $("qr-img").hidden = true;
    state.textContent = tr("正在获取登录信息…");
    qr.showModal();
    try {
      const nativeLogin = name === "native";
      const query = nativeLogin ? "?" + new URLSearchParams({account:$("native-account").value, create:$("btn-native-qr").dataset.create}) : "";
      const result = await api(path + query, { method: "POST", signal, headers: {"X-Wxagd-Action":"admin"} });
      if (id !== qrRequest || !qr.open) return;
      if (nativeLogin && result.status === "succeeded") {
        state.textContent = tr("Agent WeChat 已登录，无需重复扫码");
        await loadOverview();
        return;
      }
      if (result.qrCodeUrl) {
        link.hidden = false;
        link.textContent = result.qrCodeUrl;
        if (/^https?:\/\//i.test(result.qrCodeUrl)) link.href = result.qrCodeUrl;
      }
      if (!result.operationId) throw new Error(tr("渠道没有返回登录操作 ID"));
      const pollURL = path + "/" + encodeURIComponent(result.operationId) +
        (nativeLogin ? "?account=" + encodeURIComponent(result.account) : "");
      const deadline = Date.now() + 190000;
      const poll = async () => {
        try {
          if (nativeLogin && Date.now() > deadline) {
            $("qr-img").hidden = true;
            state.textContent = tr("登录超时，请重新获取二维码");
            return;
          }
          const data = await api(pollURL, { signal });
          retries = 0;
          if (id !== qrRequest || !qr.open) return;
          if (data.qrPngBase64) {
            $("qr-img").src = "data:image/png;base64," + data.qrPngBase64;
            $("qr-img").hidden = false;
          }
          const done = { succeeded: tr("登录成功"), confirmed: tr("登录成功"), expired: tr("二维码已过期"), failed: tr("登录失败"), cancel: tr("已取消"), cancelled: tr("已取消"), canceled: tr("已取消"), timed_out: tr("登录超时") };
          if (Object.hasOwn(done, data.status)) {
            state.textContent = done[data.status];
            link.hidden = $("qr-img").hidden = true;
            await loadOverview();
            if (name === "weixinoc" && data.status === "confirmed") setOwner(data.userId);
            return;
          }
          if (nativeLogin && data.status !== "awaiting_scan") $("qr-img").hidden = true;
          state.textContent = data.status === "awaiting_approval" ? tr("请在手机微信上确认登录") :
            nativeLogin && !data.qrPngBase64 ? tr("正在恢复登录或获取二维码…") : tr("请使用微信扫码并确认登录");
          polling = setTimeout(poll, 3000);
        } catch (err) {
          if (id !== qrRequest || !qr.open || signal.aborted) return;
          if ((err.status && err.status < 500 && ![408, 429].includes(err.status)) || ++retries > 3) {
            state.textContent = err.message;
            return;
          }
          state.textContent = tr("暂时无法获取登录状态，正在重试…");
          polling = setTimeout(poll, retries * 2000);
        }
      };
      await poll();
    } catch (err) {
      if (id === qrRequest) state.textContent = err.message;
    }
  }
  for (const name of ["native", "weixinoc"]) $("btn-" + name + "-qr").onclick = () => openQR(name);

  const channel = $("proactive-channel");
  const chat = $("proactive-chat-id");
  const chats = $("proactive-chat-select");
  let owner = "";
  function updateRecipient() {
    clearDraft();
    const privateChannel = channel.value === "weixinoc";
    chat.readOnly = privateChannel;
    if (privateChannel) chat.value = owner;
    $("send-raw").disabled = $("draft-create").disabled = $("btn-proactive-send").disabled = privateChannel && !owner;
    chat.placeholder = privateChannel ? tr("请先扫码绑定管理员") : tr("wxid 或群 ID");
    $("recipient").textContent = chat.value.trim() ? channel.value === "native" ? chatNameByID(chat.value.trim()) : tr("本人 · OC") : tr("未选择会话");
    $("proactive-result").classList.add("hidden");
  }
  chats.onchange = () => {
    if ($("proactive-prompt").value) showToast(tr("收件人已切换，请检查内容"));
    $("recipient-manual").open = !chats.value;
    const [target, ...parts] = chats.value.split("|");
    if (target) channel.value = target;
    chat.value = parts.join("|");
    updateRecipient();
  };
  channel.onchange = () => {
    chats.value = chat.value = "";
    updateRecipient();
  };
  chat.oninput = () => {
    chats.value = "";
    updateRecipient();
  };
  const builtins = Object.fromEntries(all("#preset-list button").map(b => [b.textContent,b.dataset.preset]));
  $("manage-presets").onclick = () => {
    $("preset-editor").hidden = !$("preset-editor").hidden;
    if ($("preset-editor").hidden) return;
    const target = $("cfg-presets").closest(".row")?.querySelector(".kv-editor input, .kv-add");
    if (target) target.focus();
  };
  function renderPresets(presets) {
    const entries = Object.entries(presets || {});
    $("preset-list").replaceChildren(...(entries.length ? entries : Object.entries(builtins)).map(([name, prompt]) => {
      const chip = node("button", name, "chip");
      chip.type = "button";
      chip.onclick = () => { clearDraft(); $("proactive-prompt").value = prompt; };
      return chip;
    }));
  }
  renderPresets();
  function readPairs(field) {
    const result = Object.create(null);
    for (const line of field.value.split("\n")) {
      if (!line.trim()) continue;
      const at = line.indexOf("="), key = line.slice(0,at).trim(), text = line.slice(at+1).trim();
      if (at < 1 || !key || !text || Object.hasOwn(result,key)) throw new Error(tr("每行填写一组，名称不可重复，使用等号分隔。"));
      if (field.id === "cfg-commands" && builtinNames.has(key.toLowerCase())) throw new Error(key+tr(" 是默认指令，请换一个名称。"));
      result[key] = text;
    }
    return result;
  }

  let previewSequence = 0;
  function clearPromptPreview() {
    previewSequence++;
    $("preview-text").value = "";
    $("preview-text").hidden = true;
    $("preview-copy").disabled = true;
    $("prompt-size").textContent = "";
  }
  async function previewPrompt(mode) {
    clearPromptPreview();
    const sequence = previewSequence;
    const status = $("prompt-size");
    status.textContent = tr("正在读取会话上下文…");
    try {
      const data = await adminPost("proactive/preview", {
        channel: channel.value, chatId: chat.value.trim(), mode, prompt: $("proactive-prompt").value
      });
      if (sequence !== previewSequence) return;
      const tools = data.tools || [];
      const area = $("preview-text");
      area.value = `[System]\n${data.system}\n\n[User]\n${data.user}\n\n[Tools]\n${tools.join("\n") || "—"}`;
      area.hidden = false;
      $("preview-copy").disabled = false;
      const estimate = text => Math.ceil(Array.from(text).reduce((n,c) => n + (c.codePointAt(0) > 127 ? 1 : 0.25), 0));
      status.textContent = (english ? `${mode ? "Draft" : "Proactive message"} · System ~${estimate(data.system)} / turn ~${estimate(data.user)} tokens (character estimate) · ${tools.length} tools excluded` : `${mode ? tr("草稿") : tr("主动发言")} · 系统约 ${estimate(data.system)} / 本轮约 ${estimate(data.user)} tokens（按字符粗估） · ${tools.length} 个工具，未计入估算`);
    } catch (err) {
      if (sequence === previewSequence) status.textContent = err.message;
    }
  }
  $("preview-draft").onclick = () => previewPrompt("draft");
  $("preview-live").onclick = () => previewPrompt("");
  $("preview-copy").onclick = async () => {
    const area = $("preview-text");
    try { await navigator.clipboard.writeText(area.value); showToast(tr("已复制")); }
    catch { area.focus(); area.select(); showToast(tr("已选中，请手动复制")); }
  };
  let ticket = "";
  function clearDraft() {
    clearPromptPreview();
    if (ticket) adminPost("proactive/send", {mode:"cancel",ticket}).catch(() => {});
    ticket = "";
    $("draft-box").hidden = true;
    $("draft-text").value = "";
    $("draft-create").textContent = tr("生成 AI 草稿");
  }
  $("proactive-form").onsubmit = e => e.preventDefault();
  $("proactive-prompt").oninput = clearDraft;
  $("draft-cancel").onclick = clearDraft;
  $("draft-create").onclick = () => compose("draft");
  $("draft-confirm").onclick = () => compose("confirm");
  $("send-raw").onclick = () => compose("raw");
  $("btn-proactive-send").onclick = () => compose("");
  async function compose(mode) {
    const prompt = mode === "confirm" ? $("draft-text").value : $("proactive-prompt").value;
    if (!chat.value.trim() || !prompt.trim()) return showToast(tr("请选择收件人并填写内容"),true);
    const target = $("recipient").textContent, caller = session;
    if (mode === "raw" && !confirm((english ? `Send as written to “${target}”?\n\n${prompt}` : `原文发送给「${target}」？\n\n${prompt}`))) return;
    if (!mode && !confirm(tr("生成后将直接发给「")+target+tr("」，Agent 也可能决定不发送。继续吗？"))) return;
    const controls = [...$("proactive-form").elements].filter(el=>!el.disabled);
    controls.forEach(el=>el.disabled=true);
    const box = $("proactive-result");
    box.classList.remove("hidden");
    box.textContent = mode === "draft" ? tr("正在生成草稿…") : tr("正在处理…");
    try {
      const res = await adminPost("proactive/send",{channel:channel.value,chatId:chat.value.trim(),prompt,mode,ticket});
      clearDraft();
      if (mode==="draft") {
        ticket=res.ticket;
        $("draft-text").value=res.draft;
        $("draft-box").hidden=false;
        $("draft-create").textContent=tr("重新生成");
        box.textContent=tr("草稿尚未发送，10 分钟内有效");
      } else box.textContent=target+" · "+(res.skipped ? tr("Agent 决定不发送") : tr("渠道已受理"))+"\n"+(res.bubbles||[]).join("\n");
    } catch(err) {
      if (caller===session) box.textContent=err.message+(mode==="draft"?"":tr("。若结果不明，请先查看微信，避免重复发送"));
    } finally {
      controls.forEach(el=>el.disabled=false);
    }
  }

  const form = $("config-form");
  const fields = all("#config-form [data-path]");
  $("save-presets").onclick = async () => {
    const field = $("cfg-presets");
    $("save-presets").disabled = true;
    try {
      const presets = readPairs(field);
      const {config} = await api("/api/config");
      config.pipeline.presets = presets;
      await api("/api/config",{method:"PUT",body:JSON.stringify({config})});
      renderPresets(presets);
      $("preset-editor").hidden = true;
      showToast(tr("预设已保存"));
    } catch(e) { showToast(e.message,true); }
    finally { $("save-presets").disabled = false; }
  };
  const baseline = new Map();
  const groups = all("#sections section");
  const categories = all("[data-group]");
  const search = $("search");
  const builtinNames = new Set();
  let selected = 0;
  let saving = false;
  let reading = false;
  let testingMail = false;
  const mailMethods = all('input[name="mail-method"]');
  const mailProvider = $("cfg-mail-provider");
  for (const radio of mailMethods) radio.onchange = () => {
    mailProvider.value = radio.value;
    mailProvider.dispatchEvent(new Event("input"));
  };
  $("cfg-smtp-encryption").onchange = e => {
    const port = $("cfg-smtp-port");
    if (["465","587"].includes(port.value)) {
      port.value = e.target.value === "tls" ? "465" : "587";
      port.dispatchEvent(new Event("input"));
    }
  };
  $("mail-test").onclick = async () => {
    testingMail = true;
    updateForm();
    const feedback = $("mail-feedback");
    feedback.classList.remove("error");
    feedback.textContent = tr("正在发送测试邮件…");
    try {
      const result = await adminPost("mail/test", {});
      feedback.textContent = result.preview ? tr("预览模式已验证配置，未实际发信。") : tr("服务商已接收，请检查收件箱。");
    } catch (err) {
      feedback.textContent = err.message;
      feedback.classList.add("error");
    } finally {
      testingMail = false;
      updateForm();
    }
  };

  function renderKVEditor(field) {
    const editor = field.closest(".row")?.querySelector(".kv-editor");
    if (!editor) return;
    const list = editor.querySelector(".kv-list");
    list.replaceChildren();
    const pairs = [];
    for (const line of field.value.split("\n")) {
      if (!line.trim()) continue;
      const at = line.indexOf("=");
      pairs.push(at >= 0 ? [line.slice(0, at).trim(), line.slice(at + 1).trim()] : [line.trim(), ""]);
    }
    const syncField = () => {
      const lines = [];
      for (const rowEl of list.querySelectorAll(".kv-row")) {
        const k = rowEl.querySelector(".kv-key").value.trim();
        const v = rowEl.querySelector(".kv-val").value.trim();
        if (!k && !v) continue;
        lines.push(`${k} = ${v}`);
      }
      field.value = lines.join("\n");
      field.dispatchEvent(new Event("input"));
    };
    const appendRow = (k = "", v = "", focusKey = false) => {
      const empty = list.querySelector(".kv-empty");
      if (empty) empty.remove();
      const rowEl = node("div", "", "kv-row");
      const keyIn = node("input", "", "kv-key");
      keyIn.type = "text";
      keyIn.value = k;
      keyIn.placeholder = field.dataset.kvKey || tr("名称");
      keyIn.disabled = field.disabled;
      keyIn.oninput = syncField;
      const groupMode = field.id === "cfg-group-replies";
      const valIn = node(groupMode ? "select" : "input", "", "kv-val");
      if (groupMode) {
        for (const option of $("cfg-group-reply").options) valIn.add(new Option(option.text, option.value));
        v ||= "quote";
      } else valIn.type = "text";
      valIn.value = v;
      valIn.placeholder = field.dataset.kvVal || tr("内容");
      valIn.disabled = field.disabled;
      valIn.oninput = syncField;
      const del = node("button", tr("移除"));
      del.type = "button";
      del.disabled = field.disabled;
      del.onclick = () => {
        rowEl.remove();
        if (!list.querySelector(".kv-row")) list.append(node("div", tr("暂无自定义项"), "kv-empty"));
        syncField();
      };
      rowEl.append(keyIn, valIn, del);
      list.append(rowEl);
      if (groupMode) pickNative(keyIn, true);
      else if (focusKey) keyIn.focus();
    };
    if (!pairs.length) list.append(node("div", tr("暂无自定义项"), "kv-empty"));
    else for (const [k, v] of pairs) appendRow(k, v);
    const addBtn = editor.querySelector(".kv-add");
    addBtn.onclick = () => appendRow("", "", true);
    addBtn.disabled = field.disabled;
  }

  function value(field) {
    return field.type === "checkbox" ? field.checked : field.value;
  }
  function assign(field, v) {
    // Older configs use zero for the pipeline's default learning thresholds.
    if (["cfg-memory-dm", "cfg-memory-group"].includes(field.id) && v === 0) v = field.dataset.default;
    if (field.hasAttribute("data-pairs")) {
      field.value = typeof v === "string" ? v : Object.entries(v || {}).map(([k,text]) => k + " = " + text).join("\n");
      renderKVEditor(field);
      return;
    }
    if (field.dataset.unit && typeof v === "string" && /[a-z]/i.test(v)) v = Number((seconds(v)/Number(field.dataset.unit)).toPrecision(12));
    if (field.type === "checkbox") field.checked = String(v) === "true";
    else field.value = Array.isArray(v) ? v.join(", ") : v ?? "";
    if (field.id === "cfg-agy-model") syncModelControls();
  }
  function dirty() {
    return fields.filter(f => baseline.has(f) && value(f) !== baseline.get(f));
  }
  function displayGroups() {
    const query = search.value.trim().toLowerCase();
    const mode = $("cfg-group-scope").value;
    const probability = mode !== "disabled" && $("cfg-prob-enabled").checked;
    const selectedOnly = $("cfg-group-scope").value === "selected";
    const dm = $("cfg-dm-mode");
    const summary = dm.selectedOptions[0]?.text + (dm.value==="whitelist" ? tr("（")+listItems($("cfg-dm-whitelist")).length+tr(" 位好友）") : "") +
      " · " + (mode==="disabled" ? tr("群聊关闭") : selectedOnly ? tr("仅 ")+listItems($("cfg-group-whitelist")).length+tr(" 个指定群") : tr("所有群")) +
      (probability ? tr(" · 可主动接话") : tr(" · 不主动接话"));
    $("scope-summary").textContent = tr("保存后：") + summary;
    const visible = {
      "cfg-wake-prefixes": mode !== "disabled",
      "cfg-prob-enabled": mode !== "disabled",
      "cfg-group-whitelist": mode !== "disabled" && selectedOnly,
      "cfg-prob-value": probability,
      "cfg-prob-cooldown": probability,
      "cfg-prob-groups": probability,
      "cfg-emb-key": $("cfg-emb-enabled").checked,
      "cfg-tts-api-key": $("cfg-tts-enabled").checked,
      "cfg-dm-whitelist": $("cfg-dm-mode").value === "whitelist",
    };
    for (const f of fields) {
      const service = f.id.split("-")[1];
      if (["smtp","resend"].includes(service)) visible[f.id] = service === mailProvider.value;
      if (["tts","emb"].includes(service) && !f.id.endsWith("-enabled"))
        visible[f.id] = $("cfg-"+service+"-enabled").checked;
    }
    groups.forEach((group, i) => {
      const name = categories[i].textContent;
      let count = 0;
      if (group.id==="group-0") {
        const panel = $("builtin-panel");
        panel.hidden = !!query && !(name+" "+panel.textContent).toLowerCase().includes(query);
        if (!panel.hidden) count++;
      }
      if (group.id==="group-1") {
        $("account-settings").hidden=!!query && !(tr("管理员 控制台登录账号 修改密码").includes(query));
        if (!$("account-settings").hidden) count++;
      }
      for (const row of group.querySelectorAll(".row")) {
        const field = row.querySelector("[data-path]");
        const matches = [name, row.closest("fieldset")?.querySelector("legend")?.textContent, row.querySelector("label").textContent, field.dataset.path].join(" ").toLowerCase().includes(query);
        row.hidden = query ? !matches : visible[field.id] === false && field.validity.valid;
        if (!row.hidden && query && row.closest("#prompt-prefs")) $("prompt-prefs").open = true;
        if (!row.hidden) count++;
      }
      group.hidden = query ? !count : i !== selected;
      if (!group.hidden && !query) categories[i].setAttribute("aria-current", "true");
      else categories[i].removeAttribute("aria-current");
    });
    $("empty").hidden = groups.some(group => !group.hidden);
  }
  function selectGroup(i) {
    selected = i;
    search.value = "";
    displayGroups();
  }
  for (const btn of categories) btn.onclick = () => selectGroup(Number(btn.dataset.group));
  search.oninput = displayGroups;

  const intervals = [$("cfg-delay-min"), $("cfg-delay-max")];
  $("speed").onchange = () => {
    const values = $("speed").value.split(",");
    intervals.forEach((f,i) => { f.value = values[i]; validate(f); });
    updateForm();
  };
  function updateForm() {
    const changed = dirty();
    for (const id of ["cfg-tts-api-key", "cfg-emb-key"]) validate($(id));
    const locked = saving || reading || !baseline.size;
    for (const radio of mailMethods) {
      radio.checked = radio.value === mailProvider.value;
      radio.disabled = locked;
    }
    const pendingMail = changed.some(f => f.dataset.path.startsWith("mail."));
    $("mail-test").disabled = locked || testingMail || pendingMail;
    if (!testingMail) {
      const feedback = $("mail-feedback");
      const hint = tr("请先保存更改，再测试发信。");
      if (pendingMail || feedback.textContent === hint) {
        feedback.textContent = pendingMail ? hint : "";
        feedback.classList.remove("error");
      }
    }
    const times = intervals.map(f => Number(f.value)).join(",");
    $("speed").value = [...$("speed").options].some(o => o.value === times) ? times : "";
    $("speed").disabled = locked;
    for (const f of fields) {
      f.closest(".row").classList.toggle("changed", changed.includes(f));
      f.disabled = locked;
    }
    for (const button of all(".reset")) button.disabled = locked;
    for (const ctrl of all(".kv-editor :is(input, button)")) ctrl.disabled = locked;
    syncModelControls();
    for (const f of all("[data-chat-picker]")) syncChatPickerFor(f);
    $("changes").textContent = saving ? tr("正在保存…") : !baseline.size ? tr("正在加载配置") :
      changed.length ? tr("已修改 ") + changed.length + tr(" 项") : tr("无未保存更改");
    $("save").disabled = $("discard").disabled = saving || !changed.length;
    displayGroups();
  }

  const notes = {
    "cfg-mail-enabled": tr("只监控 Native 微信。需要重新登录时立即提醒，短暂断线会等待重连。"),
    "cfg-mail-provider": tr("只用所选方式发送邮件，另一种方式的配置会保留。"),
    "cfg-smtp-password": tr("更换 SMTP 服务器时需重新输入授权码。"),
    "cfg-resend-from": tr("请使用 Resend 已验证域名下的发件邮箱。"),
    "cfg-mail-to": tr("多个邮箱用逗号分隔。收件人可以看到彼此的邮箱地址。"),
    "cfg-mail-url": tr("填写后邮件会附上打开管理控制台的链接。"),
    "cfg-mail-repeat": tr("设为 0 时，同一次掉线只提醒一次。"),
    "cfg-prob-enabled": tr("开启后即使没有被叫到，Agent 也可能接话。"),
    "cfg-persona-prompt": tr("全局共享。描述 Agent 的身份、表达习惯与行为边界。"),
    "cfg-debounce": tr("群里 @ 一次后，同一人接着发的文字、图片和文件会一起处理。每条消息重新计时，填 0 关闭。"),
    "cfg-long-threshold": tr("超过阈值的回复整段发送。"),
    "cfg-emb-enabled": tr("相关文本会发送到配置的向量服务。"),
    "cfg-tts-enabled": tr("仅 Native 支持出站语音。启用后，待合成的文字会发送到配置的 TTS 服务。"),
    "cfg-tts-base-url": tr("填写 Fish Audio 服务根地址，自动追加 /v1/tts。"),
    "cfg-tts-reference-id": tr("启用时必填，所有会话共用一个音色。"),
    "cfg-tts-daily-limit": tr("按服务器本地日期统计，所有会话共享，合成失败也计次。"),
    "cfg-tts-max-chars": tr("清洗后超过上限时改发文字。"),
    "cfg-emb-url": tr("填写服务根地址（含版本前缀），自动追加 /embeddings。"),
    "cfg-presets": tr("点击添加即可配置，留空时使用三个默认预设。"),
    "cfg-commands": tr("名称需以 / 开头（如 /hours），对准入会话公开且不调用模型。"),
    "cfg-concurrency": tr("保存后立即调整，新上限不会中断正在执行的对话。"),
    "cfg-idle-ttl": tr("空闲超过该时长后关闭对应的 agy 进程以释放内存；0 表示不回收，进程常驻更占内存。"),
  };
  const duration = /^(?:0|(?:(?:\d+(?:\.\d*)?|\.\d+)(?:ns|us|µs|μs|ms|s|m|h))+)$/;
  function listItems(field) {
    return field.value.split(/[\n,，]+/).map(s => s.trim()).filter(Boolean);
  }

  function showItems(field) {
    const tags = field.closest(".row").querySelector(".tags");
    tags.replaceChildren();
    const items = listItems(field);
    tags.hidden = !items.length;
    const resolveChat = field.hasAttribute("data-chat-picker");
    items.forEach((item, i) => {
      const remove = document.createElement("button");
      remove.type = "button";
      remove.textContent = (resolveChat ? chatNameByID(item) : item) + " ×";
      remove.setAttribute("aria-label", tr("移除 ") + item);
      remove.onclick = () => {
        if (field.disabled) return;
        items.splice(i, 1);
        field.value = items.join(", ");
        field.dispatchEvent(new Event("input"));
        field.focus();
      };
      tags.append(remove);
    });
  }

  function validate(field) {
    if (field.hasAttribute("data-list")) {
      showItems(field);
      if (field.hasAttribute("data-chat-picker")) syncChatPickerFor(field);
    }
    field.setCustomValidity("");
    if (field.hasAttribute("data-pairs")) { try { readPairs(field); } catch (err) { field.setCustomValidity(err.message); } }
    if (field.dataset.savedKey === "true" && !field.value.trim()) {
      const address = $(field.id === "cfg-tts-api-key" ? "cfg-tts-base-url" : "cfg-emb-url");
      if (address.validity.valid && address.value && baseline.has(address)) {
        const origin = raw => {
          try { return new URL(raw).origin; } catch { return null; }
        };
        if (origin(address.value) !== origin(baseline.get(address)))
          field.setCustomValidity(tr("服务地址已更改，请重新输入 API Key。原密钥不会转移到新服务。"));
      }
    }
    if (field.type === "url" && field.value) {
      try {
        const url = new URL(field.value);
        if (!["https:", "http:"].includes(url.protocol) || url.username || url.password || url.search || url.hash) {
          field.setCustomValidity(tr("请使用不含凭据、查询参数或片段的 HTTP(S) 地址"));
        } else if (/\/(audio\/transcriptions|embeddings|v1\/tts)\/?$/.test(url.pathname)) {
          field.setCustomValidity(tr("请去掉末尾的具体接口路径"));
        }
      } catch {
        field.setCustomValidity(tr("请输入完整的 HTTP(S) 地址"));
      }
    }
    if (field.hasAttribute("data-duration") && !duration.test(field.value.trim())) {
      field.setCustomValidity(tr("请输入非负时间，如 400ms、3s 或 1m30s"));
    }
    const hint = field.closest(".row").querySelector(".hint");
    if (field.id === "cfg-agy-model" && !field.validationMessage) {
      syncModelControls();
      return;
    }
    hint.textContent = field.validationMessage || notes[field.id] || "";
    hint.hidden = !hint.textContent;
  }

  for (const field of [...fields,$("cfg-presets")]) {
    const row = field.closest(".row");
    const reset = document.createElement("button");
    reset.type = "button";
    reset.className = "reset";
    reset.textContent = "↶";
    reset.title = field.id==="cfg-agy-model" ? tr("撤销模型更改") : field.type === "password" ? tr("取消密钥更改") : tr("恢复默认值");
    reset.setAttribute("aria-label", row.querySelector("label").textContent + " · " + reset.title);
    reset.onclick = () => {
      assign(field, field.id==="cfg-agy-model" ? baseline.get(field) : field.dataset.default);
      validate(field);
      updateForm();
    };
    const hint = document.createElement("div");
    hint.className = "hint";
    hint.id = field.id + "-hint";
    field.setAttribute("aria-describedby", hint.id);
    row.append(reset, hint);
    if (field.hasAttribute("data-pairs")) {
      const editor = node("div", "", "kv-editor");
      const list = node("div", "", "kv-list");
      const actions = node("div", "", "kv-actions");
      const addBtn = node("button", "＋ " + (field.dataset.kvAdd || tr("添加一项")), "kv-add chip");
      addBtn.type = "button";
      actions.append(addBtn);
      editor.append(list, actions);
      row.append(editor);
      renderKVEditor(field);
    }
    if (field.hasAttribute("data-list")) {
      if (field.hasAttribute("data-chat-picker")) {
        const quickWrap = node("div", "", "chat-quick-wrap");
        const quickSel = node("select", "", "chat-quick-select");
        quickSel.setAttribute("aria-label", row.querySelector("label").textContent + tr(" · 从已有会话添加"));
        quickSel.onchange = () => {
          const picked = quickSel.value;
          if (!picked || field.disabled) return;
          const items = listItems(field);
          if (!items.includes(picked)) {
            items.push(picked);
            field.value = items.join(", ");
            field.dispatchEvent(new Event("input"));
          }
          quickSel.value = "";
        };
        quickWrap.append(quickSel);
        const manual = node("details");
        manual.append(node("summary",tr("手动填写 ID")),field);
        row.append(quickWrap,manual);
      }
      const tags = document.createElement("div");
      tags.className = "tags";
      row.append(tags);
      field.onpaste = e => {
        const text = e.clipboardData?.getData("text");
        if (!text?.includes("\n")) return;
        e.preventDefault();
        field.setRangeText(text.replace(/\r?\n/g, ", "), field.selectionStart, field.selectionEnd, "end");
        field.dispatchEvent(new Event("input"));
      };
    }
    field.oninput = () => {
      validate(field);
      updateForm();
    };
  }
  syncModelControls();
  syncChatPickers();
  $("discard").onclick = () => {
    for (const [field, v] of baseline) {
      assign(field, v);
      validate(field);
    }
    updateForm();
  };
  window.addEventListener("beforeunload", e => {
    if (!dirty().length) return;
    e.preventDefault();
    e.returnValue = true;
  });

  function setOwner(id) {
    owner = id || "";
    $("oc-binding").textContent = owner ? tr("已绑定管理员，仅支持本人私聊。")
      : tr("请在系统总览扫码登录，自动绑定扫码者为管理员。");
    if (channel.value === "weixinoc") updateRecipient();
  }

  function showPromptCatalog(templates, formats, tools) {
    const blocks = entries => Object.entries(entries).map(([key, text]) => '[' + key + ']\n' + text).join("\n\n");
    $("prompt-defaults").textContent = blocks(templates);
    $("prompt-formats").textContent = blocks(formats);
    $("prompt-tools").replaceChildren(...Object.entries(tools).map(([name, tool]) => {
      const item = node("details");
      item.append(node("summary", name), node("p", tool.description));
      if (tool.parameters) item.append(node("pre", blocks(tool.parameters)));
      return item;
    }));
  }

  function populate({config, secrets, builtinCommands = [], promptDefaults = {}, promptFormats = {}, promptTools = {}}) {
    showPromptCatalog(promptDefaults, promptFormats, promptTools);
    $("cfg-persona-prompt").dataset.default = promptDefaults.persona || "";
    builtinNames.clear();
    $("builtin-commands").replaceChildren(...builtinCommands.map(command => {
      builtinNames.add(command.name);
      const item = node("li");
      const usage = [command.name, tr(command.argument)].filter(Boolean).join(" ");
      item.append(node("code", usage), node("span", tr(command.description)),
        node("small", command.adminOnly ? tr("仅管理员") : tr("已准入用户")));
      return item;
    }));
    $("account-user").textContent=config.webui.admin_username;
    $("password-notice").hidden=!!secrets?.webui_password;
    config.access.group_scope ||= config.access.group_whitelist?.length ? "selected" : "all";
    const access = config.access;
    if (access.group_mode === "disabled") access.group_scope = "disabled";
    if (access.group_mode === "probability") access.probability_reply.enabled = true;
    access.probability_reply.probability = Number((access.probability_reply.probability * 100).toPrecision(12));
    $("saved-scope").textContent = tr("私聊 · ")+(access.dm_mode==="open"?tr("所有好友"):access.dm_mode==="disabled"?tr("仅管理员"):tr("管理员和 ")+(access.dm_whitelist||[]).length+tr(" 位好友"))+
      tr("　群聊 · ")+(access.group_scope==="disabled"?(english ? "Off" : "关闭"):access.group_scope==="all"?tr("所有群"):tr("仅 ")+(access.group_whitelist||[]).length+tr(" 个指定群"))+
      tr("　主动接话 · ")+(access.group_scope!=="disabled"&&access.probability_reply.enabled?tr("开启"):(english ? "Off" : "关闭"));
    renderPresets(config.pipeline.presets);
    if ($("preset-editor").hidden) assign($("cfg-presets"),config.pipeline.presets);
    const ids = config.admins?.weixinoc_ids;
    setOwner(ids?.length === 1 ? ids[0] : "");
    $("model").textContent = config.runtime.agy.default_model || "—";
    $("concurrency").textContent = config.runtime.global_concurrency;
    for (const field of fields) {
      const v = field.dataset.path.split(".").reduce((obj, key) => obj?.[key], config);
      if (field.type === "password") {
        const key = field.dataset.secret || field.dataset.path.split(".")[1] + "_api_key";
        if (["cfg-tts-api-key", "cfg-emb-key"].includes(field.id))
          field.dataset.savedKey = String(Boolean(secrets?.[key]));
        field.placeholder = secrets?.[key] ? tr("已配置，留空保持不变") : tr("未配置");
        field.value = "";
      } else assign(field, v ?? field.dataset.default);
      baseline.set(field, value(field));
      validate(field);
    }
  }

  async function readConfig() {
    if (reading || saving || dirty().length) return;
    reading = true;
    updateForm();
    try {
      const data = await api("/api/config");
      if (!dirty().length) populate(data);
    } catch (err) {
      $("changes").textContent = tr("加载失败，请重新进入 Agent 设置");
      showToast(err.message, true);
    } finally {
      reading = false;
      if (baseline.size) updateForm();
    }
  }

  form.noValidate = true;
  form.onsubmit = async e => {
    e.preventDefault();
    const changes = dirty();
    if (!changes.length || saving || reading) return;
    const invalid = fields.find(f => !f.validity.valid);
    if (invalid) {
      selectGroup(groups.indexOf(invalid.closest("section")));
      if (invalid.hidden || invalid.type === "hidden") {
        invalid.closest(".row")?.scrollIntoView({ behavior: "smooth", block: "center" });
        showToast(invalid.validationMessage || tr("请检查标红的配置项"), true);
      } else {
        invalid.reportValidity();
      }
      return;
    }
    if (changes.includes($("cfg-agy-model")) && !liveModels.some(m=>(m.ID||m.id)===$("cfg-agy-model").value)) return showToast(tr("请刷新后选择可用模型"),true);
    if (changes.includes($("cfg-admin-native")) && !confirm(tr("管理员可在私聊和已允许的群聊中执行服务器命令。移除后将失去该权限。确认保存管理员名单？"))) return;
    if (changes.some(f=>f.dataset.path.startsWith("access.")) && !confirm($("scope-summary").textContent + tr("。确认修改回复规则？"))) return;
    saving = true;
    updateForm();
    try {
      // The endpoint replaces the full configuration. Preserve unrelated channel changes.
      const data = await api("/api/config");
      for (const field of changes) {
        const path = field.dataset.path.split(".");
        const key = path.pop();
        const obj = path.reduce((o, k) => o[k], data.config);
        if (field.id === "cfg-group-scope") {
          if (field.value !== "disabled") obj[key] = field.value;
          obj.group_mode = field.value === "disabled" ? "disabled" : "mention_or_prefix";
          obj.probability_reply.enabled = $("cfg-prob-enabled").checked;
        } else if (field.id === "cfg-prob-enabled") {
          if (data.config.access.group_mode === "probability") data.config.access.group_mode = "mention_or_prefix";
          obj[key] = field.checked;
        } else if (field.id === "cfg-prob-value") obj[key] = field.valueAsNumber / 100;
        else if (field.hasAttribute("data-pairs")) obj[key] = readPairs(field);
        else if (field.hasAttribute("data-list")) obj[key] = listItems(field);
        else if (field.dataset.unit) obj[key] = (field.valueAsNumber * Number(field.dataset.unit)).toFixed(9) + "s";
        else if (field.type === "number") obj[key] = field.valueAsNumber;
        else if (field.hasAttribute("data-duration")) obj[key] = field.value.trim();
        else obj[key] = value(field);
      }
      await api("/api/config", { method: "PUT", body: JSON.stringify({ config: data.config }) });
      populate(data);
      clearPromptPreview();
      showToast(tr("配置已保存"));
      await loadOverview();
    } catch (err) {
      showToast(err.message, true);
    } finally {
      saving = false;
      updateForm();
    }
    if (!dirty().length) await readConfig();
  };

  api("/api/auth/me").then(showApp).catch(showLogin);
})();
