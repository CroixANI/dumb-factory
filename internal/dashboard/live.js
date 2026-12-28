  var live=document.body.dataset;
  if(!window.fetch||!window.DOMParser||!window.AbortController){return;}
  function pad(n){return n<10?"0"+n:""+n;}
  function tick(){
    var cs=document.querySelectorAll("[data-deadline]"),now=Date.now();
    for(var i=0;i<cs.length;i++){
      var d=Date.parse(cs[i].getAttribute("data-deadline"));
      if(isNaN(d)){continue;}
      var s=Math.ceil((d-now)/1000);
      if(s>0){
        var h=Math.floor(s/3600),m=Math.floor(s%3600/60);
        cs[i].textContent="in "+(h>0?h+"h"+pad(m)+"m":m+"m")+pad(s%60)+"s";
      }else{
        cs[i].textContent="due now; waiting for the factory to report recovery";
      }
    }
    var es=document.querySelectorAll("[data-since]");
    for(var j=0;j<es.length;j++){
      var since=Date.parse(es[j].getAttribute("data-since"));
      if(isNaN(since)||since>now){continue;}
      es[j].textContent=elapsed(Math.round((now-since)/1000));
    }
  }
  function elapsed(s){
    var h=Math.floor(s/3600),m=Math.floor(s%3600/60),r=s%60;
    return h>0?h+"h"+m+"m"+r+"s":m>0?m+"m"+r+"s":r+"s";
  }
  function railStates(root){
    var saved=Object.create(null),rails=root.querySelectorAll("[data-rail]");
    for(var i=0;i<rails.length;i++){
      saved[rails[i].getAttribute("data-rail")]={focus:rails[i].getAttribute("data-focus"),left:rails[i].scrollLeft};
    }
    return saved;
  }
  function keepRails(saved,root){
    var rails=root.querySelectorAll("[data-rail]");
    for(var i=0;i<rails.length;i++){
      var before=saved[rails[i].getAttribute("data-rail")];
      if(before&&before.focus===rails[i].getAttribute("data-focus")){
        rails[i].scrollLeft=before.left;
      }else{
        revealRail(rails[i]);
      }
    }
  }
  var lastGood=new Date(),reloading=false;
  function connection(lost){
    var badges=document.querySelectorAll("[data-mode]"),checks=document.querySelectorAll("[data-last-check]"),banner=document.getElementById("connection");
    for(var i=0;i<badges.length;i++){
      badges[i].hidden=(badges[i].getAttribute("data-mode")==="lost")!==lost;
    }
    for(var j=0;j<checks.length;j++){
      checks[j].textContent=lastGood.toLocaleTimeString();
    }
    if(banner){banner.hidden=!lost;}
  }
  function expandedKeys(root){
    var keys=Object.create(null),ds=root.querySelectorAll("details[data-key]");
    for(var i=0;i<ds.length;i++){
      if(ds[i].open){keys[ds[i].getAttribute("data-key")]=true;}
    }
    return keys;
  }
  function keepExpanded(next){
    var keys=expandedKeys(document.getElementById("view")),ds=next.querySelectorAll("details[data-key]");
    for(var i=0;i<ds.length;i++){
      if(keys[ds[i].getAttribute("data-key")]===true){ds[i].open=true;}
    }
  }
  function keyed(root,key){
    var ks=root.querySelectorAll("[data-key]");
    for(var i=0;i<ks.length;i++){
      if(ks[i].getAttribute("data-key")===key){return ks[i];}
    }
    return null;
  }
  function focusPath(view){
    var el=document.activeElement;
    if(!el||el===view||!view.contains(el)){return null;}
    if(el.id){return {id:el.id};}
    var owner=el.closest("[data-key],[id]");
    if(!owner||!view.contains(owner)){return null;}
    var tag=el.tagName.toLowerCase();
    return {key:owner.getAttribute("data-key"),owner:owner.id,tag:tag,index:Array.prototype.indexOf.call(owner.querySelectorAll(tag),el)};
  }
  function keepFocus(path,root){
    if(!path){return;}
    var target=null;
    if(path.id){
      target=document.getElementById(path.id);
    }else{
      var owner=path.key?keyed(root,path.key):path.owner===root.id?root:document.getElementById(path.owner);
      if(owner&&path.index>=0){target=owner.querySelectorAll(path.tag)[path.index]||null;}
    }
    if(target&&root.contains(target)&&typeof target.focus==="function"){target.focus({preventScroll:true});}
  }
  function swap(html){
    var doc=new DOMParser().parseFromString(html,"text/html");
    var next=doc.getElementById("view"),heading=doc.querySelector("header h1"),changed=doc.getElementById("data-change"),data=doc.body.dataset;
    if(!next||!heading||!changed||!doc.title||!data.instanceId||data.repository===undefined||!data.version||!data.assets){
      throw new Error("Invalid dashboard");
    }
    if(data.assets!==live.assets){
      reloading=true;
      window.location.reload();
      return;
    }
    keepExpanded(next);
    applyHistory(next);
    applyUsage(next);
    applyPage(next);
    applyCopies(next);
    localize(next);
    localize(changed);
    var rails=railStates(document.getElementById("view"));
    var selected=selectedPath();
    var focus=focusPath(document.getElementById("view")),left=window.scrollX,top=window.scrollY;
    document.getElementById("view").replaceWith(next);
    keepRails(rails,next);
    keepFocus(focus,next);
    keepSelectedPath(selected);
    window.scrollTo(left,top);
    document.getElementById("data-change").replaceWith(changed);
    document.querySelector("header h1").textContent=heading.textContent;
    document.title=doc.title;
    Object.assign(live,data);
    tick();
  }
  function schedule(){
    var every=reloading?60000:parseInt(live.refresh,10);
    setTimeout(poll,every>0?every:5000);
  }
  async function poll(){
    var controller=new AbortController();
    var timeout=setTimeout(function(){controller.abort();},10000);
    var options={cache:"no-store",signal:controller.signal};
    try{
      var response=await fetch("api/status",options);
      if(!response.ok){throw new Error("HTTP "+response.status);}
      var st=await response.json();
      if(st.instance_id!==live.instanceId||st.repository!==live.repository||String(st.version)!==live.version){
        var page=await fetch("./",options);
        if(!page.ok){throw new Error("HTTP "+page.status);}
        swap(await page.text());
      }
      lastGood=new Date();
      connection(false);
    }catch(err){
      controller.abort();
      connection(true);
    }finally{
      clearTimeout(timeout);
      schedule();
    }
  }
  connection(false);
  tick();
  setInterval(tick,1000);
  schedule();
