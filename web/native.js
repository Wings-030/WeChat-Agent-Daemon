window.nativePanel = ({post, node, stateLabel, actionLabel, pickNative, chatNameByID, toast, replySettings, history, memory, modelPicker, modelLabel}) => {
  const {tr, language, english} = window.wxLocale;
  const panel = document.getElementById("native-body");
  const status = document.getElementById("native-status");
  const section = document.getElementById("native-section");
  let generation = 0, policyTarget = "";
  const pages = [
    [tr("我的微信"),["profile",tr("个人资料")]],
    [tr("通讯录"),["contacts",tr("好友")],["labels",tr("标签")],["requests",tr("好友申请")]],
    [tr("表情包"),["stickers",tr("我的收藏")],["sticker_settings",tr("自动收藏")],["policy",tr("使用偏好")]],
    [tr("操作记录"),["operations",tr("操作记录")]]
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
    d.append(node("summary",tr("详情")),node("code",op.action+" · "+(op.upstreamId || op.requestId)));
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
      status.textContent = preview ? tr("本地预览 · 只读示例") : enabled ? tr("当前账号 · ") + account : tr("Native 渠道未启用");
      if (!preview && !enabled) return;
      async function call(action, args = {}) {
        if (gen !== generation) throw Error(tr("页面已切换"));
        const result = await post(args.upload ? "native/upload" : "native", {...args, account, action});
        if (gen !== generation) throw Error(tr("页面已切换"));
        if (result.image) {
          const img = node("img");
          img.src = "data:" + result.mime + ";base64," + result.image;
          img.alt = tr("微信图片");
          return img;
        }
        return result.operation || result.data;
      }
      async function mutate(action, args, done = load) {
        if (preview) throw Error(tr("预览模式禁止提交"));
        const requestId = key();
        let result = await call(action, {...args,requestId});
        // 从微信同步会顺带下载缺少的原图，可能要几十秒，多等一会儿。
        const maxPolls = action==="sticker_sync" ? 90 : 8;
        for (let i=0; i<maxPolls && ["queued","running","pending"].includes(result?.state); i++) {
          await new Promise(resolve => setTimeout(resolve, 700));
          result = await call("poll", {requestId});
        }
        if (action==="sticker_sync" && ["queued","running","pending"].includes(result?.state)) {
          toast(english?"Sync is still running. Check Operations for the result.":"同步仍在进行，请稍后到操作记录查看结果。");
          await done(result);
          return;
        }
        if (action==="sticker_sync" && result?.state==="partial") {
          toast(tr("同步完成，部分原图下载失败，可稍后再同步一次"));
          await done(result);
          return;
        }
        if (result?.state && !["available","succeeded","accepted"].includes(result.state)) {
          throw Error(tr("操作状态 ") + result.state + tr("，请查看操作记录"));
        }
        toast(result?.state==="accepted"?tr("微信渠道已受理"):tr("操作已完成"));
        await done(result);
      }
      if (["stickers","sticker_settings","policy"].includes(view)) {
        const target=policyTarget;
        policyTarget="";
        return await window.stickerPanel({view,panel,preview,call,mutate,load,node,button,input,row,toast,modelPicker,modelLabel,policyTarget:target,pickNative,chatNameByID});
      }
      if (view === "operations") {
        const ops = await call("operations");
        for (const op of ops) {
          const state = node("code", stateLabel(op.state));
          panel.append(row(node("time",new Date(op.createdMs).toLocaleString(language)),node("strong",actionLabel(op.action)),
            operationDetail(op), state, button(tr("查询结果"),async () => {
              state.textContent = stateLabel((await call("poll",{requestId:op.requestId})).state);
            })));
        }
        if (!ops.length) panel.append(tr("暂无操作"));
        return;
      }
      if (view === "profile") {
        const p = await call("profile");
        const fields = {};
        panel.append(node("h2",p.username || account));
        for (const [name,label] of Object.entries({nickname:tr("昵称"),signature:tr("签名"),patSuffix:tr("拍一拍后缀"),country:tr("国家"),province:tr("省份"),city:tr("城市")})) {
          fields[name] = input(label,p[name] ?? p.region?.[name]);
          panel.append(row(node("strong",label),fields[name]));
        }
        const gender = node("select");
        for (const [id,name] of [["unspecified",tr("未设置")],["male",tr("男")],["female",tr("女")]]) gender.add(new Option(name,id));
        gender.value = p.gender || "unspecified";
        panel.append(row(node("strong",tr("性别")),gender,button(tr("保存资料"),() => {
          const data = {};
          for (const k of ["nickname","signature","patSuffix"]) if (fields[k].value !== (p[k] ?? "")) data[k]=fields[k].value;
          if (gender.value !== p.gender) data.gender=gender.value;
          const region = {};
          for (const k of ["country","province","city"]) region[k]=fields[k].value;
          if (Object.keys(region).some(k => region[k] !== (p.region?.[k] ?? ""))) data.region=region;
          if (Object.keys(data).length) return mutate("update_profile",{data});
        })));
        for (const kind of ["avatar","cover"]) {
          const file = input(tr("图片")), previewBox = node("div"), zoom = input(tr("缩放")), offset = input(tr("垂直位置"));
          file.type="file"; file.accept="image/jpeg,image/png,image/webp,image/gif";
          Object.assign(zoom,{type:"range",min:1,max:3,step:0.05,value:1});
          Object.assign(offset,{type:"range",min:0,max:1,step:0.01,value:0.5});
          let canvas;
          file.onchange=async () => {
            canvas=null;
            previewBox.replaceChildren();
            const blob = file.files[0];
            if (!blob || blob.size>10*1024*1024 || !file.accept.split(",").includes(blob.type)) return toast(tr("请选择 10 MiB 以内的支持格式"),true);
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
            } catch { toast(tr("图片解码失败"),true); }
          };
          panel.append(row(node("strong",kind==="avatar"?tr("头像"):tr("朋友圈封面")),button(tr("查看当前"),async()=>previewBox.replaceChildren(await call("own_"+kind))),file,
            tr("缩放"),zoom,tr("位置"),offset,button(tr("上传裁剪图"),() => {
              if (!canvas || !previewBox.contains(canvas)) throw Error(tr("请先预览裁剪图"));
              return mutate("upload_"+kind,{upload:canvas.toDataURL("image/jpeg",0.94).split(",")[1]});
            })),previewBox);
        }
        const code = node("div");
        panel.append(row(node("strong",tr("个人二维码")),button(tr("查看"),async()=>code.replaceChildren(await call("qr"))),
          button(tr("重置"),()=>confirm(tr("重置后旧二维码链接会失效，继续？")) && mutate("reset_qr",{},img=>code.replaceChildren(img)))),code);
        return;
      }
      if (view==="labels") {
        const labels=await call("labels");
        const name=input(tr("标签名称"));
        panel.append(row(name,button(tr("创建"),()=>mutate("create_label",{message:name.value})),button(tr("从微信同步"),()=>mutate("refresh_labels",{})),labels.refreshPending?tr("同步中"):""));
        for (const l of labels.items) {
          const id=String(l.id), edit=input(tr("名称"),l.name);
          panel.append(row(node("code",id),edit,button(tr("改名"),()=>mutate("rename_label",{id,message:edit.value})),
            button(tr("删除"),()=>confirm(tr("从所有联系人移除标签 ")+l.name+"？") && mutate("delete_label",{id}))));
        }
        return;
      }
      const search=input(tr("按名称或备注筛选")), label=input(tr("当前页标签")), direction=node("select");
      direction.add(new Option(tr("全部方向"),""));direction.add(new Option(tr("收到"),"incoming"));direction.add(new Option(tr("发出"),"outgoing"));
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
            if (c.actionable && c.direction==="incoming") card.append(button(tr("通过"),()=>mutate("accept",{id,version})));
            card.append(button(tr("移除本地记录"),()=>confirm(tr("仅删除本地记录，不会拒绝或撤销微信申请。继续？"))&&mutate("delete_request",{id,version})));
            results.append(card);
            continue;
          }
          if (label.value && !c.labels?.some(l=>l.name.includes(label.value))) continue;
          const labels=(c.labels||[]).map(l=>l.name).join(" · ");
          results.append(row(node("strong",(c.icon||"")+" "+(c.displayName||c.nickname)),c.remark||"",labels,
            c.privacyPending||c.remarkPending?tr("同步中"):"",button(tr("详情"),async()=>{
              const item=preview?c:await call("contact",{id});
              const photo=node("div");
              detail.replaceChildren(row(node("h2",item.displayName||id),node("code",id),
                button(tr("头像"),async()=>photo.replaceChildren(await call("avatar",{id}))),
                button(tr("刷新头像"),()=>mutate("refresh_avatar",{id})),button(tr("同步资料"),()=>mutate("refresh_contact",{id})),
                button(tr("聊天记录"),()=>history(id)),button(tr("回复范围"),replySettings),
                button(tr("表情偏好"),()=>{policyTarget=id;section.value="policy";return load();}),button(tr("记忆中心"),()=>memory(preview?item.displayName:id))),photo);
              if (item.privacyVersion) {
                const update=data=>mutate("update_contact",{id,version:item.privacyVersion,data});
                const remark=input(tr("备注"),item.remark);
                detail.append(row(remark,button(tr("保存备注"),()=>update({remark:remark.value||null})),
                  button(item.starred?tr("取消星标"):tr("星标"),()=>update({starred:!item.starred})),
                  button(item.blocked?tr("取消拉黑"):tr("拉黑"),()=>confirm(tr("修改「")+(item.displayName||id)+tr("」的黑名单状态？助手回复权限和记忆授权会保留。"))&&update({blocked:!item.blocked}))));
                let tagRow;
                try {
                  const all=((await call("labels")).items||[]).slice(), known=new Set(all.map(l=>Number(l.id)));
                  for (const l of item.labels||[]) if (!known.has(Number(l.id))) { all.push(l); known.add(Number(l.id)); }
                  const selected=new Set((item.labels||[]).map(l=>Number(l.id))), picker=node("div","","tag-picker");
                  picker.title=tr("点击标签选择或取消，保存后生效");
                  for (const l of all) {
                    const lid=Number(l.id), chip=node("button",l.name,"chip");
                    chip.type="button";
                    const sync=()=>{ chip.classList.toggle("active",selected.has(lid)); chip.setAttribute("aria-pressed",String(selected.has(lid))); };
                    chip.onclick=()=>{ if (selected.has(lid)) selected.delete(lid); else selected.add(lid); sync(); };
                    sync(); picker.append(chip);
                  }
                  if (!all.length) picker.append(node("small",tr("还没有标签，请先在「联系人标签」中添加")));
                  tagRow=row(node("strong",tr("标签")),picker,button(tr("保存标签"),()=>update({labelIds:[...selected]})));
                } catch {
                  const tags=input(tr("标签 ID，逗号分隔"),item.labels?.map(l=>l.id).join(","));
                  tagRow=row(tr("标签 ID"),tags,button(tr("保存标签"),()=>{
                    if (tags.value && !/^\d+(,\d+)*$/.test(tags.value)) throw Error(tr("请输入逗号分隔的标签 ID"));
                    return update({labelIds:tags.value?tags.value.split(",").map(Number):[]});
                  }));
                }
                detail.append(tagRow);
                if (item.privacy) for (const [k,title] of Object.entries({chatsOnly:tr("仅聊天"),hideMyPosts:tr("允许对方查看我的朋友圈"),hideTheirPosts:tr("查看对方的朋友圈")})) {
                  const reverse=k!=="chatsOnly", enabled=reverse?!item.privacy[k]:!!item.privacy[k];
                  const toggle=button(title+" · "+(enabled?tr("开启"):english ? "Off" : tr("关闭")),()=>update({privacy:{...item.privacy,[k]:!item.privacy[k]}}));
                  toggle.setAttribute("aria-pressed",String(enabled));
                  toggle.disabled=reverse && !!item.privacy.chatsOnly;
                  detail.append(toggle);
                }
              }
              detail.append(button(tr("删除好友"),()=>confirm(tr("删除微信好友「")+(item.displayName||id)+tr("」？聊天记录、回复权限与记忆授权会保留。"))&&mutate("delete_contact",{id})));
              detail.scrollIntoView({block:"nearest"});
            })));
        }
        if (!results.children.length) results.append(tr("本页暂无匹配项"));
        if (data.nextCursor) results.append(button(tr("下一页"),()=>page(data.nextCursor,filters)));
      }
      if (view==="requests") {
        const target=input(tr("精确微信 ID")), discovered=node("div");
        panel.append(row(target,button(tr("实时查找"),async()=>{
          const query=target.value.trim();
          const match=await call("discover",{search:query});
          const message=input(tr("验证消息"));
          discovered.replaceChildren(row(node("strong",match.displayName),query));
          if (match.recipientRef) discovered.append(row(message,button(tr("发送好友申请"),()=>mutate("apply",{search:query,message:message.value}))));
        })),discovered);
      }
      panel.append(row(search,view==="requests"?direction:label,button(tr("查询首页"),()=>page())),detail,results);
      await page();
    } catch (e) { if (gen===generation) status.textContent=e.message; }
  }
  section.onchange=load;
  document.getElementById("native-refresh").onclick=load;
  function forward(account,sourceThreadId,host) {
    const destination=input(tr("目标会话 ID")), title=input(tr("合并标题（可选）")), note=input(tr("尾注（可选）")), mode=node("select");
    mode.add(new Option(tr("逐条转发"),"separate")); mode.add(new Option(tr("合并聊天记录"),"combine"));
    title.hidden=true;
    mode.onchange=()=>title.hidden=mode.value!=="combine";
    const selected=new Map(), summary=node("p");
    const send=button(tr("确认转发"),async()=>{
      const messageIds=[...selected.keys()];
      const data={sourceThreadId,destination:destination.value.trim(),mode:mode.value,messageIds,note:note.value};
      if (!data.destination || !messageIds.length || messageIds.length>100) throw Error(tr("请填写目标 ID 并选择 1 至 100 条消息"));
      if (mode.value==="combine" && title.value) data.title=title.value;
      if (!confirm(account+" · "+sourceThreadId+" → "+data.destination+tr("，")+messageIds.length+tr(" 条，")+mode.selectedOptions[0].text+tr("，按以下顺序发送？\n")+messageIds.join("\n"))) return;
      send.remove();
      summary.textContent=tr("提交中，结果不明时请查看微信管理中的操作记录");
      const {operation}=await post("native",{action:"forward",requestId:key(),id:data.destination,account,data});
      summary.textContent=tr("转发状态 ")+operation.state+" · "+operation.requestId+tr("，可在微信管理中查询");
    });
    host.append(row(destination,mode,title,note,send),summary);
    return (box,id)=>{
      if (!id) return box.append(node("small",tr("缺少当前账号原消息 · 不可转发")));
      const select=button(tr("选入转发"),()=>{
        if (selected.has(id)) selected.delete(id); else selected.set(id,select);
        select.textContent=tr("选入转发");
        let i=0;
        for (const btn of selected.values()) btn.textContent=tr("取消选择 · ")+(++i);
        summary.textContent=tr("已选 ")+i+tr(" 条，按点击顺序转发");
      });
      box.append(select);
    };
  }
  return {load,clear,key,forward};
};
