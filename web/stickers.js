// All requests stay bound to the account and page generation in native.js.
window.stickerPanel = async ({view, panel, preview, call, mutate, load, node, button, input, row, toast, modelPicker, modelLabel, policyTarget, pickNative, chatNameByID}) => {
  const {tr, language, english} = window.wxLocale;
  const label=name=>english?({"开心":"Joy","亲密":"Affection","悲伤":"Sadness","生气":"Anger","惊讶":"Surprise","搞怪":"Silliness","日常":"Everyday","其他":"Other"}[name]||name):name;
  const refreshWarning=english?"Reanalyze images? New manual edits are protected. Older annotations with no edit history may be replaced.":"重新识图会保留新版记录的手动修改。旧版没有编辑记录的标注可能被覆盖。";
  const jobName=j=>j.Kind==="embed"?(english?"Embedding":"向量化"):tr("识图");
  const jobState=j=>j.State==="failed"?(english?"Failed":"失败")+" · "+j.Reason:(english?"Queued":"排队中");
  if (view==="sticker_settings") {
    const {settings,jobs,total,described,vectors,legacy,frequent,embeddingReady,embeddingModel}=await call("sticker_settings");
    const waiting=(jobs||[]).filter(j=>j.State==="waiting").length;
    const failed=(jobs||[]).filter(j=>j.State==="failed").length;
    const wall=node("div","","frequent-wall");
    for (const x of frequent||[]) {
      const card=node("div","","frequent-card"), thumb=node("div","","frequent-thumb"), caption=x.Caption||x.Category||tr("未命名表情");
      card.title=caption+tr(" · 最近 ")+settings.Days+tr(" 天累计出现 ")+x.Total+tr(" 次");
      card.append(thumb,node("strong",caption),node("small",tr("最近 ")+settings.Days+tr(" 天 ")+x.Total+tr(" 次")));
      call("sticker_preview",{id:x.ID}).then(img=>{
        if (thumb.isConnected) thumb.replaceChildren(img);
      },()=>{ if (thumb.isConnected) thumb.textContent=tr("无法预览"); });
      wall.append(card);
    }
    if (!(frequent||[]).length) wall.append(node("p",tr("最近 ")+settings.Days+tr(" 天内，当前收藏中没有达到门槛的表情。")));
    panel.append(node("h2",tr("高频收藏（最多显示 24 个）")),
      node("p",settings.AutoSave?tr("最近 ")+settings.Days+tr(" 天内达到自动收藏门槛、并且已经进入收藏的表情。"):tr("自动收藏目前关闭；可在下方「高级规则」里开启。最近 ")+settings.Days+tr(" 天内达到门槛且仍在收藏中的表情如下。")),
      wall);

    const model=settings.Model||"", modelReady=Boolean(model);
    const modelLine=node("p",modelReady?tr("识图模型：已配置（")+(typeof modelLabel==="function"?modelLabel(model):model)+tr("）"):tr("识图模型：未设置"));
    const embeddingLine=node("p",embeddingReady?tr("向量服务：已配置（")+embeddingModel+tr("）"):tr("向量服务：未配置（请到「Agent 设置 → 模型与服务」启用 Embedding）"));
    const progress=node("p",(english ? `Saved ${total} · Described ${described} · Searchable ${vectors} · Queued ${waiting} · Failed ${failed}` : `收藏 ${total} · 有描述 ${described} · 可按意思搜索 ${vectors} · 排队 ${waiting} · 失败 ${failed}`));
    const enqueue=(message,scope)=>confirm(scope+tr("。图片将交给 agy 识图，描述将发送至向量服务，可能产生费用。继续吗？")) && mutate("analysis",{message});
    const analyze=button(tr("一键分析"),()=>enqueue("all",tr("补齐当前收藏缺失的描述和向量，跳过失败项")));
    const retry=button(tr("重试失败项"),()=>enqueue("retry",tr("仅重试失败任务（")+failed+tr(" 项）")));
    const blockers=[];
    if (preview) blockers.push(tr("本地预览不运行后台分析"));
    if (settings.Paused) blockers.push(tr("分析已暂停，请到高级规则里恢复"));
    if (!modelReady) blockers.push(tr("请先在高级规则里选择识图模型"));
    const refresh=button(english?"Reanalyze all":"全部重新识图",()=>enqueue("refresh",refreshWarning));
    refresh.disabled=preview||settings.Paused||!modelReady||waiting>0||!total;
    if (blockers.length) analyze.disabled=true;
    const analysis=node("div","","sticker-analysis");
    retry.disabled=preview||settings.Paused||!failed;
    const pending=(jobs||[]).filter(j=>j.State==="waiting");
    const describe=pending.filter(j=>j.Kind==="describe").length;
    const breakdown=node("small",english?"Queued for analysis "+describe+" · Embedding "+(waiting-describe):"待识图 "+describe+" · 待向量化 "+(waiting-describe));
    if (!embeddingReady) analysis.append(node("p",english?"Embeddings unavailable. Image analysis can still run.":"向量服务未就绪，仍可单独识图。"));
    analysis.append(node("h2",tr("分析")), progress,breakdown, row(analyze,retry,refresh,button(tr("刷新"),load)),
      node("small",blockers.length?blockers.join("；"):tr("首次同步建立基线。自动分析只处理新增收藏，失败或超时后需手动重试。")));
    const oldCount=Object.keys(legacy||{}).length;
    if (oldCount) analysis.append(node("small",english?oldCount+" older vectors remain searchable. Analyze to update vectors or reanalyze all to refresh categories.":oldCount+" 张旧向量仍可搜索。点「一键分析」更新向量，点「全部重新识图」重新分类。"));
    if (failed) {
      const failures=node("details");
      failures.append(node("summary",english?"Failure details":"失败详情"));
      for (const job of jobs.filter(j=>j.State==="failed")) failures.append(row(node("code",job.ID),node("span",jobName(job)+" · "+jobState(job))));
      analysis.append(failures);
    }
    panel.append(analysis);

    const fields={}, advanced=node("details","","sticker-advanced");
    advanced.append(node("summary",tr("高级规则")),modelLine,embeddingLine);
    panel.append(node("p",tr("在「我的收藏」点开图片，可勾选或取消「不自动收藏」并保存标注。")));
    if (preview) advanced.append(node("p",tr("本地预览：只展示示例数据，后台任务不会运行。"),"sticker-advanced-note"));
    for (const [k,title] of Object.entries({AutoSave:tr("启用自动收藏"),Days:tr("统计最近几天"),Global:tr("累计出现多少次自动收藏（私聊和群聊合计）"),Daily:tr("每天最多自动收藏几个"),AutoAnalyze:tr("仅自动分析新增收藏（历史收藏请点「一键分析」）"),Paused:tr("暂停 AI 分析"),Model:tr("识图模型"),Concurrency:tr("同时分析几个表情（1–3）")})) {
      if (k==="Model" && typeof modelPicker==="function") {
        const el=node("input"); el.type="hidden";
        const picker=modelPicker(settings[k]||"",id=>{el.value=id;});
        el.value=settings[k]||"";
        fields[k]=el;
        advanced.append(row(node("strong",title),picker,el));
        continue;
      }
      const el=input(title,settings[k]);
      if (typeof settings[k]==="boolean") {el.type="checkbox";el.checked=settings[k];}
      fields[k]=el; (k==="Concurrency"?advanced:panel).append(row(node("strong",title),el));
    }
    panel.append(advanced,button(tr("保存规则"),()=>{
      for (const [k,el] of Object.entries(fields)) settings[k]=el.type==="checkbox"?el.checked:k==="Model"?el.value:Number(el.value);
      return mutate("save_sticker_settings",{data:settings});
    }));

    return;
  }
  if (view === "policy") {
    const chat=input(tr("会话 ID，留空设置全局"),policyTarget), editor=node("div");

    let readVersion=0;
    const labels={true:tr("允许"),false:english ? "Off" : tr("关闭"),exact:tr("精确"),semantic:tr("语义"),category:tr("分类随机"),random:tr("完全随机"),mixed:tr("混合"),low:tr("偶尔"),normal:tr("适中"),high:tr("经常")};
    async function read() {
      const version=++readVersion, id=chat.value.trim(), {effective,local,categories}=await call("policy",{id});
      if (version!==readVersion || chat.value.trim()!==id) return;
      const advanced=node("details");
      advanced.append(node("summary",english?"Cooldown and recent stickers":"冷却与近期去重"));
      editor.replaceChildren(node("h2",id?chatNameByID(id):tr("全局默认")),node("p",tr("Agent 根据语境决定是否发送表情。")));

      const controls={};
      for (const [k,title,choices] of [
        ["Enabled",tr("允许发送"),["true","false"]],["Mode",tr("选图模式"),["exact","semantic","category","random","mixed"]],
        ["Tendency",tr("使用倾向"),["low","normal","high"]],
        ["Limit",tr("每次最多几张（1–5）")],["Cooldown",tr("冷却秒数")],["Recent",tr("近期去重条数")]]) {
        const el=choices?node("select"):input(tr("继承"));
        const source=id?tr("全局"):tr("系统默认");
        el.setAttribute("aria-label",title);
        if (choices) {
          el.add(new Option(tr("跟随")+source,""));
          for (const choice of choices) el.add(new Option(labels[choice],choice));
        }
        el.value=local[k]??"";
        controls[k]=el;
        const value=labels[effective[k]]||String(effective[k]??"")||tr("不限");
        const origin=local[k]!=null&&local[k]!==""?(id?tr("单独设置"):tr("全局")):source;
        (["Enabled","Mode","Tendency","Limit"].includes(k)?editor:advanced).append(row(node("strong",title),el,node("small",origin+" · "+value),button(tr("跟随")+source,()=>el.value="")));
      }
      const scope=node("select"), checks=node("div","","sticker-checks");
      const scopeTitle=english?"Allowed categories":"允许的分类";
      scope.setAttribute("aria-label",scopeTitle);
      scope.add(new Option(tr("跟随")+(id?tr("全局"):tr("系统默认")),"inherit"));
      scope.add(new Option(english?"All categories":"全部分类","all"));
      scope.add(new Option(english?"Selected categories":"指定分类","custom"));
      scope.value=local.Categories==null?"inherit":local.Categories.length?"custom":"all";
      for(const name of categories){
        const box=node("input"), option=node("label");
        box.type="checkbox"; box.value=name;
        box.checked=(local.Categories||effective.Categories||[]).includes(name);
        option.append(box,node("span",label(name))); checks.append(option);
      }
      scope.onchange=()=>{checks.hidden=scope.value!=="custom";};
      scope.onchange();
      const currently=(effective.Categories||[]).map(label).join(" · ")||tr("不限");
      editor.append(row(node("strong",scopeTitle),scope,node("small",(english?"Active · ":"当前生效 · ")+currently)),checks);
      editor.append(advanced);
      if (id) editor.append(button(tr("全部恢复跟随全局"),()=>{for(const el of Object.values(controls)) el.value=""; scope.value="inherit";scope.onchange();}));
      editor.append(button(tr("保存策略"),async()=>{
        if (chat.value.trim()!==id) throw Error(tr("请先加载该会话"));
        const data={};
        for (const [k,el] of Object.entries(controls)) {
          const v=el.value.trim();
          if (!v) continue;
          data[k]=k==="Enabled"?v==="true":["Mode","Tendency"].includes(k)?v:Number(v);
          if (typeof data[k]==="number"&&!Number.isInteger(data[k])) throw Error(tr("请输入整数"));
        }
        if(scope.value==="all") data.Categories=[];
        if(scope.value==="custom"){
          data.Categories=Array.from(checks.querySelectorAll("input:checked"),el=>el.value);
          if(!data.Categories.length) throw Error(english?"Select a category":"请至少勾选一个分类");
        }
        await mutate("save_policy",{id,data},read);
      }));
    }
    panel.append(row(chat,button(tr("加载偏好"),read),button(tr("全局默认"),()=>{return load();})),editor);
    pickNative(chat);
    await read();
    return;
  }
  if (view==="stickers") {
    const {items,revision:version}=await call("stickers");
    const query=input(tr("搜索分类、标签、描述")), count=node("small"), results=node("div","","sticker-wall"), pager=node("div","","sticker-pager");
    const {categories,totals,indexed,legacy,jobs,embeddingReady}=await call("sticker_settings");
    function categorySelect(value="") {
      const select=node("select");
      select.setAttribute("aria-label",tr("分类"));
      select.add(new Option(tr("未分类"),""));
      for(const name of categories) select.add(new Option(label(name),name));
      select.value=value;
      return select;
    }
    const category=categorySelect(), filters=node("div","","sticker-filters");
    let activeCategory="";
    const activeItems=items.filter(x=>!x.Removed);
    for(const name of ["",...categories]){
      const n=name?activeItems.filter(x=>x.Category===name).length:activeItems.length;
      const chip=button((name?label(name):(english?"All":"全部"))+" · "+n,()=>{
        activeCategory=name;
        for(const other of filters.children) other.setAttribute("aria-pressed",String(other===chip));
        draw();
      });
      chip.setAttribute("aria-pressed",String(!name));
      filters.append(chip);
    }
    const chosen=new Set(), summary=node("small");
    let selecting=false, observer=null, start=0;
    const apply=button(tr("设为该分类"),()=>{
      if (!chosen.size) { toast(tr("请先勾选要改分类的表情"),true); return; }
      const name=category.value.trim();
      if (!name) { toast(english?"Select a category":"请先选择分类",true); return; }
      if (!confirm(tr("将 ")+chosen.size+tr(" 个表情改为「")+name+tr("」？"))) return;
      return mutate("annotate",{message:"category",data:[...chosen].map(x=>({ID:x.ID,Category:name}))});
    });
    const batch=button(tr("批量改分类"),()=>setSelecting(!selecting)), batchHelp=node("small",tr("给选中的表情统一设置分类：勾选表情 → 选择分类 → 点「设为该分类」"),"sticker-batch-hint");
    const batchRow=row(batch,category,apply,summary);
    category.hidden=apply.hidden=summary.hidden=batchHelp.hidden=true;
    const previews=new Map(), pending=new Map();
    function loadPreview(id) {
      if (previews.has(id)) return Promise.resolve(previews.get(id));
      if (!pending.has(id)) pending.set(id, call("sticker_preview",{id}).then(img=>{
        previews.set(id,img); pending.delete(id); return img;
      },e=>{ pending.delete(id); throw e; }));
      return pending.get(id);
    }
    function fillPreview(slot,id) {
      loadPreview(id).then(img=>{
        if (slot.isConnected) slot.replaceChildren(img.cloneNode(true));
      },()=>{ if (slot.isConnected) slot.textContent=tr("无法预览"); });
    }
    function watchPreview(slot,id) {
      if (previews.has(id)) { slot.append(previews.get(id).cloneNode(true)); return; }
      if (!("IntersectionObserver" in window)) { fillPreview(slot,id); return; }
      if (!observer) observer=new IntersectionObserver(entries=>{
        for (const entry of entries) if (entry.isIntersecting) {
          observer.unobserve(entry.target);
          fillPreview(entry.target,entry.target.dataset.previewId);
        }
      },{rootMargin:"240px"});
      slot.dataset.previewId=id;
      observer.observe(slot);
    }
    function setSelecting(on) {
      selecting=on; chosen.clear();
      batch.textContent=on?tr("退出批量改分类"):tr("批量改分类");
      category.hidden=apply.hidden=summary.hidden=batchHelp.hidden=!on;
      refreshSelection(); draw();
    }
    function refreshSelection() { summary.textContent=tr("已选 ")+chosen.size+tr(" 个"); }
    function toggleChosen(x,checked,cell) {
      if (checked) chosen.add(x); else chosen.delete(x);
      cell.classList.toggle("selected",checked);
      refreshSelection();
    }
    function draw(at=0) {
      start=at;
      if (observer) { observer.disconnect(); observer=null; }
      const filtered=items.filter(x=>(!activeCategory||(!x.Removed&&x.Category===activeCategory))&&
        [label(x.Category),x.Category,x.Caption,x.Description,x.Tags,x.Scene,x.Text,x.Emotion].join(" ").toLowerCase().includes(query.value.trim().toLowerCase()));
      results.replaceChildren(); pager.replaceChildren();
      count.textContent=tr("共 ")+items.filter(x=>!x.Removed).length+tr(" 个收藏");
      const page=filtered.slice(start,start+20);
      for (const x of page) {
        const id=x.ID, status=x.Removed?tr("已移除"):x.Disabled?tr("停用"):x.Excluded?tr("不自动收藏"):"";
        const caption=[x.Caption||label(x.Category)||tr("未分类"),label(x.Category),status].filter((v,i,a)=>v&&a.indexOf(v)===i).join(" · ");
        const cell=node("div","","sticker-tile"+(x.Removed?" removed":"")+(x.Disabled?" disabled":"")+(x.Excluded?" excluded":""));
        const open=node("button","","sticker-open"), slot=node("span","","sticker-thumb");
        open.type="button"; open.title=caption; open.setAttribute("aria-label",caption);
        open.append(slot); watchPreview(slot,id);
        if (selecting) {
          const check=node("input","","sticker-check");
          check.type="checkbox"; check.checked=chosen.has(x);
          check.setAttribute("aria-label",tr("选择 ")+(x.Caption||x.Category||id));
          check.onchange=()=>toggleChosen(x,check.checked,cell);
          open.onclick=()=>{ check.checked=!check.checked; toggleChosen(x,check.checked,cell); };
          cell.classList.toggle("selected",chosen.has(x));
          cell.append(check);
        } else open.onclick=()=>openDetail(x);
        cell.prepend(open);
        results.append(cell);
      }
      if (!page.length) results.append(node("p",tr("暂无匹配的表情")));
      if (start) pager.append(button(tr("上一页"),()=>draw(start-20)));
      if (start+20<filtered.length) pager.append(button(tr("下一页"),()=>draw(start+20)));
    }
    function commit(dialog,action,args) {
      return mutate(action,args,()=>{ dialog.close(); return load(); });
    }
    function openDetail(x) {
      const id=x.ID, dialog=node("dialog","","sticker-detail");
      dialog.addEventListener("close",()=>dialog.remove());
      const image=node("div","","sticker-detail-image");
      if (previews.has(id)) image.append(previews.get(id).cloneNode(true)); else fillPreview(image,id);
      const fields={}, fieldRows=[];
      for (const [k,title] of Object.entries({Category:tr("分类"),Tags:tr("标签"),Description:tr("描述"),Emotion:tr("情绪"),Text:tr("图中文字"),Scene:tr("场景"),Weight:tr("权重 1–100")})) {
        const el=k==="Category"?categorySelect(x.Category):input(title,x[k]??""); fields[k]=el;
        fieldRows.push(row(node("strong",title),el));
      }
      for (const [k,title] of Object.entries({Disabled:tr("停用"),Excluded:tr("不自动收藏")})) {
        const el=node("input"); el.type="checkbox"; el.checked=!!x[k]; fields[k]=el;
        fieldRows.push(row(node("strong",title),el));
      }
      const status=x.Removed?tr("已移除"):x.Disabled?tr("停用"):x.Excluded?tr("不自动收藏"):tr("已收藏");
      const usage=totals[id], last=usage?.LastUsed?new Date(usage.LastUsed*1000).toLocaleString(language):(english?"Never":"暂无");
      const metrics=node("div","","sticker-metrics");
      metrics.append(node("small",english?"Sent "+(usage?.Sends||0)+" times · Last sent "+last:"累计发送 "+(usage?.Sends||0)+" 次 · 最近发送 "+last),
        node("small",[x.Description?(english?"Described":"已有描述"):(english?"Not analyzed":"待识图"),legacy?.[id]?(english?"Legacy vector":"旧向量可用"):indexed[id]?(english?"Indexed":"向量已更新"):(english?"Index missing or outdated":"向量缺失或待更新")].join(" · ")));
      for(const j of jobs||[]) if(j.ID===id) metrics.append(node("small",jobName(j)+" · "+jobState(j)));
      const actions=[row(button(tr("保存标注"),()=>{
        const data={ID:id};
        for (const [k,el] of Object.entries(fields)) data[k]=el.type==="checkbox"?el.checked:k==="Weight"?Number(el.value):el.value;
        return commit(dialog,"annotate",{data:[data]});
      }))];
      if (!x.Removed) {
        const active=items.filter(v=>!v.Removed), index=active.findIndex(v=>v.ID===id);
        const move=afterId=>commit(dialog,"sticker_move",{id,version,data:{afterId}});
        const order=[];
        if (index>0) {
          order.push(button(tr("置顶"),()=>move(null)));
          order.push(button(tr("上移"),()=>move(index>=2?active[index-2].ID:null)));
        }
        if (index>=0 && index<active.length-1) {
          order.push(button(tr("下移"),()=>move(active[index+1].ID)));
          order.push(button(tr("置底"),()=>move(active[active.length-1].ID)));
        }
        actions.push(
          row(button(x.Description?(english?"Reanalyze":"重新识图"):tr("识图"),()=> (!x.Description||confirm(refreshWarning)) && commit(dialog,"analysis",{id,message:"describe"})),
            button(tr("向量化描述"),()=>commit(dialog,"analysis",{id,message:"embed"})),
            button(tr("预览"),async()=>{
              const img=await call("sticker_preview",{id});
              previews.set(id,img); image.replaceChildren(img.cloneNode(true));
            })),
          row(button(tr("获取原图"),()=>commit(dialog,"sticker_download",{id}))),
          ...(order.length?[row(node("strong",tr("排序")),...order)]:[]),
          row(button(tr("删除收藏"),()=>confirm(tr("从微信收藏删除「")+(x.Caption||x.Category||id)+tr("」？"))&&commit(dialog,"sticker_delete",{id,version}))));
      }
      dialog.append(row(node("strong",x.Caption||x.Category||tr("未分类")),node("code",id),node("small",status),button(tr("关闭"),()=>dialog.close())),
        image,metrics,...fieldRows,...actions);
      panel.append(dialog);
      dialog.showModal();
    }
    const test=node("details","","sticker-search"), matches=node("div","","sticker-matches");
    const emotion=input(english?"Emotion, e.g. proud":"情绪，例如得意"),scene=input(english?"Scene or description":"场景，例如傲娇猫猫");
    emotion.maxLength=scene.maxLength=80;
    const reasons={emotion:tr("情绪"),scene:tr("场景"),keyword:english?"Keyword":"关键词",category:tr("分类"),vector:english?"Vector":"向量"};
    const states=english?{disabled:"Keywords only",missing:"No vectors",index_error:"Index unavailable",query_failed:"Embedding request failed",dimension_mismatch:"Dimension mismatch",ready:"Vectors available"}:
      {disabled:"仅关键词",missing:"暂无向量",index_error:"读取向量失败",query_failed:"向量请求失败",dimension_mismatch:"向量维度不匹配",ready:"向量可用"};
    const run=button(english?"Test search":"测试搜索",async()=>{
      if(!emotion.value.trim()&&!scene.value.trim()) throw Error(english?"Enter an emotion or scene":"请填写情绪或场景");
      matches.replaceChildren(node("small",english?"Searching…":"搜索中…"));
      let data;
      try { data=await call("sticker_search",{search:emotion.value,message:scene.value}); }
      catch(e){ matches.replaceChildren(); throw e; }
      const {Matches,Candidates,Threshold,VectorStatus}=data;
      const threshold=Threshold.toFixed(2);
      const summary=english?Candidates+" candidates · Threshold "+threshold:"候选 "+Candidates+" 张 · 门槛 "+threshold;
      matches.replaceChildren(node("small",summary+" · "+states[VectorStatus]));
      if(!Matches.some(m=>m.Eligible)) matches.append(node("strong",tr("暂无匹配的表情")));
      for(const m of Matches){
        const line=node("div","","sticker-match"), thumb=node("span","","sticker-thumb"), copy=node("div");
        const hits=(m.Reasons||[]).map(k=>reasons[k]);
        const score=(english?"Score ":"得分 ")+m.Score.toFixed(2);
        copy.append(node("strong",[score,label(m.Category),m.Emotion].filter(Boolean).join(" · ")),
          node("small",[m.Eligible?(english?"Eligible":"可选"):(english?"Below threshold":"未达门槛"),...hits].join(" · ")),
          node("span",m.Description));
        line.append(thumb,copy);matches.append(line);fillPreview(thumb,m.ID);
      }
    });
    test.append(node("summary",english?"Test semantic search":"语义搜索测试"),
      node("small",english?"Uses global categories. No message will be sent.":"按全局允许分类测试，不会向微信发送消息。"),
      node("small",preview||!embeddingReady?(english?"Local keyword matching only.":"当前仅使用本地关键词匹配。"):(english?"Test text goes to the configured embedding service.":"测试文字将发送给已配置的向量服务。")),
      row(emotion,scene,run),matches);
    panel.append(test);
    panel.append(row(button(tr("从微信同步"),()=>mutate("sticker_sync",{})),query,count),filters,batchRow,batchHelp,results,pager);
    query.oninput=()=>draw(); draw();
    return;
  }
};
