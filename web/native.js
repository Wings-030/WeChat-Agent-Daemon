window.nativePanel = ({post, node, stateLabel, actionLabel, pickNative, chatNameByID, toast, replySettings, history, memory, modelPicker, modelLabel}) => {
  const panel = document.getElementById("native-body");
  const status = document.getElementById("native-status");
  const section = document.getElementById("native-section");
  let generation = 0, policyTarget = "";
  const pages = [
    ["我的微信",["profile","个人资料"]],
    ["通讯录",["contacts","好友"],["labels","标签"],["requests","好友申请"]],
    ["表情包",["stickers","我的收藏"],["sticker_settings","自动收藏"],["policy","使用偏好"]],
    ["操作记录",["operations","操作记录"]]
  ];
  function pageTabs() {
    const current=pages.find(p=>p.slice(1).some(([id])=>id===section.value));
    const tab=(name,value,active)=>{
      const el=button(name,()=>{section.value=value; return load();});
      el.setAttribute("aria-pressed",String(active));
      el.classList.toggle("primary",active);
      return el;
    };
    document.getElementById("wx-categories").replaceChildren(...pages.map(p=>tab(p[0],p[1][0],p===current)));
    document.getElementById("wx-pages").replaceChildren(...(current.length>2?current.slice(1).map(([id,name])=>tab(name,id,id===section.value)):[]));
  }
  function clear() {
    generation++;
    panel.replaceChildren();
    status.textContent = "";
  }
  function button(label, action) {
    const b = node("button", label);
    b.type = "button";
    b.onclick = async () => {
      b.disabled = true;
      try { await action(); } catch (e) { toast(e.message, true); }
      finally { b.disabled = false; }
    };
    return b;
  }
  function input(label, value = "") {
    const el = node("input");
    el.value = value ?? "";
    el.placeholder = label;
    el.setAttribute("aria-label", label);
    return el;
  }
  function row(...children) {
    const box = node("div", "", "native-row");
    box.append(...children);
    return box;
  }
  function operationDetail(op) {
    const d=node("details");
    d.append(node("summary","详情"),node("code",op.action+" · "+(op.upstreamId || op.requestId)));
    return d;
  }
  function key() {
    return Array.from(crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2,"0")).join("");
  }
  async function load() {
    clear();
    const gen = generation;
    const view = section.value;
    pageTabs();
    try {
      const {account, preview, enabled} = await post("native", {action:"binding"});
      if (gen !== generation) return;
      status.textContent = preview ? "本地预览 · 只读示例" : enabled ? "当前账号 · " + account : "Native 渠道未启用";
      if (!preview && !enabled) return;
      async function call(action, args = {}) {
        if (gen !== generation) throw Error("页面已切换");
        const result = await post(args.upload ? "native/upload" : "native", {...args, account, action});
        if (gen !== generation) throw Error("页面已切换");
        if (result.image) {
          const img = node("img");
          img.src = "data:" + result.mime + ";base64," + result.image;
          img.alt = "微信图片";
          return img;
        }
        return result.operation || result.data;
      }
      async function mutate(action, args, done = load) {
        if (preview) throw Error("预览模式禁止提交");
        const requestId = key();
        let result = await call(action, {...args,requestId});
        // 从微信同步会顺带下载缺少的原图，可能要几十秒，多等一会儿。
        const maxPolls = action==="sticker_sync" ? 90 : 8;
        for (let i=0; i<maxPolls && ["queued","running","pending"].includes(result?.state); i++) {
          await new Promise(resolve => setTimeout(resolve, 700));
          result = await call("poll", {requestId});
        }
        if (action==="sticker_sync" && ["queued","running","pending"].includes(result?.state)) {
          toast("同步完成，原图还在下载，稍后刷新即可");
          await done(result);
          return;
        }
        if (action==="sticker_sync" && result?.state==="partial") {
          toast("同步完成，部分原图下载失败，可稍后再同步一次");
          await done(result);
          return;
        }
        if (result?.state && !["available","succeeded","accepted"].includes(result.state)) {
          throw Error("操作状态 " + result.state + "，请查看操作记录");
        }
        toast(result?.state==="accepted"?"微信渠道已受理":"操作已完成");
        await done(result);
      }
      if (view==="sticker_settings") {
        const {settings,jobs,total,described,vectors,frequent,embeddingReady,embeddingModel}=await call("sticker_settings");
        const waiting=(jobs||[]).filter(j=>j.State==="waiting").length;
        const failed=(jobs||[]).filter(j=>j.State==="failed").length;
        const wall=node("div","","frequent-wall");
        for (const x of frequent||[]) {
          const card=node("div","","frequent-card"), thumb=node("div","","frequent-thumb"), caption=x.Caption||x.Category||"未命名表情";
          card.title=caption+" · 最近 "+settings.Days+" 天累计出现 "+x.Total+" 次";
          card.append(thumb,node("strong",caption),node("small","最近 "+settings.Days+" 天 "+x.Total+" 次"));
          call("sticker_preview",{id:x.ID}).then(img=>{
            if (thumb.isConnected) thumb.replaceChildren(img);
          },()=>{ if (thumb.isConnected) thumb.textContent="无法预览"; });
          wall.append(card);
        }
        if (!(frequent||[]).length) wall.append(node("p","最近 "+settings.Days+" 天内，当前收藏中没有达到门槛的表情。"));
        panel.append(node("h2","高频收藏（最多显示 24 个）"),
          node("p",settings.AutoSave?"最近 "+settings.Days+" 天内达到自动收藏门槛、并且已经进入收藏的表情。":"自动收藏目前关闭；可在下方「高级规则」里开启。最近 "+settings.Days+" 天内达到门槛且仍在收藏中的表情如下。"),
          wall);

        const model=settings.Model||"", modelReady=Boolean(model);
        const modelLine=node("p",modelReady?"识图模型：已配置（"+(typeof modelLabel==="function"?modelLabel(model):model)+"）":"识图模型：未设置");
        const embeddingLine=node("p",embeddingReady?"向量服务：已配置（"+embeddingModel+"）":"向量服务：未配置（请到「Agent 设置 → 模型与服务」启用 Embedding）");
        const progress=node("p",`收藏 ${total} · 有描述 ${described} · 可按意思搜索 ${vectors} · 排队 ${waiting} · 失败 ${failed}`);
        const enqueue=(message,scope)=>confirm(scope+"。图片将交给 agy 识图，描述将发送至向量服务，可能产生费用。继续吗？") && mutate("analysis",{message});
        const analyze=button("一键分析",()=>enqueue("all","补齐当前收藏缺失的描述和向量，跳过失败项"));
        const retry=button("重试失败项",()=>enqueue("retry","仅重试失败任务（"+failed+" 项）"));
        const blockers=[];
        if (preview) blockers.push("本地预览不运行后台分析");
        if (settings.Paused) blockers.push("分析已暂停，请到高级规则里恢复");
        if (!modelReady) blockers.push("请先在高级规则里选择识图模型");
        if (!embeddingReady) blockers.push("请先到「Agent 设置 → 模型与服务」启用向量服务");
        if (blockers.length) analyze.disabled=true;
        const analysis=node("div","","sticker-analysis");
        retry.disabled=analyze.disabled||!failed;
        analysis.append(node("h2","分析"), progress, row(analyze,retry),
          node("small",blockers.length?blockers.join("；"):"首次同步建立基线。自动分析只处理新增收藏，失败或超时后需手动重试。"));
        panel.append(analysis);

        const fields={}, advanced=node("details","","sticker-advanced");
        advanced.append(node("summary","高级规则"),modelLine,embeddingLine);
        panel.append(node("p","在「我的收藏」点开图片，可勾选或取消「不自动收藏」并保存标注。"));
        if (preview) advanced.append(node("p","本地预览：只展示示例数据，后台任务不会运行。","sticker-advanced-note"));
        for (const [k,title] of Object.entries({AutoSave:"启用自动收藏",Days:"统计最近几天",Global:"累计出现多少次自动收藏（私聊和群聊合计）",Daily:"每天最多自动收藏几个",AutoAnalyze:"仅自动分析新增收藏（历史收藏请点「一键分析」）",Paused:"暂停 AI 分析",Model:"识图模型",Concurrency:"同时分析几个表情（1–3）"})) {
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
        panel.append(advanced,button("保存规则",()=>{
          for (const [k,el] of Object.entries(fields)) settings[k]=el.type==="checkbox"?el.checked:k==="Model"?el.value:Number(el.value);
          return mutate("save_sticker_settings",{data:settings});
        }));

        return;
      }
      if (view === "policy") {
        const chat=input("会话 ID，留空设置全局",policyTarget), editor=node("div");
        policyTarget="";
        let readVersion=0;
        const labels={true:"允许",false:"关闭",exact:"精确",semantic:"语义",category:"分类随机",random:"完全随机",mixed:"混合",low:"偶尔",normal:"适中",high:"经常"};
        async function read() {
          const version=++readVersion, id=chat.value.trim(), {effective,local}=await call("policy",{id});
          if (version!==readVersion || chat.value.trim()!==id) return;
          const advanced=node("details");
          advanced.append(node("summary","高级选图与去重"));
          editor.replaceChildren(node("h2",id?chatNameByID(id):"全局默认"),node("p","Agent 根据语境决定是否发送表情。"));

          const controls={};
          for (const [k,title,choices] of [
            ["Enabled","允许发送",["true","false"]],["Mode","选图模式",["exact","semantic","category","random","mixed"]],
            ["Tendency","使用倾向",["low","normal","high"]],["Categories","分类（逗号分隔）"],
            ["Limit","每次最多几张（1–5）"],["Cooldown","冷却秒数"],["Recent","近期去重条数"]]) {
            const el=choices?node("select"):input("继承");
            const source=id?"全局":"系统默认";
            el.setAttribute("aria-label",title);
            if (choices) {
              el.add(new Option("跟随"+source,""));
              for (const choice of choices) el.add(new Option(labels[choice],choice));
            }
            el.value=local[k]??"";
            controls[k]=el;
            const value=labels[effective[k]]||String(effective[k]??"")||"不限";
            const origin=local[k]!=null&&local[k]!==""?(id?"单独设置":"全局"):source;
            (["Enabled","Tendency","Limit"].includes(k)?editor:advanced).append(row(node("strong",title),el,node("small",origin+" · "+value),button("跟随"+source,()=>el.value="")));
          }
          editor.append(advanced);
          if (id) editor.append(button("全部恢复跟随全局",()=>{for(const el of Object.values(controls)) el.value="";}));
          editor.append(button("保存策略",async()=>{
            if (chat.value.trim()!==id) throw Error("请先加载该会话");
            const data={};
            for (const [k,el] of Object.entries(controls)) {
              const v=el.value.trim();
              if (!v) continue;
              data[k]=k==="Enabled"?v==="true":k==="Categories"?v.split(",").map(s=>s.trim()).filter(Boolean):["Mode","Tendency"].includes(k)?v:Number(v);
              if (typeof data[k]==="number"&&!Number.isInteger(data[k])) throw Error("请输入整数");
            }
            await mutate("save_policy",{id,data},read);
          }));
        }
        panel.append(row(chat,button("加载偏好",read),button("全局默认",()=>{policyTarget="";return load();})),editor);
        pickNative(chat);
        await read();
        return;
      }
      if (view==="stickers") {
        const {items,revision:version}=await call("stickers");
        const query=input("搜索分类、标签、描述"), count=node("small"), results=node("div","","sticker-wall"), pager=node("div","","sticker-pager");
        const category=input("选择或输入分类名"), catOptions=node("datalist"); catOptions.id="sticker-category-options";
        for (const name of [...new Set(items.map(x=>x.Category).filter(Boolean))].sort()) catOptions.append(new Option(name,name));
        category.setAttribute("list",catOptions.id);
        const chosen=new Set(), summary=node("small");
        let selecting=false, observer=null, start=0;
        const apply=button("设为该分类",()=>{
          if (!chosen.size) { toast("请先勾选要改分类的表情",true); return; }
          const name=category.value.trim();
          if (!name) { toast("请先填写分类名",true); return; }
          if (!confirm("将 "+chosen.size+" 个表情改为「"+name+"」？")) return;
          return mutate("annotate",{data:[...chosen].map(x=>({...x,Category:name}))});
        });
        const batch=button("批量改分类",()=>setSelecting(!selecting)), batchHelp=node("small","给选中的表情统一设置分类：勾选表情 → 填分类名 → 点「设为该分类」","sticker-batch-hint");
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
          },()=>{ if (slot.isConnected) slot.textContent="无法预览"; });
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
          batch.textContent=on?"退出批量改分类":"批量改分类";
          category.hidden=apply.hidden=summary.hidden=batchHelp.hidden=!on;
          refreshSelection(); draw();
        }
        function refreshSelection() { summary.textContent="已选 "+chosen.size+" 个"; }
        function toggleChosen(x,checked,cell) {
          if (checked) chosen.add(x); else chosen.delete(x);
          cell.classList.toggle("selected",checked);
          refreshSelection();
        }
        function draw(at=0) {
          start=at;
          if (observer) { observer.disconnect(); observer=null; }
          const filtered=items.filter(x=>JSON.stringify(x).toLowerCase().includes(query.value.toLowerCase()));
          results.replaceChildren(); pager.replaceChildren();
          count.textContent="共 "+items.filter(x=>!x.Removed).length+" 个收藏";
          const page=filtered.slice(start,start+20);
          for (const x of page) {
            const id=x.ID, status=x.Removed?"已移除":x.Disabled?"停用":x.Excluded?"不自动收藏":"";
            const label=[x.Caption||x.Category||"未分类",x.Category,status].filter((v,i,a)=>v&&a.indexOf(v)===i).join(" · ");
            const cell=node("div","","sticker-tile"+(x.Removed?" removed":"")+(x.Disabled?" disabled":"")+(x.Excluded?" excluded":""));
            const open=node("button","","sticker-open"), slot=node("span","","sticker-thumb");
            open.type="button"; open.title=label; open.setAttribute("aria-label",label);
            open.append(slot); watchPreview(slot,id);
            if (selecting) {
              const check=node("input","","sticker-check");
              check.type="checkbox"; check.checked=chosen.has(x);
              check.setAttribute("aria-label","选择 "+(x.Caption||x.Category||id));
              check.onchange=()=>toggleChosen(x,check.checked,cell);
              open.onclick=()=>{ check.checked=!check.checked; toggleChosen(x,check.checked,cell); };
              cell.classList.toggle("selected",chosen.has(x));
              cell.append(check);
            } else open.onclick=()=>openDetail(x);
            cell.prepend(open);
            results.append(cell);
          }
          if (!page.length) results.append(node("p","暂无匹配的表情"));
          if (start) pager.append(button("上一页",()=>draw(start-20)));
          if (start+20<filtered.length) pager.append(button("下一页",()=>draw(start+20)));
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
          for (const [k,title] of Object.entries({Category:"分类",Tags:"标签",Description:"描述",Emotion:"情绪",Text:"图中文字",Scene:"场景",Weight:"权重 1–100"})) {
            const el=input(title,x[k]??""); fields[k]=el;
            fieldRows.push(row(node("strong",title),el));
          }
          for (const [k,title] of Object.entries({Disabled:"停用",Excluded:"不自动收藏"})) {
            const el=node("input"); el.type="checkbox"; el.checked=!!x[k]; fields[k]=el;
            fieldRows.push(row(node("strong",title),el));
          }
          const status=x.Removed?"已移除":x.Disabled?"停用":x.Excluded?"不自动收藏":"已收藏";
          const actions=[row(button("保存标注",()=>{
            const data={ID:id};
            for (const [k,el] of Object.entries(fields)) data[k]=el.type==="checkbox"?el.checked:k==="Weight"?Number(el.value):el.value;
            return commit(dialog,"annotate",{data:[data]});
          }))];
          if (!x.Removed) {
            const active=items.filter(v=>!v.Removed), index=active.findIndex(v=>v.ID===id);
            const move=afterId=>commit(dialog,"sticker_move",{id,version,data:{afterId}});
            const order=[];
            if (index>0) {
              order.push(button("置顶",()=>move(null)));
              order.push(button("上移",()=>move(index>=2?active[index-2].ID:null)));
            }
            if (index>=0 && index<active.length-1) {
              order.push(button("下移",()=>move(active[index+1].ID)));
              order.push(button("置底",()=>move(active[active.length-1].ID)));
            }
            actions.push(
              row(button("识图",()=>commit(dialog,"analysis",{id,message:"describe"})),
                button("向量化描述",()=>commit(dialog,"analysis",{id,message:"embed"})),
                button("预览",async()=>{
                  const img=await call("sticker_preview",{id});
                  previews.set(id,img); image.replaceChildren(img.cloneNode(true));
                })),
              row(button("获取原图",()=>commit(dialog,"sticker_download",{id}))),
              ...(order.length?[row(node("strong","排序"),...order)]:[]),
              row(button("删除收藏",()=>confirm("从微信收藏删除「"+(x.Caption||x.Category||id)+"」？")&&commit(dialog,"sticker_delete",{id,version}))));
          }
          dialog.append(row(node("strong",x.Caption||x.Category||"未分类"),node("code",id),node("small",status),button("关闭",()=>dialog.close())),
            image,...fieldRows,...actions);
          panel.append(dialog);
          dialog.showModal();
        }
        panel.append(row(button("从微信同步",()=>mutate("sticker_sync",{})),query,count),batchRow,batchHelp,catOptions,results,pager);
        query.oninput=()=>draw(); draw();
        return;
      }
      if (view === "operations") {
        const ops = await call("operations");
        for (const op of ops) {
          const state = node("code", stateLabel(op.state));
          panel.append(row(node("time",new Date(op.createdMs).toLocaleString("zh-CN")),node("strong",actionLabel(op.action)),
            operationDetail(op), state, button("查询结果",async () => {
              state.textContent = stateLabel((await call("poll",{requestId:op.requestId})).state);
            })));
        }
        if (!ops.length) panel.append("暂无操作");
        return;
      }
      if (view === "profile") {
        const p = await call("profile");
        const fields = {};
        panel.append(node("h2",p.username || account));
        for (const [name,label] of Object.entries({nickname:"昵称",signature:"签名",patSuffix:"拍一拍后缀",country:"国家",province:"省份",city:"城市"})) {
          fields[name] = input(label,p[name] ?? p.region?.[name]);
          panel.append(row(node("strong",label),fields[name]));
        }
        const gender = node("select");
        for (const [id,name] of [["unspecified","未设置"],["male","男"],["female","女"]]) gender.add(new Option(name,id));
        gender.value = p.gender || "unspecified";
        panel.append(row(node("strong","性别"),gender,button("保存资料",() => {
          const data = {};
          for (const k of ["nickname","signature","patSuffix"]) if (fields[k].value !== (p[k] ?? "")) data[k]=fields[k].value;
          if (gender.value !== p.gender) data.gender=gender.value;
          const region = {};
          for (const k of ["country","province","city"]) region[k]=fields[k].value;
          if (Object.keys(region).some(k => region[k] !== (p.region?.[k] ?? ""))) data.region=region;
          if (Object.keys(data).length) return mutate("update_profile",{data});
        })));
        for (const kind of ["avatar","cover"]) {
          const file = input("图片"), previewBox = node("div"), zoom = input("缩放"), offset = input("垂直位置");
          file.type="file"; file.accept="image/jpeg,image/png,image/webp,image/gif";
          Object.assign(zoom,{type:"range",min:1,max:3,step:0.05,value:1});
          Object.assign(offset,{type:"range",min:0,max:1,step:0.01,value:0.5});
          let canvas;
          file.onchange=async () => {
            canvas=null;
            previewBox.replaceChildren();
            const blob = file.files[0];
            if (!blob || blob.size>10*1024*1024 || !file.accept.split(",").includes(blob.type)) return toast("请选择 10 MiB 以内的支持格式",true);
            try {
              const img = await createImageBitmap(blob);
              if (blob !== file.files[0]) return img.close();
              canvas=node("canvas"); canvas.width=960; canvas.height=kind==="avatar"?960:540;
              const draw = () => {
                const scale = Math.max(canvas.width/img.width,canvas.height/img.height)*zoom.value;
                const w=img.width*scale,h=img.height*scale;
                canvas.getContext("2d").drawImage(img,(canvas.width-w)/2,(canvas.height-h)*offset.value,w,h);
              };
              zoom.oninput=offset.oninput=draw;
              draw(); previewBox.append(canvas);
            } catch { toast("图片解码失败",true); }
          };
          panel.append(row(node("strong",kind==="avatar"?"头像":"朋友圈封面"),button("查看当前",async()=>previewBox.replaceChildren(await call("own_"+kind))),file,
            "缩放",zoom,"位置",offset,button("上传裁剪图",() => {
              if (!canvas || !previewBox.contains(canvas)) throw Error("请先预览裁剪图");
              return mutate("upload_"+kind,{upload:canvas.toDataURL("image/jpeg",0.94).split(",")[1]});
            })),previewBox);
        }
        const code = node("div");
        panel.append(row(node("strong","个人二维码"),button("查看",async()=>code.replaceChildren(await call("qr"))),
          button("重置",()=>confirm("重置后旧二维码链接会失效，继续？") && mutate("reset_qr",{},img=>code.replaceChildren(img)))),code);
        return;
      }
      if (view==="labels") {
        const labels=await call("labels");
        const name=input("标签名称");
        panel.append(row(name,button("创建",()=>mutate("create_label",{message:name.value})),button("从微信同步",()=>mutate("refresh_labels",{})),labels.refreshPending?"同步中":""));
        for (const l of labels.items) {
          const id=String(l.id), edit=input("名称",l.name);
          panel.append(row(node("code",id),edit,button("改名",()=>mutate("rename_label",{id,message:edit.value})),
            button("删除",()=>confirm("从所有联系人移除标签 "+l.name+"？") && mutate("delete_label",{id}))));
        }
        return;
      }
      const search=input("按名称或备注筛选"), label=input("当前页标签"), direction=node("select");
      direction.add(new Option("全部方向",""));direction.add(new Option("收到","incoming"));direction.add(new Option("发出","outgoing"));
      const results=node("div"), detail=node("div");
      let sequence=0;
      async function page(cursor="",filters={search:search.value,direction:direction.value}) {
        const seq=++sequence;
        const data=await call(view,{...filters,cursor});
        if (seq!==sequence) return;
        results.replaceChildren(); detail.replaceChildren();
        for (const c of data.items || []) {
          const id=c.id, version=c.version;
          if (view==="requests") {
            const card=row(node("strong",c.displayName),node("code",c.peerId),stateLabel(c.state),node("p",c.message));
            if (c.actionable && c.direction==="incoming") card.append(button("通过",()=>mutate("accept",{id,version})));
            card.append(button("移除本地记录",()=>confirm("仅删除本地记录，不会拒绝或撤销微信申请。继续？")&&mutate("delete_request",{id,version})));
            results.append(card);
            continue;
          }
          if (label.value && !c.labels?.some(l=>l.name.includes(label.value))) continue;
          const labels=(c.labels||[]).map(l=>l.name).join(" · ");
          results.append(row(node("strong",(c.icon||"")+" "+(c.displayName||c.nickname)),c.remark||"",labels,
            c.privacyPending||c.remarkPending?"同步中":"",button("详情",async()=>{
              const item=preview?c:await call("contact",{id});
              const photo=node("div");
              detail.replaceChildren(row(node("h2",item.displayName||id),node("code",id),
                button("头像",async()=>photo.replaceChildren(await call("avatar",{id}))),
                button("刷新头像",()=>mutate("refresh_avatar",{id})),button("同步资料",()=>mutate("refresh_contact",{id})),
                button("聊天记录",()=>history(id)),button("回复范围",replySettings),
                button("表情偏好",()=>{policyTarget=id;section.value="policy";return load();}),button("记忆中心",()=>memory(preview?item.displayName:id))),photo);
              if (item.privacyVersion) {
                const update=data=>mutate("update_contact",{id,version:item.privacyVersion,data});
                const remark=input("备注",item.remark);
                detail.append(row(remark,button("保存备注",()=>update({remark:remark.value||null})),
                  button(item.starred?"取消星标":"星标",()=>update({starred:!item.starred})),
                  button(item.blocked?"取消拉黑":"拉黑",()=>confirm("修改「"+(item.displayName||id)+"」的黑名单状态？助手回复权限和记忆授权会保留。")&&update({blocked:!item.blocked}))));
                let tagRow;
                try {
                  const all=((await call("labels")).items||[]).slice(), known=new Set(all.map(l=>Number(l.id)));
                  for (const l of item.labels||[]) if (!known.has(Number(l.id))) { all.push(l); known.add(Number(l.id)); }
                  const selected=new Set((item.labels||[]).map(l=>Number(l.id))), picker=node("div","","tag-picker");
                  picker.title="点击标签选择或取消，保存后生效";
                  for (const l of all) {
                    const lid=Number(l.id), chip=node("button",l.name,"chip");
                    chip.type="button";
                    const sync=()=>{ chip.classList.toggle("active",selected.has(lid)); chip.setAttribute("aria-pressed",String(selected.has(lid))); };
                    chip.onclick=()=>{ if (selected.has(lid)) selected.delete(lid); else selected.add(lid); sync(); };
                    sync(); picker.append(chip);
                  }
                  if (!all.length) picker.append(node("small","还没有标签，请先在「联系人标签」中添加"));
                  tagRow=row(node("strong","标签"),picker,button("保存标签",()=>update({labelIds:[...selected]})));
                } catch {
                  const tags=input("标签 ID，逗号分隔",item.labels?.map(l=>l.id).join(","));
                  tagRow=row("标签 ID",tags,button("保存标签",()=>{
                    if (tags.value && !/^\d+(,\d+)*$/.test(tags.value)) throw Error("请输入逗号分隔的标签 ID");
                    return update({labelIds:tags.value?tags.value.split(",").map(Number):[]});
                  }));
                }
                detail.append(tagRow);
                if (item.privacy) for (const [k,title] of Object.entries({chatsOnly:"仅聊天",hideMyPosts:"允许对方查看我的朋友圈",hideTheirPosts:"查看对方的朋友圈"})) {
                  const reverse=k!=="chatsOnly", enabled=reverse?!item.privacy[k]:!!item.privacy[k];
                  const toggle=button(title+" · "+(enabled?"开启":"关闭"),()=>update({privacy:{...item.privacy,[k]:!item.privacy[k]}}));
                  toggle.setAttribute("aria-pressed",String(enabled));
                  toggle.disabled=reverse && !!item.privacy.chatsOnly;
                  detail.append(toggle);
                }
              }
              detail.append(button("删除好友",()=>confirm("删除微信好友「"+(item.displayName||id)+"」？聊天记录、回复权限与记忆授权会保留。")&&mutate("delete_contact",{id})));
              detail.scrollIntoView({block:"nearest"});
            })));
        }
        if (!results.children.length) results.append("本页暂无匹配项");
        if (data.nextCursor) results.append(button("下一页",()=>page(data.nextCursor,filters)));
      }
      if (view==="requests") {
        const target=input("精确微信 ID"), discovered=node("div");
        panel.append(row(target,button("实时查找",async()=>{
          const query=target.value.trim();
          const match=await call("discover",{search:query});
          const message=input("验证消息");
          discovered.replaceChildren(row(node("strong",match.displayName),query));
          if (match.recipientRef) discovered.append(row(message,button("发送好友申请",()=>mutate("apply",{search:query,message:message.value}))));
        })),discovered);
      }
      panel.append(row(search,view==="requests"?direction:label,button("查询首页",()=>page())),detail,results);
      await page();
    } catch (e) { if (gen===generation) status.textContent=e.message; }
  }
  section.onchange=load;
  document.getElementById("native-refresh").onclick=load;
  function forward(account,sourceThreadId,host) {
    const destination=input("目标会话 ID"), title=input("合并标题（可选）"), note=input("尾注（可选）"), mode=node("select");
    mode.add(new Option("逐条转发","separate")); mode.add(new Option("合并聊天记录","combine"));
    title.hidden=true;
    mode.onchange=()=>title.hidden=mode.value!=="combine";
    const selected=new Map(), summary=node("p");
    const send=button("确认转发",async()=>{
      const messageIds=[...selected.keys()];
      const data={sourceThreadId,destination:destination.value.trim(),mode:mode.value,messageIds,note:note.value};
      if (!data.destination || !messageIds.length || messageIds.length>100) throw Error("请填写目标 ID 并选择 1 至 100 条消息");
      if (mode.value==="combine" && title.value) data.title=title.value;
      if (!confirm(account+" · "+sourceThreadId+" → "+data.destination+"，"+messageIds.length+" 条，"+mode.selectedOptions[0].text+"，按以下顺序发送？\n"+messageIds.join("\n"))) return;
      send.remove();
      summary.textContent="提交中，结果不明时请查看微信管理中的操作记录";
      const {operation}=await post("native",{action:"forward",requestId:key(),id:data.destination,account,data});
      summary.textContent="转发状态 "+operation.state+" · "+operation.requestId+"，可在微信管理中查询";
    });
    host.append(row(destination,mode,title,note,send),summary);
    return (box,id)=>{
      if (!id) return box.append(node("small","缺少当前账号原消息 · 不可转发"));
      const select=button("选入转发",()=>{
        if (selected.has(id)) selected.delete(id); else selected.set(id,select);
        select.textContent="选入转发";
        let i=0;
        for (const btn of selected.values()) btn.textContent="取消选择 · "+(++i);
        summary.textContent="已选 "+i+" 条，按点击顺序转发";
      });
      box.append(select);
    };
  }
  return {load,clear,key,forward};
};
