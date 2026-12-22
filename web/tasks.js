window.tasksPanel = ({$, all, node, adminPost, showToast, dateTime, fillChats, ensureChatCache, getChats}) => {
  const {tr, english} = window.wxLocale;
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
    const found = getChats().find(c => c.channel === channel && c.chatId === chat);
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
            for (const run of runs) history.append(node("p", dateTime.format(run.Started) + " · " + taskState[run.Status]));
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
      fillChats(sel,getChats());
      sel.onchange();
    }
    syncTaskTime();
    $("task-dialog").showModal();
    if(!t&&!getChats().length) {
      await ensureChatCache();
      if(!editing && !sel.value) fillChats(sel,getChats());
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
  return {clear: clearTasks, load: loadTasks};
};
