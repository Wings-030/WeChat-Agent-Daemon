// Usage is loaded only while this panel is active. All IDs and model names
// are untrusted text. No transcript bodies are requested by this page.
window.usagePanel = ({$, node, api, ensureChatCache, getChats}) => {
  const {english, language, tr} = window.wxLocale;
  const form = $("u-filters");
  const label = (zh,en) => english ? en : zh;
  const names = {
    dm:"私聊",group:"群聊",proactive:"主动发言",draft:"草稿",scheduled:"定时任务",learning:"记忆学习",sticker:"表情分析",
    ephemeral:"一次性会话",persistent:"持久会话",success:"成功",failed:"失败",cancelled:"已取消",timeout:"超时",
    reported:"上游报告",partial:"部分数据",matched:"已核对",mismatch:"计数不一致",missing:"未报告",derived:"日志推算"
  };
  const name = x => Object.hasOwn(names,x) ? tr(names[x]) : x || "—";
  const num = v => v == null ? "—" : Math.round(v).toLocaleString(language);
  const pct = v => v == null ? "—" : (100*v).toFixed(1)+"%";
  const duration = v => v == null ? "—" : (v/1000).toFixed(2)+" s";
  const date = d => d.toISOString().slice(0,10);
  function shift(day, n) {
    const d = new Date(day+"T00:00:00Z");
    d.setUTCDate(d.getUTCDate()+n);
    return date(d);
  }
  const series = [["inputTokens","输入","#4285c9"],["outputTokens","输出","#229865"],
    ["cachedReadTokens","缓存读取","#9871d3"],["cachedWriteTokens","缓存写入","#de8a32"]];
  const total = "totalTokens";
  const stamp = r => new Date(r.Started).toLocaleString(language,{hour12:false});
  const chatName = (channel,id) => getChats().find(c=>c.channel===channel && c.chatId===id)?.name || id || "—";
  const empty = () => node("p",tr("暂无用量记录"));
  let request=0, active=false, today, settings, applied, trend=[], heat=[], rank=[], page=[], next=0;
  let sort="totalTokens", direction=-1, detailRequest=0;
  const fetchRows = (op,q={}) => api("/api/usage/"+op+"?"+new URLSearchParams(q));
  function options(id,keys){
    $(id).replaceChildren(new Option(tr("全部"),""),...keys.filter(Boolean).map(k=>new Option(name(k),k)));
  }
  function preset(){
    const value=$("u-range").value;
    if(value==="custom" || !today) return;
    $("u-to").value=value==="yesterday"?shift(today,-1):today;
    $("u-from").value=value==="month"?today.slice(0,8)+"01":value==="yesterday"?$("u-to").value:shift(today,1-Number(value));
    $("u-unit").value=["1","yesterday"].includes(value)?"hour":"day";
  }
  function showStats(id,pairs){
    $(id).replaceChildren(...pairs.map(([k,v,sub])=>{
      const d=node("div");
      d.append(node("dt",tr(k)),node("dd",v==null||v===""?"—":String(v)));
      if(sub)d.append(node("p",sub));
      return d;
    }));
  }
  function summary(r={},prev={}){
    const delta = (k) => prev[k]>0 && r[k]!=null ?
      label("较上期 ","vs prior ")+(r[k]>=prev[k]?"+":"")+pct(r[k]/prev[k]-1) : "";
    showStats("u-summary",[
      ["总 Token",num(r[total]),delta(total)],["业务调用",num(r.Calls??0),delta("Calls")],
      ["模型响应步骤",num(r.Steps)],["平均消耗",num(r.Average)],
      ...series.map(([k,l])=>[l,num(r[k])]),
      ["缓存命中率",pct(r.HitRate)],["会话复用率",pct(r.ReuseRate)],["报告覆盖率",pct(r.Coverage)],
      ["平均耗时",duration(r.AverageMS)],["工具调用",num(r.Tools)],["成功率",pct(r.SuccessRate)]
    ]);
  }
  function dayView(day){
    $("u-range").value="custom";
    $("u-from").value=$("u-to").value=day;
    $("u-unit").value=day>=shift(today,-settings.DetailDays)?"hour":"day";
    refresh();
  }
  function svg(tag,props){
    const el=document.createElementNS("http://www.w3.org/2000/svg",tag);
    for(const [k,v] of Object.entries(props))el.setAttribute(k,v);
    return el;
  }
  function drawTrend(){
    const host=$("u-trend");
    host.replaceChildren();
    if(!trend.length){host.append(empty());return;}
    const lines=$("u-shape").value==="line";
    const keys=series.filter(([k])=>$("u-"+k).checked);
    const width=Math.max(host.clientWidth,560,trend.length*13);
    const graph=svg("svg",{width,height:220,role:"group","aria-label":tr("用量趋势")});
    const plot=width-84, dx=plot/trend.length;
    const peak=Math.max(1,...trend.map(r=>keys.reduce((v,[k])=>lines?Math.max(v,r[k]||0):v+(r[k]||0),0)));
    const y=v=>184-160*v/peak;
    const text=(x,y,s,align="start")=>{
      const el=svg("text",{x,y,"text-anchor":align,fill:"currentColor"});
      el.textContent=s; graph.append(el);
    };
    for(const ratio of [0,0.5,1]){
      const h=y(peak*ratio);
      graph.append(svg("line",{x1:70,y1:h,x2:width-10,y2:h,stroke:"var(--line)"}));
      text(63,h+4,Intl.NumberFormat(language,{notation:"compact"}).format(peak*ratio),"end");
    }
    const paths=new Map();
    trend.forEach((r,i)=>{
      const x=70+(i+.5)*dx;
      const g=svg("g",{});
      let stack=0;
      for(const [k,,color] of keys){
        if(r[k]==null){paths.delete(k);continue;}
        if(lines){
          if(paths.has(k)) g.append(svg("line",{x1:x-dx,y1:paths.get(k),x2:x,y2:y(r[k]),stroke:color,"stroke-width":2}));
          g.append(svg("circle",{cx:x,cy:y(r[k]),r:3,fill:color}));
          paths.set(k,y(r[k]));
        }else{
          const w=Math.min(54,dx*.72);
          g.append(svg("rect",{x:x-w/2,y:y(stack+r[k]),width:w,height:160*r[k]/peak,fill:color}));
          stack+=r[k];
        }
      }
      const tip=[r.Key,tr("总计")+" "+num(r.totalTokens),...keys.map(([k,l])=>tr(l)+" "+num(r[k]))].join(" · ");
      const hit=svg("rect",{x:x-dx/2,y:12,width:dx,height:176,fill:"transparent","aria-label":tip,tabindex:0});
      const title=svg("title",{});title.textContent=tip;hit.append(title);
      if(r.Key.length>=10){
        hit.setAttribute("role","button");hit.style.cursor="pointer";
        hit.onclick=()=>dayView(r.Key.slice(0,10));
        hit.onkeydown=e=>{if(e.key==="Enter")hit.onclick();};
      }
      g.append(hit);graph.append(g);
      if(i%Math.ceil(88/dx)===0)text(Math.min(x,width-45),207,r.Key.length>10?r.Key.slice(5):r.Key,"middle");
    });
    host.append(graph);
  }
  for(const [k,l,color] of series){
    const item=node("label"),box=node("input");
    box.type="checkbox";box.id="u-"+k;box.checked=true;box.style.accentColor=color;
    box.onchange=drawTrend;item.append(box,tr(l));$("u-legend").append(item);
  }
  function drawHeat(){
    const host=$("u-heat"),year=$("u-year").value;
    const metric=$("u-intensity").value;
    const map=new Map(heat.map(r=>[r.Key,r[metric]]));
    const available=heat.filter(r=>r[metric]!=null);
    const peak=Math.max(1,...available.map(r=>r[metric]));
    const start=year+"-01-01";
    const offset=(new Date(start).getUTCDay()+6)%7;
    host.replaceChildren();
    for(let day=start,i=offset;day.startsWith(year+"-");day=shift(day,1),i++){
      const v=map.get(day),col=1+Math.floor(i/7);
      if(day.endsWith("-01")){
        const month=node("span",day.slice(5,7));month.style.gridArea="1 / "+col;host.append(month);
      }
      const cell=node("button");
      cell.style.gridArea=(i%7+2)+" / "+col;
      cell.title=day+" · "+(map.has(day)?num(v):tr("暂无用量记录"));
      cell.setAttribute("aria-label",cell.title);
      cell.disabled=day>today;
      if(v>0)cell.style.background="color-mix(in srgb,var(--ok) "+Math.round(20+80*Math.sqrt(v/peak))+"%,var(--wash))";
      cell.onclick=()=>dayView(day);host.append(cell);
    }
    $("u-scale").textContent=label("颜色越深用量越高 · 点击查看当天 · 峰值 ","Darker means higher usage · Select a day · Peak ")+(available.length?num(Math.max(...available.map(r=>r[metric]))):"—");
  }
  function action(text,fn){
    const b=node("button",text);b.onclick=fn;return b;
  }
  function table(host,columns,rows,sortable=false){
    host.replaceChildren();
    if(!rows.length){host.append(empty());return;}
    const el=node("table"),head=el.createTHead().insertRow(),body=el.createTBody();
    for(const [title,,key] of columns){
      const th=node("th");
      if(sortable&&key){
        th.append(action(tr(title)+(key===sort?(direction===1?" ↑":" ↓"):""),()=>{
          direction=sort===key?-direction:-1;sort=key;drawRank();
        }));
      }else th.textContent=tr(title);
      head.append(th);
    }
    for(const r of rows){
      const row=body.insertRow();
      for(const [,fn] of columns)row.insertCell().append(fn(r));
    }
    host.append(el);
  }
  const counterCols=series.map(([k,l])=>[l,r=>num(r[k]),k]);
  function drawRank(){
    const dim=$("u-dimension").value;
    const chat=["dm","group"].includes(dim);
    const sum=rank.reduce((v,r)=>v+(r[total]||0),0);
    const sorted=[...rank].sort((a,b)=>direction*((a[sort]??-1)-(b[sort]??-1)));
    function target(r){
      const value=chat?chatName(r.Channel,r.Key):name(r.Key);
      const b=action(value,()=>{
        const key=chat?"chat_id":dim==="task"?"task_id":dim==="mode"?"session_mode":dim;
        form.elements.namedItem(key).value=r.Key;
        if(chat||dim==="task"){
          form.elements.account.value=r.Account;
          form.elements.channel.value=r.Channel;
        }
        refresh();
      });
      b.title=[r.Channel,r.Account,r.Key].filter(Boolean).join(" / ");
      b.disabled=!r.Key;
      return b;
    }
    table($("u-ranking"),[
      ["主体",target],["总 Token",r=>num(r[total]),total],["占比",r=>pct(sum&&r[total]!=null?r[total]/sum:null)],
      ["业务调用",r=>num(r.Calls),"Calls"],["平均消耗",r=>num(r.Average),"Average"],["峰值",r=>num(r.Peak),"Peak"],
      ["缓存命中率",r=>pct(r.HitRate),"HitRate"],["平均耗时",r=>duration(r.AverageMS),"AverageMS"],
      ["模型响应步骤",r=>num(r.Steps),"Steps"],["工具调用",r=>num(r.Tools),"Tools"],
      ["成功率",r=>pct(r.SuccessRate),"SuccessRate"],["报告覆盖率",r=>pct(r.Coverage),"Coverage"],...counterCols
    ],sorted,true);
  }
  async function openDetail(id){
    const token=++detailRequest;
    try{
      const r=await fetchRows("turns/"+encodeURIComponent(id));
      if(token!==detailRequest)return;
      const body=$("u-body"),stats=node("dl","","u-grid"),steps=node("div","","u-scroll");
      stats.id="u-values";body.replaceChildren(stats,node("h3",tr("模型响应步骤")),steps);
      showStats(stats.id,[
        ["调用时间",stamp(r)],["调用标识",r.Trace],["模型",r.Model],["用途",name(r.Purpose)],
        ["渠道账号",[r.Channel,r.Account].filter(Boolean).join(" / ")],["聊天 ID",r.Chat],["任务 ID",r.Task],
        ["会话 ID",r.Session],["会话类型",name(r.Mode)],["复用",tr(r.Reused?"是":"否")],
        ["调用状态",name(r.Status)],["耗时",duration(r.Elapsed)],["工具调用",num(r.Tools)],["模型响应步骤",num(r.StepCount)],
        ["总 Token",num(r[total])],...series.map(([k,l])=>[l,num(r[k])]),["数据来源",r.Source],
        ["用量状态",name(r.Quality)],["ACP",num(r.Reported)],["步骤合计",num(r.StepTotal)]
      ]);
      table(steps,[["步骤",s=>num(s.Index)],["模型",s=>s.Model||"—"],...counterCols,["总计",s=>num(s[total])]],r.Steps||[]);
      $("u-detail").showModal();
    }catch(e){if(token===detailRequest)$("u-note").textContent=e.message;}
  }
  function drawPage(data){
    table($("u-turns"),[
      ["时间",r=>action(stamp(r),()=>openDetail(r.ID))],["用途",r=>name(r.Purpose)],
      ["主体",r=>chatName(r.Channel,r.Chat)],["模型",r=>r.Model||"—"],["总 Token",r=>num(r[total])],
      ["步骤",r=>num(r.StepCount)],["耗时",r=>duration(r.Elapsed)],["状态",r=>name(r.Status)],
      ["用量状态",r=>name(r.Quality)],["会话类型",r=>name(r.Mode)],...counterCols
    ],data.rows);
    next=data.next;
    $("u-prev").disabled=!page.length;
    $("u-next").disabled=!next;
    $("u-page").textContent=label("第 "+(page.length+1)+" 页","Page "+(page.length+1));
  }
  async function changePage(cursors){
    const token=++request;
    try{
      const data=await fetchRows("turns",cursors.length?{...applied,cursor:cursors.at(-1)}:applied);
      if(token!==request)return;
      page=cursors;drawPage(data);
    }catch(e){if(token===request)$("u-note").textContent=e.message;}
  }
  function filters(){
    return Object.fromEntries([...new FormData(form)].filter(([,v])=>v));
  }
  async function refresh(){
    if(!active||!today||!form.reportValidity())return;
    const token=++request,q=filters();
    $("u-note").textContent=label("正在查询…","Loading…");
    $("u-export").disabled=true;
    $("u-data").hidden=true;
    const granularity=$("u-unit").value;
    const dim=$("u-dimension").value,year=$("u-year").value;
    const group=["dm","group"].includes(dim)?{group_by:"chat",chat_type:dim}:{group_by:dim};
    if(granularity==="hour" && (q.from<shift(today,-settings.DetailDays) || q.from<shift(q.to,-30))){
      $("u-unit").value="day";
      return refresh();
    }
    const span=(Date.parse(q.to)-Date.parse(q.from))/86400000+1;
    if(span<1||span>3652){$("u-note").textContent=tr("无效的统计条件");return;}
    try{
      const [info,prev,curve,annual,ranking,history]=await Promise.all([
        fetchRows("summary",q),fetchRows("summary",{...q,from:shift(q.from,-span),to:shift(q.from,-1)}),
        fetchRows("trend",{...q,granularity}),fetchRows("heatmap",{...q,from:year+"-01-01",to:year+"-12-31"}),
        fetchRows("breakdown",{...q,...group}),fetchRows("turns",q)
      ]);
      if(token!==request)return;
      applied=q;page=[];rank=ranking.rows;heat=annual.rows;
      const byKey=new Map(curve.rows.map(r=>[r.Key,r]));
      trend=[];
      if(curve.rows.length){
        for(let d=q.from;d<=q.to;d=shift(d,1)){
          if(granularity==="month" && d!==q.from && !d.endsWith("-01"))continue;
          for(let i=0;i<(granularity==="hour"?24:1);i++){
            const Key=granularity==="month"?d.slice(0,7):granularity==="day"?d:d+" "+String(i).padStart(2,"0");
            trend.push(byKey.get(Key)||{Key});
          }
        }
      }
      $("u-data").hidden=false;
      $("u-export").disabled=false;
      $("u-note").textContent=(!settings.Enabled?label("采集已关闭 · ","Collection off · "):"")+
        label("日期按服务器时间 UTC","Dates in server time UTC")+info.offset+
        label(" · 明细时间按浏览器显示 · — 表示未知或数据不全 · 缓存命中率仅在口径完整时显示",
          " · Local turn timestamps · — means unavailable · Cache hit rate requires complete counters");
      $("u-retention").textContent=label("明细 "+settings.DetailDays+" 天 · 步骤 "+settings.StepDays+" 天",
        "Turns "+settings.DetailDays+" days · Steps "+settings.StepDays+" days");
      summary(info.rows[0],prev.rows[0]);drawTrend();drawHeat();drawRank();drawPage(history);
    }catch(e){if(token===request)$("u-note").textContent=e.message;}
  }
  async function load(){
    active=true;
    $("u-unit").value="day";
    const token=++request;
    $("u-export").disabled=true;
    $("u-note").textContent=label("正在查询…","Loading…");
    try{
      const info=await fetchRows("summary");
      if(token!==request)return;
      const [models,uses,channels]=await Promise.all(["model","purpose","channel"].map(
        group_by=>fetchRows("breakdown",{group_by,from:shift(info.today,-3650),to:info.today})));
      if(token!==request)return;
      today=info.today;settings=info.settings||{Enabled:true,StepDays:30,DetailDays:90};
      options("u-model",models.rows.map(r=>r.Key));
      options("u-purpose",uses.rows.map(r=>r.Key));
      options("u-channel",channels.rows.map(r=>r.Key));
      options("u-state",["success","failed","cancelled","timeout"]);
      const year=Number(today.slice(0,4));
      $("u-year").replaceChildren(...Array.from({length:10},(_,i)=>new Option(year-i,year-i)));
      preset();refresh();
      ensureChatCache().then(()=>{if(active&&rank.length)drawRank();});
    }catch(e){if(token===request)$("u-note").textContent=e.message;}
  }
  document.addEventListener("visibilitychange",()=>{
    if(active&&!document.hidden&&applied&&!page.length&&!$("u-detail").open&&
        JSON.stringify(filters())===JSON.stringify(applied)) refresh();
  });
  function clear(){
    active=false;request++;detailRequest++;
    $("u-detail").close();form.reset();$("u-data").hidden=true;
    for(const id of ["summary","note","turns","ranking","body","heat","trend","model","purpose","channel","year"])$("u-"+id).replaceChildren();
    trend=[];heat=[];rank=[];page=[];applied=null;today=null;
  }
  form.onsubmit=e=>{e.preventDefault();refresh();};
  $("u-from").onchange=$("u-to").onchange=()=>{$("u-range").value="custom";};
  $("u-range").onchange=()=>{preset();if($("u-range").value!=="custom")refresh();};
  $("u-reset").onclick=()=>{form.reset();preset();refresh();};
  $("u-unit").onchange=$("u-dimension").onchange=$("u-year").onchange=$("u-refresh").onclick=refresh;
  $("u-intensity").onchange=drawHeat;
  $("u-shape").onchange=drawTrend;
  $("u-next").onclick=()=>changePage([...page,next]);
  $("u-prev").onclick=()=>changePage(page.slice(0,-1));
  $("u-close").onclick=()=>$("u-detail").close();
  $("u-export").onclick=()=>{if(applied)location.assign("/api/usage/export?"+new URLSearchParams(applied));};
  return {load,clear};
};
